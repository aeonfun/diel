package update

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/ledger"
	"github.com/aeonfun/diel/internal/pack"
)

// Status is one update check: what the workspace runs, what its channel
// offers, and which packs have news.
type Status struct {
	Repo    string `json:"repo"`
	Channel string `json:"channel"`
	// Current is the tag or commit the workspace runs ("" = unknown) and
	// CurrentFrom where that came from: "pin" ([actions] source_ref), "lock"
	// (diel.lock), "binary" (this build) or "unpinned" (source_ref names
	// no fixed version, so every Actions run builds the newest default branch).
	Current     string `json:"current"`
	CurrentFrom string `json:"current_from"`
	Latest      string `json:"latest,omitempty"`
	LatestURL   string `json:"latest_url,omitempty"`
	Notes       string `json:"notes,omitempty"`
	Behind      bool   `json:"behind"`
	// Ahead is how many commits Latest is past Current, when known.
	Ahead int `json:"ahead,omitempty"`
	// PastLatest: Current is a commit already past Latest (a build from main),
	// so Latest is a downgrade and is not offered.
	PastLatest bool         `json:"past_latest,omitempty"`
	SelfSource bool         `json:"self_source,omitempty"`
	Packs      []PackStatus `json:"packs,omitempty"`
	CheckedAt  time.Time    `json:"checked_at"`
	Error      string       `json:"error,omitempty"`
}

// PackStatus is one installed pack's update state.
type PackStatus struct {
	Name      string `json:"name"`
	Installed string `json:"installed,omitempty"`
	Latest    string `json:"latest,omitempty"`
	Behind    bool   `json:"behind"`
	// WithEngine marks a catalog pack, which ships inside the engine source
	// and moves with every engine update.
	WithEngine bool   `json:"with_engine,omitempty"`
	Error      string `json:"error,omitempty"`
}

// PacksBehind lists the packs with news.
func (s Status) PacksBehind() []string {
	var out []string
	for _, p := range s.Packs {
		if p.Behind {
			out = append(out, p.Name)
		}
	}
	return out
}

// Pending reports whether there is anything to apply.
func (s Status) Pending() bool { return s.Behind || len(s.PacksBehind()) > 0 }

// Key identifies what a status offers, so the operator is told about each
// offer once.
func (s Status) Key() string {
	k := s.Latest
	if !s.Behind {
		k = ""
	}
	for _, p := range s.Packs {
		if p.Behind {
			k += " " + p.Name + "@" + p.Latest
		}
	}
	return strings.TrimSpace(k)
}

// Summary is the one-line form for doctor, the TUI and run-due.
func (s Status) Summary() string {
	var parts []string
	if s.Behind {
		p := fmt.Sprintf("Diel %s is available (this workspace runs %s", Display(s.Latest), Display(s.Current))
		if s.Ahead == 1 {
			p += ", 1 commit behind"
		} else if s.Ahead > 1 {
			p += fmt.Sprintf(", %d commits behind", s.Ahead)
		}
		parts = append(parts, p+")")
	}
	if names := s.PacksBehind(); len(names) > 0 {
		parts = append(parts, "pack updates: "+strings.Join(names, ", "))
	}
	return strings.Join(parts, "; ")
}

// Current reads which engine version the workspace runs.
func Current(ws string, cfg *config.File, l Lock) (ref, from string) {
	if SelfSource(ws) {
		return "", "self"
	}
	if cfg != nil && strings.TrimSpace(cfg.Actions.SourceRepo) != "" {
		pin := strings.TrimSpace(cfg.Actions.SourceRef)
		if IsTag(pin) || IsSHA(pin) {
			return pin, "pin"
		}
		if sha, err := os.ReadFile(filepath.Join(ws, ".diel", "engine.sha")); err == nil && IsSHA(strings.TrimSpace(string(sha))) {
			return strings.TrimSpace(string(sha)), "unpinned"
		}
		return l.Version, "unpinned"
	}
	if l.Version != "" {
		return l.Version, "lock"
	}
	return BuildRef(), "binary"
}

// LatestOn finds the newest version on a channel. On stable that is the
// highest released tag, prereleases included only for a workspace already on
// one; on edge it is the head of the default branch.
func LatestOn(ctx context.Context, gh GitHub, repo, channel, current string) (ref, link, notes string, err error) {
	if channel == "edge" {
		sha, err := gh.Commit(ctx, repo, "")
		if err != nil {
			return "", "", "", err
		}
		link = webURL(repo, "/commits/"+sha)
		if current != "" && current != sha {
			link = webURL(repo, "/compare/"+current+"..."+sha)
		}
		return sha, link, "", nil
	}
	rels, err := gh.Releases(ctx, repo)
	if err != nil {
		return "", "", "", err
	}
	pre := Prerelease(current)
	var best *Release
	for i := range rels {
		r := &rels[i]
		if r.Draft || !IsTag(r.Tag) || (Prerelease(r.Tag) && !pre) || preDiel[r.Tag] {
			continue
		}
		if best == nil || Compare(r.Tag, best.Tag) > 0 {
			best = r
		}
	}
	if best == nil {
		return "", "", "", nil
	}
	return best.Tag, best.HTMLURL, firstLines(best.Body, 12), nil
}

func firstLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")), "\n")
	// Notes that are only headings (an empty generated changelog) say nothing.
	content := false
	for _, l := range lines {
		if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "#") {
			content = true
		}
	}
	if !content {
		return ""
	}
	if len(lines) > n {
		lines = append(lines[:n], "...")
	}
	return strings.Join(lines, "\n")
}

// Check asks the source repo what the workspace's channel offers and which
// packs moved. A failed lookup comes back in Status.Error with what is known.
func Check(ctx context.Context, ws string, cfg *config.File, gh GitHub, now time.Time) Status {
	l, _, _ := ReadLock(ws)
	st := Status{Repo: SourceRepo(ws, cfg, l), Channel: channelOf(cfg), CheckedAt: now.UTC()}
	st.Current, st.CurrentFrom = Current(ws, cfg, l)
	if st.CurrentFrom == "self" {
		st.SelfSource = true
		return st
	}
	if found := Legacy(ws, cfg); len(found) > 0 {
		st.Error = LegacyAdvice(found)
		return st
	}
	if msg := PinMismatch(ws, cfg); msg != "" {
		st.Error = msg
		return st
	}
	latest, link, notes, err := LatestOn(ctx, gh, st.Repo, st.Channel, st.Current)
	if err != nil {
		st.Error = err.Error()
	} else {
		st.Latest, st.LatestURL, st.Notes = latest, link, notes
		st.Behind = behind(st.Channel, st.Current, latest, st.CurrentFrom)
		if st.Behind && st.Current != "" {
			if n, status, err := gh.Compare(ctx, st.Repo, st.Current, latest); err == nil {
				st.Ahead = n
				// A commit pin already past the latest release (a build from
				// main) is not behind it: offering the tag would be a downgrade.
				if st.CurrentFrom != "unpinned" && (status == "behind" || status == "identical") {
					st.Behind, st.Ahead = false, 0
					st.PastLatest = status == "behind"
				}
			}
		}
	}
	st.Packs = packStatus(ctx, ws)
	return st
}

func behind(channel, current, latest, from string) bool {
	if latest == "" || current == latest {
		return false
	}
	if from == "unpinned" {
		// The engine floats: pinning it is the offer.
		return true
	}
	if channel == "stable" && IsTag(current) {
		return preDiel[current] || Compare(latest, current) > 0
	}
	return true
}

// preDiel holds the Aeon Next releases cut before the rename. They carry aeon
// builds and higher numbers than Diel, which restarted its numbering: never offer
// them, and any Diel release is newer than them.
var preDiel = map[string]bool{"v0.7.0": true, "v0.7.1": true, "v0.7.2": true, "v0.7.3": true}

// packCheckTimeout bounds one pack's remote lookup.
const packCheckTimeout = 20 * time.Second

func packStatus(ctx context.Context, ws string) []PackStatus {
	lock, err := pack.LoadLock(ws)
	if err != nil {
		return nil
	}
	var out []PackStatus
	for _, e := range lock.Packs {
		ps := PackStatus{Name: e.Name, Installed: e.Commit}
		if pack.CatalogSource(e.Source) != "" {
			ps.WithEngine = true
			out = append(out, ps)
			continue
		}
		if !pack.RemoteSource(e.Source) || e.Commit == "" {
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, packCheckTimeout)
		sha, err := pack.RemoteHead(pctx, e.Source, e.Ref)
		cancel()
		if err != nil {
			ps.Error = err.Error()
		} else {
			ps.Latest = sha
			ps.Behind = sha != e.Commit
		}
		out = append(out, ps)
	}
	return out
}

// cacheFile holds the last check, for doctor, the TUI and the next tick.
func cacheFile(ws string) string { return filepath.Join(ws, ".diel", "update-check.json") }

// SaveCache stores a check result.
func SaveCache(ws string, s Status) error {
	if err := os.MkdirAll(filepath.Join(ws, ".diel"), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return ledger.WriteFileAtomic(cacheFile(ws), append(raw, '\n'), 0o644)
}

// FreshCache is LoadCache minus a check made while the workspace ran another
// version: after an update, rollback or hand edit of the pin, the old result
// would keep offering the update just applied.
func FreshCache(ws string, cfg *config.File) (Status, bool) {
	st, ok := LoadCache(ws)
	if !ok {
		return Status{}, false
	}
	l, _, _ := ReadLock(ws)
	if cur, _ := Current(ws, cfg, l); cur != st.Current {
		return Status{}, false
	}
	return st, true
}

// LoadCache reads the last check.
func LoadCache(ws string) (Status, bool) {
	raw, err := os.ReadFile(cacheFile(ws))
	if err != nil {
		return Status{}, false
	}
	var s Status
	if json.Unmarshal(raw, &s) != nil {
		return Status{}, false
	}
	return s, true
}

// NowLabel is the "now" line of an update plan. A migrated lock (base_repo
// set) names the MiniAeon commit the workspace's files came from, whatever
// [actions] source_ref migrate already moved to: that commit is what the
// update merges from.
func NowLabel(current string, l Lock) string {
	if l.BaseRepo != "" && l.Version != "" {
		return Display(l.Version) + " (MiniAeon, " + l.BaseRepo + ")"
	}
	return Display(current)
}
