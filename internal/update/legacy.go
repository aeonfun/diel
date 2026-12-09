package update

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/merge3"
	"github.com/aeonfun/aeon-next/internal/scaffold"
	"github.com/aeonfun/aeon-next/internal/setup"
	"github.com/aeonfun/aeon-next/internal/version"
)

// MiniAeon is what Aeon Next was called before it moved to aeonfun/aeon-next.
// Its workspaces carry the old names: a miniaeon launcher and lock, workflows
// named miniaeon*.yml with "# miniaeon:" markers, and an engine pin and lock
// pointing at the old repo, which is now an archive. `aeon update` followed
// that archive (and offered its old release as an update), so it refuses
// until `aeon update migrate` moves the names over.

// legacyRepos are the engine repos of MiniAeon-era workspaces.
var legacyRepos = map[string]bool{"aeonfun/miniaeon": true, "aeonfun/aeon-next-archive": true}

// LegacyRepo reports whether repo is the old MiniAeon engine repo.
func LegacyRepo(repo string) bool { return legacyRepos[strings.ToLower(strings.TrimSpace(repo))] }

// legacyRenames maps MiniAeon-era workspace paths to today's.
var legacyRenames = map[string]string{
	"miniaeon":                               "aeon",
	"miniaeon.lock":                          LockFile,
	".github/workflows/miniaeon.yml":         ".github/workflows/aeon.yml",
	".github/workflows/miniaeon-secrets.yml": ".github/workflows/aeon-secrets.yml",
}

// Legacy lists what marks ws as a MiniAeon-era workspace still to migrate
// (empty when there is nothing).
func Legacy(ws string, cfg *config.File) []string {
	var out []string
	root := scaffold.RepoRoot(ws)
	for _, old := range sortedKeys(legacyRenames) {
		if _, err := os.Stat(legacyPath(ws, root, old)); err == nil {
			out = append(out, old)
		}
	}
	if l, ok, _ := ReadLock(ws); ok && LegacyRepo(l.Repo) {
		out = append(out, LockFile+" repo "+l.Repo)
	}
	if cfg != nil && LegacyRepo(cfg.Actions.SourceRepo) {
		out = append(out, "[actions] source_repo "+cfg.Actions.SourceRepo)
	}
	if raw, err := os.ReadFile(scaffold.WorkflowPath(ws)); err == nil && strings.Contains(string(raw), "# miniaeon:") {
		out = append(out, ".github/workflows/aeon.yml has # miniaeon: markers")
	}
	return out
}

// LegacyAdvice is the refusal for a MiniAeon-era workspace.
func LegacyAdvice(found []string) string {
	return "this workspace is still set up for MiniAeon (" + strings.Join(found, "; ") + "), whose engine repo is now an archive: run `aeon update migrate` first, then `aeon update` (see docs/updating.md)"
}

// legacyPath is a workspace path on disk; the workflows live at the repo root.
func legacyPath(ws, root, p string) string {
	if strings.HasPrefix(p, ".github/") {
		return filepath.Join(root, filepath.FromSlash(p))
	}
	return filepath.Join(ws, filepath.FromSlash(p))
}

// MigrateReport is what `aeon update migrate` did, or would do.
type MigrateReport struct {
	Changed   []string // workspace paths written or removed
	Steps     []string // what was done, one line each
	Secrets   []string // "MINIAEON_X -> AEON_X" repo secrets to set again
	Manual    []string // what only the operator can do
	Committed bool
}

var oldSecretRe = regexp.MustCompile(`secrets\.(MINIAEON_[A-Z0-9_]+)\b`)

