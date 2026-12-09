package doctor

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/merge3"
	"github.com/aeonfun/aeon-next/internal/setup"
	"github.com/aeonfun/aeon-next/internal/update"
	"github.com/aeonfun/aeon-next/internal/version"
)

// updateFindings reports the update state from local records only: the last
// check (`aeon update check` or a scheduled tick refreshes it), an update
// stopped on conflicts, conflict markers left in an engine-owned file, and an
// engine pin that names no fixed version.
func updateFindings(cfg *config.File, now time.Time) []Finding {
	ws := cfg.WorkspaceDir
	if update.SelfSource(ws) {
		return nil
	}
	var out []Finding
	if found := update.Legacy(ws, cfg); len(found) > 0 {
		out = append(out, Finding{"warn", update.LegacyAdvice(found)})
	}
	for _, d := range []string{".miniaeon", ".miniaeon-src"} {
		if st, err := os.Stat(filepath.Join(ws, d)); err == nil && st.IsDir() {
			out = append(out, Finding{"warn", d + "/ is MiniAeon's local state, which Aeon Next never reads (it uses .aeon/): delete it once you have migrated"})
		}
	}
	if l, ok, _ := update.ReadLock(ws); ok && l.Repo != "" && !update.LegacyRepo(l.Repo) {
		if repo := strings.TrimSpace(cfg.Actions.SourceRepo); repo != "" && !strings.EqualFold(repo, l.Repo) {
			if _, _, pinned := setup.WorkflowEnginePin(ws); !pinned {
				out = append(out, Finding{"warn", fmt.Sprintf("%s says the engine comes from %s but [actions] source_repo says %s, and no workflow pin settles it: `aeon update` follows %s. Run `aeon source set <owner/repo>` to pick one", update.LockFile, l.Repo, repo, l.Repo)})
			}
		}
	}
	if p, ok := update.LoadPending(ws); ok {
		out = append(out, Finding{"warn", fmt.Sprintf("update to %s is waiting on conflicts in %s: fix them, then `aeon update continue` (or `aeon update abort`)", update.Display(p.To), strings.Join(p.Conflicts, ", "))})
	}
	lock, haveLock, err := update.ReadLock(ws)
	switch {
	case err != nil:
		out = append(out, Finding{"warn", update.LockFile + ": " + err.Error()})
	case !haveLock:
		out = append(out, Finding{"warn", update.LockFile + " is missing: the next `aeon update` has to work out which engine files you edited from the version this workspace runs"})
	}
	var marked []string
	for p := range lock.Files {
		if b, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(p))); err == nil && merge3.HasMarkers(b) {
			marked = append(marked, p)
		}
	}
	if len(marked) > 0 {
		out = append(out, Finding{"error", "conflict markers (<<<<<<<) left in " + strings.Join(marked, ", ")})
	}
	if repo := strings.TrimSpace(cfg.Actions.SourceRepo); repo != "" {
		ref := strings.TrimSpace(cfg.Actions.SourceRef)
		if !update.IsTag(ref) && !update.IsSHA(ref) {
			name := ref
			if name == "" {
				name = "default branch"
			}
			out = append(out, Finding{"warn", fmt.Sprintf("engine not pinned: [actions] source_ref is %q, so every Actions run builds the newest %s of %s; `aeon update` pins it to a release", ref, name, repo)})
		} else if self := update.SelfTarget(version.IsRelease()); self != "" && update.IsTag(ref) && version.Tag() != ref {
			out = append(out, Finding{"ok", fmt.Sprintf("this binary is %s and the workspace runs %s; `aeon update` brings the binary along", version.Tag(), ref)})
		}
	}
	st, ok := update.FreshCache(ws, cfg)
	switch {
	case !ok:
		if cfg.UpdateCheck() {
			out = append(out, Finding{"ok", "update: not checked yet (`aeon update check`)"})
		}
	case st.Error != "":
		out = append(out, Finding{"warn", "update check failed " + ago(now, st.CheckedAt) + ": " + st.Error})
	case st.Pending():
		out = append(out, Finding{"warn", "update: " + st.Summary() + "; run `aeon update`"})
	default:
		out = append(out, Finding{"ok", fmt.Sprintf("update: up to date on %s (%s channel, checked %s)", update.Display(st.Current), st.Channel, ago(now, st.CheckedAt))})
	}
	return out
}

func ago(now, t time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Hour:
		return "just now"
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}
