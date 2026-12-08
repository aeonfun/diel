package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scope"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// IdleMaxAge bounds the skip_if_unchanged skip: a skill whose inputs have not
// changed still runs once this long after its last successful run, so upkeep
// that does not depend on new input (pruning stale entries) is never starved.
const IdleMaxAge = 7 * 24 * time.Hour

// idleLogDir is where the engine and skills append daily logs. In files under
// it the engine's own entries and the skill's own sections are not input.
const idleLogDir = "memory/logs"

// inputFingerprint hashes a skill's skip_if_unchanged inputs: every regular
// file under the listed paths, sorted by path, plus the run's var. Symlinks are
// skipped. In a daily log, a section whose heading ends with the engine marker
// or is the skill's own "### <name>" is dropped, and so are blank lines, so the
// engine's entry for the skill's last run (written after it) and the skill's
// own notes never read as new input. A file left empty by that is skipped, so
// a new day's log holding only engine entries is not a change either.
func inputFingerprint(workspace, name, v string, paths []string) (string, error) {
	files := map[string][]byte{}
	for _, p := range paths {
		root := filepath.Join(workspace, filepath.FromSlash(p))
		info, err := os.Lstat(root)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			continue
		}
		err = filepath.WalkDir(root, func(full string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.Type().IsRegular() {
				return nil
			}
			rel, err := filepath.Rel(workspace, full)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			b, _, err := scope.ReadFileNoFollow(workspace, rel)
			if errors.Is(err, scope.ErrNotRegular) {
				return nil
			}
			if err != nil {
				return err
			}
			if strings.HasPrefix(rel, idleLogDir+"/") && strings.HasSuffix(rel, ".md") {
				b = []byte(stripOwnLogSections(string(b), name))
				if len(b) == 0 {
					return nil
				}
			}
			files[rel] = b
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	h.Write([]byte("var\x00" + v + "\x00"))
	for _, k := range keys {
		h.Write([]byte(k + "\x00"))
		h.Write(files[k])
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// stripOwnLogSections drops from a daily log every section that is not input
// for skill name: one whose heading ends with ledger.EngineLogMarker, or the
// skill's own "### <name>" section. A section runs from its heading to the next
// heading of level 1 to 3. Blank lines are dropped too, so the separator before
// an appended entry does not count as a change.
func stripOwnLogSections(text, name string) string {
	own := "### " + name
	var out []string
	drop := false
	for _, line := range strings.Split(text, "\n") {
		t := strings.TrimSpace(line)
		if logHeading(t) {
			drop = strings.HasSuffix(t, ledger.EngineLogMarker) || t == own || strings.HasPrefix(t, own+" ")
		}
		if drop || t == "" {
			continue
		}
		out = append(out, strings.TrimRight(line, " \t\r"))
	}
	return strings.Join(out, "\n")
}

// logHeading reports whether a trimmed line is a markdown heading of level 1 to 3.
func logHeading(t string) bool {
	for _, p := range []string{"# ", "## ", "### "} {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}

// lastSuccess is the newest completed, successful run of the skill other than
// self, or nil.
func lastSuccess(store *ledger.Store, name, self string) *ledger.Record {
	recs, err := store.List()
	if err != nil {
		return nil
	}
	var best *ledger.Record
	for _, r := range recs {
		if r.ID == self || r.Skill != name || r.Status != ledger.StatusCompleted || r.SkillSuccess == nil || !*r.SkillSuccess || r.CompletedAt == nil {
			continue
		}
		if best == nil || r.CompletedAt.After(*best.CompletedAt) {
			best = r
		}
	}
	return best
}

// idleSkip returns the skip reason for a scheduled run of a skill whose
// skip_if_unchanged inputs are the same as after its last successful run, or ""
// to run. Only the scheduler's own runs skip: a run by hand, an event or a
// delegated child always runs. A last run with no fingerprint (one from before
// the field, or before the skill declared it) never makes a run idle, and
// neither does one older than IdleMaxAge.
func idleSkip(workspace string, store *ledger.Store, sk *skill.Skill, rec *ledger.Record, v string, now time.Time) string {
	if len(sk.SkipIfUnchanged) == 0 || rec.ParentRunID != "" {
		return ""
	}
	if rec.TriggerKind != "schedule" && rec.TriggerKind != "reactive" {
		return ""
	}
	last := lastSuccess(store, sk.Name, rec.ID)
	if last == nil || last.InputFingerprint == "" || now.Sub(*last.CompletedAt) >= IdleMaxAge {
		return ""
	}
	fp, err := inputFingerprint(workspace, sk.Name, v, sk.SkipIfUnchanged)
	if err != nil || fp != last.InputFingerprint {
		return ""
	}
	return skillSkipPrefix + "no new input in " + strings.Join(sk.SkipIfUnchanged, ", ") + " since run " + last.ID
}