// Migrate moves a MiniAeon-era workspace to today's names so `aeon update`
// can bring it to the current templates:
//
//   - miniaeon.lock becomes aeon.lock, its file keys renamed and its repo set
//     to aeonfun/aeon-next on the stable channel;
//   - the old launcher and the miniaeon*.yml workflows are removed (the update
//     adds the new ones; running both workflows would run every skill twice);
//   - [actions] source_repo moves off the archive, [update] channel edge
//     becomes stable, and [secrets.pass] MINIAEON_* names become AEON_*;
//   - memory/update.json (the last update announced, from the old repo) goes.
//
// It lists the repo secrets to set again under their new names (the values
// cannot be read back) and what is left on this machine. In a git checkout
// the result is one commit. dry reports without writing.
func Migrate(ws string, dry bool) (MigrateReport, error) {
	var rep MigrateReport
	root := scaffold.RepoRoot(ws)
	cfgPath := filepath.Join(ws, "aeon.toml")
	if _, err := os.Stat(cfgPath); err != nil {
		return rep, err
	}

	// The lock: the old one if there is no new one yet.
	lockFrom := LockFile
	if _, err := os.Stat(filepath.Join(ws, LockFile)); err != nil {
		if _, err := os.Stat(filepath.Join(ws, "miniaeon.lock")); err == nil {
			lockFrom = "miniaeon.lock"
		}
	}
	var lock Lock
	haveLock := false
	if raw, err := os.ReadFile(filepath.Join(ws, lockFrom)); err == nil {
		if err := json.Unmarshal(raw, &lock); err != nil {
			return rep, fmt.Errorf("%s: %w", lockFrom, err)
		}
		haveLock = true
	}
	if lock.Files == nil {
		lock.Files = map[string]string{}
	}

	// Secrets the old workflows read, before they go.
	secretSet := map[string]bool{}
	for _, old := range []string{".github/workflows/miniaeon.yml", ".github/workflows/miniaeon-secrets.yml", ".github/workflows/aeon.yml", ".github/workflows/aeon-secrets.yml"} {
		raw, err := os.ReadFile(legacyPath(ws, root, old))
		if err != nil {
			continue
		}
		for _, m := range oldSecretRe.FindAllStringSubmatch(string(raw), -1) {
			secretSet[m[1]] = true
		}
	}

	var removes []string
	for _, old := range sortedKeys(legacyRenames) {
		if old == "miniaeon.lock" {
			continue
		}
		p := legacyPath(ws, root, old)
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		edited := lock.Files[old] != "" && merge3.Hash(raw) != lock.Files[old]
		removes = append(removes, old)
		line := "removed " + old + " (the update adds " + legacyRenames[old] + ")"
		if edited {
			line += "; you had edited it, your copy is in git history"
		}
		rep.Steps = append(rep.Steps, line)
	}
	// A workflow already renamed by hand but still the MiniAeon one.
	if raw, err := os.ReadFile(scaffold.WorkflowPath(ws)); err == nil && strings.Contains(string(raw), "# miniaeon:") {
		removes = append(removes, ".github/workflows/aeon.yml")
		rep.Steps = append(rep.Steps, "removed .github/workflows/aeon.yml (it is the MiniAeon workflow; the update adds the current one)")
	}
	if raw, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "aeon-secrets.yml")); err == nil && strings.Contains(string(raw), "MINIAEON_") {
		removes = append(removes, ".github/workflows/aeon-secrets.yml")
		rep.Steps = append(rep.Steps, "removed .github/workflows/aeon-secrets.yml (the MiniAeon one; the update adds the current one)")
	}

	// The new lock: renamed keys, and no entry for a removed file, so the
	// update adds the new one instead of merging against the old.
	newLock := Lock{Version: lock.Version, Repo: lock.Repo, Channel: lock.Channel, UpdatedAt: lock.UpdatedAt, Files: map[string]string{}}
	removed := map[string]bool{}
	for _, r := range removes {
		removed[r] = true
		removed[legacyRenames[r]] = true
	}
	for p, h := range lock.Files {
		if removed[p] {
			continue
		}
		if np, ok := legacyRenames[p]; ok {
			p = np
		}
		newLock.Files[p] = h
	}
	if LegacyRepo(newLock.Repo) || newLock.Repo == "" {
		newLock.Repo = DefaultRepo
	}
	if newLock.Channel == "edge" || newLock.Channel == "" {
		newLock.Channel = "stable"
	}
	lockChanged := lockFrom != LockFile || !haveLock || newLock.Repo != lock.Repo || newLock.Channel != lock.Channel || len(newLock.Files) != len(lock.Files)
	if !lockChanged {
		for p := range lock.Files {
			if _, ok := newLock.Files[p]; !ok {
				lockChanged = true
			}
		}
	}
	if lockChanged {
		if lockFrom != LockFile {
			rep.Steps = append(rep.Steps, "miniaeon.lock -> aeon.lock (repo "+newLock.Repo+", channel "+newLock.Channel+")")
		} else {
			rep.Steps = append(rep.Steps, "aeon.lock: repo "+newLock.Repo+", channel "+newLock.Channel)
		}
	}

	// aeon.toml.
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		return rep, err
	}
	cfg, err := config.ParseBytes(rawCfg, ws)
	if err != nil {
		return rep, fmt.Errorf("aeon.toml: %w", err)
	}
	newCfg := string(rawCfg)
	var renamedKeys []string
	lines := strings.Split(newCfg, "\n")
	for i, ln := range lines {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "MINIAEON_") && strings.Contains(t, "=") {
			key := strings.TrimSpace(t[:strings.Index(t, "=")])
			lines[i] = strings.Replace(ln, "MINIAEON_", "AEON_", 1)
			renamedKeys = append(renamedKeys, key)
		}
	}
	newCfg = strings.Join(lines, "\n")
	if len(renamedKeys) > 0 {
		rep.Steps = append(rep.Steps, "aeon.toml: "+strings.Join(renamedKeys, ", ")+" renamed to AEON_*")
	}
	sourceMoves := LegacyRepo(cfg.Actions.SourceRepo)
	ref := ""
	if version.IsRelease() {
		ref = version.Tag()
	}
	if sourceMoves {
		line := fmt.Sprintf("aeon.toml: [actions] source_repo %s -> %s", cfg.Actions.SourceRepo, DefaultRepo)
		if ref != "" {
			line += ", source_ref " + ref
		}
		rep.Steps = append(rep.Steps, line)
	}
	channelMoves := cfg.Update.Channel == "edge" && (LegacyRepo(lock.Repo) || sourceMoves)
	if channelMoves {
		rep.Steps = append(rep.Steps, `aeon.toml: [update] channel "edge" -> "stable" (Aeon Next has releases; set it back to "edge" to follow every commit)`)
	}
	if cfg.OMP.Profile == "miniaeon" {
		rep.Manual = append(rep.Manual, `[omp] profile is still "miniaeon": kept, because your logins live under that profile. To use the default "aeon", set it and run `+"`aeon auth login`"+` again`)
	}

	notice := filepath.Join(ws, filepath.FromSlash(NoticeFile))
	dropNotice := false
	if raw, err := os.ReadFile(notice); err == nil && haveLock && (LegacyRepo(lock.Repo) || lockFrom != LockFile) && len(raw) > 0 {
		dropNotice = true
		rep.Steps = append(rep.Steps, "removed "+NoticeFile+" (the last update announced was from the old repo)")
	}

	for _, s := range sortedKeys(secretSet) {
		rep.Secrets = append(rep.Secrets, s+" -> AEON_"+strings.TrimPrefix(s, "MINIAEON_"))
	}
	rep.Manual = append(rep.Manual, machineLeftovers(ws)...)
	var envOld []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "MINIAEON_") {
			envOld = append(envOld, k)
		}
	}
	if len(envOld) > 0 {
		sort.Strings(envOld)
		rep.Manual = append(rep.Manual, "your shell still sets "+strings.Join(envOld, ", ")+": the engine reads the AEON_* names now, rename them where you export them")
	}

	if dry {
		return rep, nil
	}

	// Writes.
	for _, r := range removes {
		p := legacyPath(ws, root, r)
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return rep, err
		}
		rep.Changed = append(rep.Changed, r)
	}
	if lockChanged {
		if err := WriteLock(ws, newLock); err != nil {
			return rep, err
		}
		rep.Changed = append(rep.Changed, LockFile)
		if lockFrom != LockFile {
			if err := os.Remove(filepath.Join(ws, lockFrom)); err != nil && !os.IsNotExist(err) {
				return rep, err
			}
			rep.Changed = append(rep.Changed, lockFrom)
		}
	}
	if newCfg != string(rawCfg) {
		if err := ledger.WriteFileAtomic(cfgPath, []byte(newCfg), 0o644); err != nil {
			return rep, err
		}
	}
	if sourceMoves {
		if err := setup.SetActionsSource(ws, DefaultRepo, ref); err != nil {
			return rep, err
		}
	}
	if channelMoves {
		if err := setup.SetUpdateChannel(ws, "stable"); err != nil {
			return rep, err
		}
	}
	if newCfg != string(rawCfg) || sourceMoves || channelMoves {
		rep.Changed = append(rep.Changed, "aeon.toml")
	}
	if dropNotice {
		if err := os.Remove(notice); err != nil && !os.IsNotExist(err) {
			return rep, err
		}
		rep.Changed = append(rep.Changed, NoticeFile)
	}
	if _, err := config.Load(cfgPath); err != nil {
		return rep, fmt.Errorf("aeon.toml does not load after the migration: %w", err)
	}
	if len(rep.Changed) > 0 && inGit(ws) {
		ok, err := commitPaths(ws, rep.Changed, "aeon: migrate from MiniAeon")
		if err != nil {
			return rep, err
		}
		rep.Committed = ok
	}
	return rep, nil
}

