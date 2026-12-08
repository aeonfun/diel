package due

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// Semantic deduplication (borrowed from browser-use/agency's dedupeKey): work is
// identified by WHAT it is - {project, subject, problem, outcome} - not by when it
// arrived. Two GitHub events, RSS items, or discovered findings that describe the
// same problem on the same subject collapse to one key, so a skill does not
// re-propose a fix it already surfaced. This complements the ledger's per-run
// IdempotencyKey (which dedupes an exact scheduled dispatch): the semantic key
// dedupes the underlying WORK across differently-shaped triggers.

// DedupeWindow is the default span within which a repeat of the same semantic key
// is treated as already-seen. It matches the AGENTS.md contract ("do not
// re-report something already in the last 3 days of logs"), turning that prose
// rule into an enforced check.
const DedupeWindow = 72 * time.Hour

// SemanticKey derives a stable dedupe key from the parts that identify a unit of
// work. Each part is normalized (lowercased, punctuation dropped, whitespace
// collapsed) so cosmetic differences - a trailing period, doubled spaces, case -
// do not defeat the match, then the parts are hashed. Empty parts are kept as
// empty slots so {repo, "", problem, ""} and {repo, subject, problem, ""} do not
// collide. Returns "" only when every part is empty.
func SemanticKey(parts ...string) string {
	norm := make([]string, len(parts))
	allEmpty := true
	for i, p := range parts {
		n := normalizeSemantic(p)
		norm[i] = n
		if n != "" {
			allEmpty = false
		}
	}
	if allEmpty {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(norm, "\x1f")))
	return hex.EncodeToString(sum[:8])
}

// normalizeSemantic folds a part to its comparison form: lowercase, alphanumerics
// and single spaces only, trimmed. Runs of non-alphanumerics collapse to one
// space so "issue #123: bug!" and "issue 123 bug" normalize alike.
func normalizeSemantic(s string) string {
	var b strings.Builder
	prevSpace := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevSpace = false
		} else if !prevSpace {
			b.WriteByte(' ')
			prevSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

// DedupeEntry is one recorded semantic key: when it was first and last seen, how
// many times, and a human-readable label of what it was (for the trace).
type DedupeEntry struct {
	Key       string    `json:"key"`
	Label     string    `json:"label,omitempty"`
	Count     int       `json:"count"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

// DedupeStore is the on-disk record of semantic keys seen, one JSON file per key
// under memory/dedupe/. It is git-committed like the rest of memory, so the
// dedupe horizon survives across the ephemeral Actions runs and the local daemon.
type DedupeStore struct {
	Root string
}

func NewDedupeStore(workspace string) *DedupeStore { return &DedupeStore{Root: workspace} }

func (s *DedupeStore) dir() string { return filepath.Join(s.Root, "memory", "dedupe") }

func (s *DedupeStore) path(key string) string {
	return filepath.Join(s.dir(), key+".json")
}

// Seen reports whether key was recorded within window before now, then records
// this sighting (incrementing Count and moving LastSeen). A caller uses the
// boolean to skip re-doing work: true means "already handled recently, skip".
// window <= 0 uses DedupeWindow. An empty key is never seen and never recorded.
func (s *DedupeStore) Seen(key, label string, now time.Time, window time.Duration) (bool, error) {
	if strings.TrimSpace(key) == "" {
		return false, nil
	}
	if window <= 0 {
		window = DedupeWindow
	}
	now = now.UTC()
	e, err := s.load(key)
	if err != nil {
		return false, err
	}
	seen := false
	if e != nil {
		// Fresh within the window when the last sighting is recent enough.
		seen = now.Sub(e.LastSeen) < window
		e.Count++
		e.LastSeen = now
		if label != "" {
			e.Label = label
		}
	} else {
		e = &DedupeEntry{Key: key, Label: label, Count: 1, FirstSeen: now, LastSeen: now}
	}
	if err := s.save(e); err != nil {
		return seen, err
	}
	return seen, nil
}

// Entry returns the recorded entry for key, or nil when there is none (or it
// is corrupt, which Seen treats as absent too). A caller keeps it before Seen
// so it can put it back with Restore when the work the sighting stood for did
// not get done.
func (s *DedupeStore) Entry(key string) (*DedupeEntry, error) {
	if strings.TrimSpace(key) == "" {
		return nil, nil
	}
	return s.load(key)
}

// Forget removes the entry for key, so the next sighting is unseen. A missing
// entry is not an error.
func (s *DedupeStore) Forget(key string) error {
	if strings.TrimSpace(key) == "" {
		return nil
	}
	if err := os.Remove(s.path(key)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Restore puts key back to prev, the entry Entry returned before a Seen call:
// prev nil forgets the key. It undoes a sighting whose work failed or was
// skipped, so a retry of the same event runs instead of being deduped.
func (s *DedupeStore) Restore(key string, prev *DedupeEntry) error {
	if prev == nil {
		return s.Forget(key)
	}
	e := *prev
	e.Key = key
	return s.save(&e)
}

func (s *DedupeStore) load(key string) (*DedupeEntry, error) {
	raw, err := os.ReadFile(s.path(key))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var e DedupeEntry
	if err := json.Unmarshal(raw, &e); err != nil {
		// A corrupt entry must not wedge dedupe: treat it as absent so the sighting
		// is re-recorded cleanly rather than failing the run.
		return nil, nil
	}
	return &e, nil
}

func (s *DedupeStore) save(e *DedupeEntry) error {
	raw, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return err
	}
	return ledger.WriteFileAtomic(s.path(e.Key), append(raw, '\n'), 0o644)
}

// Prune deletes entries whose last sighting is older than window, keeping the
// dedupe directory from growing without bound. It returns how many it removed.
func (s *DedupeStore) Prune(now time.Time, window time.Duration) (int, error) {
	if window <= 0 {
		window = DedupeWindow
	}
	ents, err := os.ReadDir(s.dir())
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	for _, de := range ents {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".json") {
			continue
		}
		key := strings.TrimSuffix(de.Name(), ".json")
		e, err := s.load(key)
		if err != nil || e == nil {
			continue
		}
		if now.UTC().Sub(e.LastSeen) >= window {
			if err := os.Remove(s.path(key)); err == nil {
				removed++
			}
		}
	}
	return removed, nil
}