// machineLeftovers lists MiniAeon state on this machine, outside the repo.
func machineLeftovers(ws string) []string {
	var out []string
	for _, d := range []string{".miniaeon", ".miniaeon-src"} {
		if st, err := os.Stat(filepath.Join(ws, d)); err == nil && st.IsDir() {
			out = append(out, fmt.Sprintf("%s/ is MiniAeon's local state and is not used any more: delete it (Aeon Next keeps its own in .aeon/)", d))
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return out
	}
	oldEnv := filepath.Join(home, "Library", "Application Support", "miniaeon")
	if _, err := os.Stat(oldEnv); err == nil {
		out = append(out, fmt.Sprintf("%q holds the old daemon settings (daemon.env): copy what you still need to %q", oldEnv, filepath.Join(home, "Library", "Application Support", "aeon")))
	}
	agents, _ := filepath.Glob(filepath.Join(home, "Library", "LaunchAgents", "fun.aeon.miniaeon.*.plist"))
	for _, a := range agents {
		out = append(out, fmt.Sprintf("the old scheduler is still installed: launchctl bootout gui/%d %q && rm %q (then `aeon daemon install` if this machine runs the schedule)", os.Getuid(), a, a))
	}
	return out
}

// PrintMigrate writes a migrate report for the operator.
func PrintMigrate(w io.Writer, rep MigrateReport, dry bool) {
	if len(rep.Steps) == 0 && len(rep.Secrets) == 0 && len(rep.Manual) == 0 {
		fmt.Fprintln(w, "nothing to migrate: this workspace has no MiniAeon names left")
		return
	}
	if dry {
		fmt.Fprintln(w, "would migrate:")
	} else {
		fmt.Fprintln(w, "migrated:")
	}
	for _, s := range rep.Steps {
		fmt.Fprintln(w, "  - "+s)
	}
	if rep.Committed {
		fmt.Fprintln(w, "  committed: aeon: migrate from MiniAeon")
	}
	if len(rep.Secrets) > 0 {
		fmt.Fprintln(w, "repo secrets to set again under their new names (GitHub cannot read the old values back; `aeon secrets push --from pass` does it from pass):")
		for _, s := range rep.Secrets {
			fmt.Fprintln(w, "  - "+s)
		}
	}
	for _, m := range rep.Manual {
		fmt.Fprintln(w, "  to do: "+m)
	}
	if !dry {
		fmt.Fprintln(w, "next: `aeon update --here` (or `aeon update --to <version> --here`) brings the launcher, workflows, .gitignore and skills to the current templates; then `aeon secrets workflow`, `aeon doctor`, and push")
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
