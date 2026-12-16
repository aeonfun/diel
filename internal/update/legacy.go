package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/due"
	"github.com/aeonfun/diel/internal/gitpub"
	"github.com/aeonfun/diel/internal/ledger"
	"github.com/aeonfun/diel/internal/merge3"
	"github.com/aeonfun/diel/internal/scaffold"
	"github.com/aeonfun/diel/internal/secrets"
	"github.com/aeonfun/diel/internal/setup"
	"github.com/aeonfun/diel/internal/version"
)

// Diel had two earlier names, and a workspace from either still carries
// them (see legacyEras): a launcher, lock and workflows named after the old
// product, "# <name>:" workflow markers, <NAME>_* secrets and env names, and
// an engine pin and lock pointing at the old engine repo. `diel update`
// refuses such a workspace until `diel update migrate` moves the names over.

// legacyEra is one earlier name of Diel.
type legacyEra struct {
	product string   // what it was called: "MiniAeon", "Aeon Next"
	word    string   // its launcher, lock, workflow, marker and ping name
	env     string   // its env and secret prefix
	repos   []string // its engine repos
	// archive: the old repo does not carry Diel's history, so a migrated
	// lock keeps it as base_repo for the first update's merge base. Aeon
	// Next's repo was renamed to aeonfun/diel (GitHub redirects the old
	// name), so its commits and tags are Diel's.
	archive bool
	envRe   *regexp.Regexp
}

var legacyEras = []legacyEra{
	{product: "MiniAeon", word: "miniaeon", env: "MINIAEON_", repos: []string{"aeonfun/miniaeon", "aeonfun/aeon-next-archive"}, archive: true, envRe: regexp.MustCompile(`\bMINIAEON_[A-Z0-9_]*`)},
	{product: "Aeon Next", word: "aeon", env: "AEON_", repos: []string{"aeonfun/aeon-next"}, envRe: regexp.MustCompile(`\bAEON_[A-Z0-9_]*`)},
}

// legacyConfig is the config file name of both earlier eras.
const legacyConfig = "aeon.toml"

// keptEnv is an AEON_ name that is not the engine's (the AeonFee token
// contract's settings), so it is never renamed.
func keptEnv(name string) bool { return strings.HasPrefix(name, "AEON_FEE_") }

// legacyEnv reports the era whose env prefix name has, if any.
func legacyEnv(name string) (legacyEra, bool) {
	for _, e := range legacyEras {
		if strings.HasPrefix(name, e.env) && !keptEnv(name) {
			return e, true
		}
	}
	return legacyEra{}, false
}

// dielEnv is an old env or secret name under today's prefix.
func dielEnv(name string) string {
	if e, ok := legacyEnv(name); ok {
		return "DIEL_" + strings.TrimPrefix(name, e.env)
	}
	return name
}

// hasLegacyEnv reports whether text uses one of era e's env names.
func hasLegacyEnv(e legacyEra, text string) bool {
	for _, m := range e.envRe.FindAllString(text, -1) {
		if !keptEnv(m) {
			return true
		}
	}
	return false
}

// repoEra is the era whose engine repo repo is.
func repoEra(repo string) (legacyEra, bool) {
	repo = strings.ToLower(strings.TrimSpace(repo))
	for _, e := range legacyEras {
		if slices.Contains(e.repos, repo) {
			return e, true
		}
	}
	return legacyEra{}, false
}

// LegacyRepo reports whether repo is an old (MiniAeon or Aeon Next) engine repo.
func LegacyRepo(repo string) bool { _, ok := repoEra(repo); return ok }

// archiveRepo reports whether repo is an old engine repo without Diel's history.
func archiveRepo(repo string) bool { e, ok := repoEra(repo); return ok && e.archive }

// pathEra is the era a legacyRenames path (or a workflow file name) is named for.
func pathEra(p string) (legacyEra, bool) {
	name := path.Base(p)
	for _, e := range legacyEras {
		switch name {
		case e.word, e.word + ".lock", e.word + ".yml", e.word + "-secrets.yml", e.word + ".yml" + editedSuffix, e.word + "-secrets.yml" + editedSuffix:
			return e, true
		}
	}
	return legacyEra{}, false
}

// productOf names the era of p, "an old" one when it has none.
func productOf(p string) string {
	if e, ok := pathEra(p); ok {
		return e.product
	}
	return "old"
}

// legacyRenames maps old workspace paths to today's.
var legacyRenames = func() map[string]string {
	m := map[string]string{}
	for _, e := range legacyEras {
		m[e.word] = "diel"
		m[e.word+".lock"] = LockFile
		m[".github/workflows/"+e.word+".yml"] = ".github/workflows/diel.yml"
		m[".github/workflows/"+e.word+"-secrets.yml"] = ".github/workflows/diel-secrets.yml"
	}
	return m
}()

// legacyLocks are the old lock names, newest era first.
var legacyLocks = []string{"aeon.lock", "miniaeon.lock"}

// eraNamesHere reports whether era e's launcher and workflow names in ws are
// really that era's. "aeon" is also the launcher (./aeon) and Skill Runner
// workflow (.github/workflows/aeon.yml) of the Aeon product, now Diel Cloud
// (aeonfun/diel-cloud, whose runner is diel-cloud.yml with aeon.yml kept as
// a shim): a repo with those files but no aeon.toml or aeon.lock is an Aeon
// fork, not an Aeon Next workspace, and its files are not Diel's to move.
// Aeon Next always had one of the two next to them.
func eraNamesHere(ws string, e legacyEra) bool {
	if e.word != "aeon" {
		return true
	}
	for _, p := range []string{legacyConfig, "aeon.lock"} {
		if st, err := os.Stat(filepath.Join(ws, p)); err == nil && st.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// eraPathHere reports whether legacyRenames path old counts in ws (see
// eraNamesHere); the old locks always do.
func eraPathHere(ws, old string) bool {
	e, ok := pathEra(old)
	return !ok || strings.HasSuffix(old, ".lock") || eraNamesHere(ws, e)
}

// Legacy lists what marks ws as a MiniAeon or Aeon Next workspace still to
// migrate (empty when there is nothing).
func Legacy(ws string, cfg *config.File) []string {
	var out []string
	root := scaffold.RepoRoot(ws)
	if _, err := os.Stat(filepath.Join(ws, legacyConfig)); err == nil {
		out = append(out, legacyConfig)
	}
	for _, old := range sortedKeys(legacyRenames) {
		if !eraPathHere(ws, old) {
			continue
		}
		// Only a file counts: a folder named aeon/ is not the launcher.
		if st, err := os.Stat(legacyPath(ws, root, old)); err == nil && st.Mode().IsRegular() {
			out = append(out, old)
		}
	}
	if l, ok, _ := ReadLock(ws); ok && LegacyRepo(l.Repo) {
		out = append(out, LockFile+" repo "+l.Repo)
	}
	if cfg != nil && LegacyRepo(cfg.Actions.SourceRepo) {
		out = append(out, "[actions] source_repo "+cfg.Actions.SourceRepo)
	}
	if raw, err := os.ReadFile(scaffold.WorkflowPath(ws)); err == nil {
		for _, e := range legacyEras {
			if strings.Contains(string(raw), "# "+e.word+":") {
				out = append(out, ".github/workflows/diel.yml has # "+e.word+": markers")
			}
		}
	}
	return out
}

// LegacyAdvice is the refusal for a MiniAeon or Aeon Next workspace.
func LegacyAdvice(found []string) string {
	return "this workspace still has the names of an earlier Diel (MiniAeon or Aeon Next: " + strings.Join(found, "; ") + "): run `diel update migrate` first, then `diel update` (see docs/updating.md)"
}

// LegacyWorkspace finds, from dir up, a workspace that still has only the
// old config (aeon.toml, no diel.toml), which the engine no longer finds on
// its own: `diel update migrate` runs there.
func LegacyWorkspace(dir string) (string, bool) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "diel.toml")); err == nil {
			return "", false
		}
		if _, err := os.Stat(filepath.Join(dir, legacyConfig)); err == nil {
			return dir, true
		}
		up := filepath.Dir(dir)
		if up == dir {
			return "", false
		}
		dir = up
	}
}

// legacyPath is a workspace path on disk; the workflows live at the repo root.
func legacyPath(ws, root, p string) string {
	if strings.HasPrefix(p, ".github/") {
		return filepath.Join(root, filepath.FromSlash(p))
	}
	return filepath.Join(ws, filepath.FromSlash(p))
}

// lockKey is p as the lock names it: relative to ws ("../.github/..." for
// the workflows of a subdirectory workspace).
func lockKey(ws, root, p string) string {
	if !strings.HasPrefix(p, ".github/") {
		return p
	}
	rel, err := filepath.Rel(ws, legacyPath(ws, root, p))
	if err != nil {
		return p
	}
	return filepath.ToSlash(rel)
}

// lockHash is the lock's hash for p, in either key form.
func lockHash(l Lock, ws, root, p string) string {
	if h := l.Files[lockKey(ws, root, p)]; h != "" {
		return h
	}
	return l.Files[p]
}

// sameAsTemplate reports whether raw, an old workflow, is under today's names
// this build's template for now (a workflow path) once the managed regions
// are set aside: an old workflow nobody edited, whose engine pin init filled.
func sameAsTemplate(ws, root, now string, raw []byte) bool {
	files, err := scaffold.Managed(ws)
	if err != nil {
		return false
	}
	key := lockKey(ws, root, now)
	for _, f := range files {
		if f.Path == key {
			return scaffold.SameOutsideRegions([]byte(renameLegacyText(string(raw))), f.Content)
		}
	}
	return false
}

// renameLockKey is a lock key under today's name (a workflow in either key form).
func renameLockKey(p string) (string, bool) {
	if np, ok := legacyRenames[p]; ok {
		return np, true
	}
	dir, name := path.Split(p)
	if now, ok := legacyWorkflows[name]; ok && strings.HasSuffix(strings.TrimSuffix(dir, "/"), ".github/workflows") {
		return dir + now, true
	}
	return p, false
}

// MigrateReport is what `diel update migrate` did, or would do.
type MigrateReport struct {
	From    []string // the earlier names found: "MiniAeon", "Aeon Next"
	Changed []string // workspace paths written or removed
	Steps   []string // what was done, one line each
	Secrets []string // "AEON_X -> DIEL_X" repo secrets to set again
	// SecretsRepo is the GitHub repo whose secret list Secrets was checked
	// against ("" = not checked: Secrets is every name the old workflow
	// reads, set or not), and SecretsNote why it could not be checked.
	SecretsRepo string
	SecretsNote string
	// SecretsEnv: the old workflow's jobs use an environment, whose secrets
	// the repo and org lists leave out, so the names it reads were kept
	// unchecked next to the ones found set.
	SecretsEnv bool
	Manual     []string // what only the operator can do
	Committed  bool
}

// repoSecrets lists the names of the Actions secrets set on a GitHub repo
// (a variable for tests).
var repoSecrets = func(repo string) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return secrets.GHRepoSecrets(ctx, repo)
}

var oldSecretRe = regexp.MustCompile(`secrets\.((?:MINIAEON|AEON)_[A-Z0-9_]+)\b`)

// jobEnvRe finds a job's `environment:`, whose secrets are not in the repo's
// secret list.
var jobEnvRe = regexp.MustCompile(`(?m)^\s+environment:`)

// ompProfiles is where omp keeps each profile's logins (a variable for tests).
var ompProfiles = func() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".omp", "profiles")
}

// Migrate moves a MiniAeon or Aeon Next workspace to today's names so `diel
// update` can bring it to the current templates:
//
//   - aeon.toml becomes diel.toml; miniaeon.lock or aeon.lock becomes
//     diel.lock, its file keys renamed and its repo set to aeonfun/diel
//     (MiniAeon: on the stable channel, its commit kept as the merge base);
//   - the old launcher and workflows are removed (the update adds the new
//     ones; running both workflows would run every skill twice), an edited
//     workflow kept as <name>.edited for the update to carry over;
//   - [actions] source_repo moves off the old repo, a MiniAeon [update]
//     channel edge becomes stable, [secrets.pass] MINIAEON_* and AEON_* names
//     become DIEL_*, and an Aeon Next instance whose logins live under omp's
//     old default profile keeps it;
//   - the instance's own files get the new env, workflow and file names;
//   - memory/update.json (the last update announced, from the old repo) goes.
//
// It lists the repo secrets to set again under their new names (the values
// cannot be read back) and what is left on this machine. In a git checkout
// the result is one commit. dry reports without writing.
func Migrate(ws string, dry bool) (MigrateReport, error) {
	var rep MigrateReport
	root := scaffold.RepoRoot(ws)
	cfgPath := filepath.Join(ws, "diel.toml")
	oldCfgPath := filepath.Join(ws, legacyConfig)
	cfgFrom := cfgPath
	_, oldCfgErr := os.Stat(oldCfgPath)
	if _, err := os.Stat(cfgPath); err != nil {
		if oldCfgErr != nil {
			return rep, err
		}
		cfgFrom = oldCfgPath
	}
	inRepo := inGit(ws)
	seen := map[string]bool{}

	// The lock: the newest one there is.
	lockFrom := LockFile
	if _, err := os.Stat(filepath.Join(ws, LockFile)); err != nil {
		for _, l := range legacyLocks {
			if _, err := os.Stat(filepath.Join(ws, l)); err == nil {
				lockFrom = l
				break
			}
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
	if e, ok := repoEra(lock.Repo); ok {
		seen[e.product] = true
	}
	miniLock := archiveRepo(lock.Repo) || lockFrom == "miniaeon.lock"

	// Secrets the old workflows read, before they go.
	secretSet := map[string]bool{}
	var pinged []string
	usesEnv := false
	readFrom := []string{".github/workflows/diel.yml", ".github/workflows/diel-secrets.yml"}
	for _, e := range legacyEras {
		if !eraNamesHere(ws, e) {
			continue // an Aeon fork's own workflows: not Diel's secrets
		}
		readFrom = append(readFrom, ".github/workflows/"+e.word+".yml", ".github/workflows/"+e.word+"-secrets.yml")
	}
	for _, old := range readFrom {
		raw, err := os.ReadFile(legacyPath(ws, root, old))
		if err != nil {
			continue
		}
		for _, m := range oldSecretRe.FindAllStringSubmatch(string(raw), -1) {
			if _, ok := legacyEnv(m[1]); ok {
				secretSet[m[1]] = true
			}
		}
		for _, e := range legacyEras {
			if regexp.MustCompile(`\b`+e.word+`-ping\b`).Match(raw) && !slices.Contains(pinged, e.word+"-ping") {
				pinged = append(pinged, e.word+"-ping")
			}
		}
		if jobEnvRe.Match(raw) {
			usesEnv = true
		}
	}

	// Where an edited copy of a removed file can be found again.
	kept := func(p string) string {
		if inRepo {
			return "your copy is in git history"
		}
		return "your copy is kept as " + p + backupSuffix
	}
	var removes []string
	// An edited old workflow is kept as <old>.edited (Actions never reads
	// it), keyed by its old name: the first update carries its edits over to
	// the new workflow, merged against the old template it came from.
	keptCopies := map[string][]byte{}
	keepEdited := func(old string, raw []byte) {
		keptCopies[old+editedSuffix] = raw
	}
	for _, old := range sortedKeys(legacyRenames) {
		if strings.HasSuffix(old, ".lock") || !eraPathHere(ws, old) {
			continue
		}
		p := legacyPath(ws, root, old)
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		e, _ := pathEra(old)
		seen[e.product] = true
		removes = append(removes, old)
		line := "removed " + old + " (the update adds " + legacyRenames[old] + ")"
		// A workflow is kept when edited, or when there is no lock to tell.
		// The lock hashes the template as shipped, but init fills the managed
		// regions (the engine pin): a workflow that is this build's template
		// outside them has nothing to carry over.
		h := lockHash(lock, ws, root, old)
		wf := strings.HasPrefix(old, ".github/")
		same := wf && sameAsTemplate(ws, root, legacyRenames[old], raw)
		edited := h != "" && merge3.Hash(raw) != h && !same
		if wf && !same && (edited || h == "") {
			keepEdited(old, raw)
			line += "; kept as " + old + editedSuffix + " in case you edited it, for the update to carry any edits over"
		} else if edited {
			line += "; you had edited it, " + kept(old)
		}
		rep.Steps = append(rep.Steps, line)
	}
	// A workflow already renamed by hand but still an old one.
	for _, now := range []string{".github/workflows/diel.yml", ".github/workflows/diel-secrets.yml"} {
		raw, err := os.ReadFile(legacyPath(ws, root, now))
		if err != nil {
			continue
		}
		for _, e := range legacyEras {
			old := strings.Replace(now, "diel", e.word, 1)
			if now == ".github/workflows/diel.yml" && !strings.Contains(string(raw), "# "+e.word+":") {
				continue
			}
			if now == ".github/workflows/diel-secrets.yml" && !hasLegacyEnv(e, string(raw)) {
				continue
			}
			seen[e.product] = true
			removes = append(removes, now)
			line := "removed " + now + " (it is the " + e.product + " workflow; the update adds the current one)"
			h := lockHash(lock, ws, root, old)
			if h == "" {
				h = lockHash(lock, ws, root, now)
			}
			if _, done := keptCopies[old+editedSuffix]; !done && (h == "" || merge3.Hash(raw) != h) && !sameAsTemplate(ws, root, now, raw) {
				keepEdited(old, raw)
				line += "; kept as " + old + editedSuffix + " in case you edited it, for the update to carry any edits over"
			}
			rep.Steps = append(rep.Steps, line)
			break
		}
	}
	// The update carries a kept copy over only when it adds the new
	// workflow: one already there (a current workflow from an earlier hand
	// migration) stays as it is, so the edits are the operator's to copy.
	for _, k := range sortedKeys(keptCopies) {
		old := strings.TrimSuffix(k, editedSuffix)
		now := legacyRenames[old]
		if _, err := os.Stat(legacyPath(ws, root, now)); err == nil && !slices.Contains(removes, now) {
			rep.Manual = append(rep.Manual, fmt.Sprintf("%s differs from its template, so it is kept as %s in case you edited it, but a current %s is already there, so `diel update` does not carry any edits over: copy the ones you still want into %s by hand, then delete %s", old, k, now, now, k))
			continue
		}
		rep.Manual = append(rep.Manual, fmt.Sprintf("%s differs from its template, so it is kept as %s in case you edited it, and `diel update` carries any edits over to %s (merged against the %s template it came from; any clash is marked as a conflict; a copy with no edits just goes). Check the new workflow before you push; a kept copy the update could not carry over stays, and says so", old, k, now, productOf(old)))
	}

	// The new lock: renamed keys, and no entry for a removed file, so the
	// update adds the new one instead of merging against the old.
	newLock := Lock{Version: lock.Version, Repo: lock.Repo, BaseRepo: lock.BaseRepo, Channel: lock.Channel, UpdatedAt: lock.UpdatedAt, Files: map[string]string{}}
	removed := map[string]bool{}
	for _, r := range removes {
		for _, k := range []string{r, legacyRenames[r]} {
			removed[k] = true
			removed[lockKey(ws, root, k)] = true
		}
	}
	for p, h := range lock.Files {
		np, _ := renameLockKey(p)
		if removed[p] || removed[np] {
			continue
		}
		newLock.Files[np] = h
	}
	// A MiniAeon commit stays the merge base: it is the version the
	// workspace's files came from, and Diel's history starts afresh, so no
	// Diel release stands for it. It lives only in the old repo, which the
	// first update reads it from. Aeon Next's repo became aeonfun/diel, so
	// its versions are found there.
	if archiveRepo(newLock.Repo) && newLock.Version != "" && newLock.BaseRepo == "" {
		newLock.BaseRepo = newLock.Repo
	}
	if LegacyRepo(newLock.Repo) || newLock.Repo == "" {
		newLock.Repo = DefaultRepo
	}
	if (newLock.Channel == "edge" && miniLock) || newLock.Channel == "" {
		newLock.Channel = "stable"
	}
	lockChanged := lockFrom != LockFile || !haveLock || newLock.Repo != lock.Repo || newLock.BaseRepo != lock.BaseRepo || newLock.Channel != lock.Channel || len(newLock.Files) != len(lock.Files)
	if !lockChanged {
		for p := range lock.Files {
			if _, ok := newLock.Files[p]; !ok {
				lockChanged = true
			}
		}
	}
	var oldLocks []string
	for _, l := range legacyLocks {
		if _, err := os.Stat(filepath.Join(ws, l)); err == nil {
			oldLocks = append(oldLocks, l)
			if e, ok := pathEra(l); ok {
				seen[e.product] = true
			}
		}
	}
	if lockChanged {
		if lockFrom != LockFile {
			rep.Steps = append(rep.Steps, lockFrom+" -> "+LockFile+" (repo "+newLock.Repo+", channel "+newLock.Channel+")")
		} else {
			rep.Steps = append(rep.Steps, LockFile+": repo "+newLock.Repo+", channel "+newLock.Channel)
		}
		if newLock.BaseRepo != "" && newLock.BaseRepo != lock.BaseRepo {
			rep.Steps = append(rep.Steps, fmt.Sprintf("diel.lock keeps MiniAeon %s as the merge base: the first update reads its files from %s (it needs read access there), so built-in files you edited merge instead of all conflicting", Display(newLock.Version), newLock.BaseRepo))
		}
	}
	for _, l := range oldLocks {
		if l != lockFrom {
			rep.Steps = append(rep.Steps, "removed "+l+" ("+lockFrom+" is the newer lock)")
		}
	}
	var lockRaw []byte
	if lockChanged {
		b, err := json.MarshalIndent(newLock, "", "  ")
		if err != nil {
			return rep, err
		}
		lockRaw = append(b, '\n')
	}

	// diel.toml, built in full and checked before anything is written.
	rawCfg, err := os.ReadFile(cfgFrom)
	if err != nil {
		return rep, err
	}
	cfgName := filepath.Base(cfgFrom)
	cfg, err := config.ParseBytes(rawCfg, ws)
	if err != nil {
		return rep, fmt.Errorf("%s: %w", cfgName, err)
	}
	if cfgFrom != cfgPath {
		rep.Steps = append(rep.Steps, legacyConfig+" -> diel.toml")
	} else if oldCfgErr == nil {
		line := "removed " + legacyConfig + " (diel.toml is the config now)"
		if !inRepo {
			line += "; your copy is kept as " + legacyConfig + backupSuffix
		}
		rep.Steps = append(rep.Steps, line)
	}
	newCfg, renamedKeys, clashes := renameLegacyKeys(string(rawCfg))
	if len(renamedKeys) > 0 {
		rep.Steps = append(rep.Steps, "diel.toml: "+strings.Join(renamedKeys, ", ")+" renamed to DIEL_*")
		for _, k := range renamedKeys {
			e, _ := legacyEnv(k)
			seen[e.product] = true
		}
	}
	for _, c := range clashes {
		rep.Manual = append(rep.Manual, fmt.Sprintf("diel.toml %s has both %s and %s: %s was left as is and %s is the one used; delete the %s line", c[0], c[1], dielEnv(c[1]), c[1], dielEnv(c[1]), c[1]))
	}
	if out, n := renameLegacyComments(newCfg); n > 0 {
		newCfg = out
		rep.Steps = append(rep.Steps, fmt.Sprintf("diel.toml: %d comment line(s) moved to today's names (MINIAEON_* and AEON_* -> DIEL_*, `miniaeon ...` and `aeon ...` commands -> `diel ...`)", n))
	}
	sourceEra, sourceMoves := repoEra(cfg.Actions.SourceRepo)
	if sourceMoves {
		seen[sourceEra.product] = true
	}
	ref := ""
	if !version.Dev() {
		// A release binary or a launcher build of a release tag.
		ref = version.Tag()
	}
	if sourceMoves {
		line := fmt.Sprintf("diel.toml: [actions] source_repo %s -> %s", cfg.Actions.SourceRepo, DefaultRepo)
		if ref != "" {
			line += ", source_ref " + ref
		}
		rep.Steps = append(rep.Steps, line)
		newCfg = setup.ActionsSourceText(newCfg, DefaultRepo, ref)
	}
	channelMoves := cfg.Update.Channel == "edge" && (archiveRepo(lock.Repo) || (sourceMoves && sourceEra.archive))
	if channelMoves {
		rep.Steps = append(rep.Steps, `diel.toml: [update] channel "edge" -> "stable" (Diel has releases; set it back to "edge" to follow every commit)`)
		newCfg = setup.UpdateChannelText(newCfg, "stable")
	}
	// omp keeps logins per profile, and Aeon Next's default profile was
	// "aeon" (Diel's is "diel"): pinned, so the logins stay in use.
	if !tomlHasKey(newCfg, "[omp]", "profile") && cfgFrom != cfgPath {
		if dir := ompProfiles(); dir != "" && isDir(filepath.Join(dir, "aeon")) && !isDir(filepath.Join(dir, "diel")) {
			newCfg = setTOMLKey(newCfg, "[omp]", "profile", `"aeon"`)
			rep.Steps = append(rep.Steps, `diel.toml: [omp] profile = "aeon" (Aeon Next's default, where this machine's logins live; Diel's default is "diel")`)
			rep.Manual = append(rep.Manual, `[omp] profile is now set to "aeon", the old default, because your logins live under that profile. To use the default "diel", delete the line and run `+"`diel auth login`"+` again`)
		}
	}
	if _, err := config.ParseBytes([]byte(newCfg), ws); err != nil {
		return rep, fmt.Errorf("diel.toml would not load after the migration, so nothing was changed: %w", err)
	}
	for _, e := range legacyEras {
		if cfg.OMP.Profile == e.word {
			rep.Manual = append(rep.Manual, fmt.Sprintf(`[omp] profile is still %q: kept, because your logins live under that profile. To use the default "diel", set it and run `+"`diel auth login`"+` again`, e.word))
		}
	}
	// A current workflow that stays gets the new engine pin.
	var pinned []byte
	if sourceMoves && !slices.Contains(removes, ".github/workflows/diel.yml") {
		if raw, err := os.ReadFile(scaffold.WorkflowPath(ws)); err == nil {
			next, changed, err := scaffold.SyncPin(raw, setup.EnginePin(DefaultRepo, ref))
			if err != nil {
				return rep, fmt.Errorf(".github/workflows/diel.yml: %w", err)
			}
			if changed {
				pinned = next
				rep.Steps = append(rep.Steps, ".github/workflows/diel.yml: engine pin "+setup.EnginePin(DefaultRepo, ref))
			}
		}
	}

	notice := filepath.Join(ws, filepath.FromSlash(NoticeFile))
	dropNotice := false
	if raw, err := os.ReadFile(notice); err == nil && haveLock && (LegacyRepo(lock.Repo) || lockFrom != LockFile) && len(raw) > 0 {
		dropNotice = true
		rep.Steps = append(rep.Steps, "removed "+NoticeFile+" (the last update announced was from the old repo)")
	}

	// The secrets really set on the repo, when gh can list them: the old
	// workflow names every secret it could read, most of them never set. The
	// list holds repo and org secrets only: when the workflow's jobs use an
	// environment, a name not on it may be an environment secret, so the
	// names stay, unchecked.
	if repo := gitpub.OriginRepo(ws); repo != "" && strings.Contains(gitpub.OriginURL(ws), "github.com") {
		if have, err := repoSecrets(repo); err != nil {
			rep.SecretsNote = err.Error()
		} else {
			rep.SecretsRepo = repo
			rep.SecretsEnv = usesEnv
			for n := range secretSet {
				if !have[n] && !usesEnv {
					delete(secretSet, n)
				}
			}
			for n := range have {
				if _, ok := legacyEnv(n); ok {
					secretSet[n] = true
				}
			}
		}
	}
	for _, s := range sortedKeys(secretSet) {
		rep.Secrets = append(rep.Secrets, s+" -> "+dielEnv(s))
	}
	miniSource := secretSet["MINIAEON_SOURCE_TOKEN"] || slices.Contains(renamedKeys, "MINIAEON_SOURCE_TOKEN") || (sourceMoves && sourceEra.archive) || newLock.BaseRepo != ""
	switch {
	case miniSource:
		rep.Manual = append(rep.Manual, "DIEL_SOURCE_TOKEN, if you keep one, must now read "+DefaultRepo+" (a fine-grained token with Contents: Read on it), and the first update also reads "+lockBaseRepo(newLock)+" for the old templates: a MiniAeon source token scoped to the old repo only will not do. Put such a token in pass, point [secrets.pass] DIEL_SOURCE_TOKEN in diel.toml at it, and set the repo secret with `diel secrets push DIEL_SOURCE_TOKEN`")
	case secretSet["AEON_SOURCE_TOKEN"] || slices.Contains(renamedKeys, "AEON_SOURCE_TOKEN") || sourceMoves:
		rep.Manual = append(rep.Manual, "DIEL_SOURCE_TOKEN must read "+DefaultRepo+", which is aeonfun/aeon-next renamed: a token that read aeonfun/aeon-next still reads it. Set it under the new name with `diel secrets push DIEL_SOURCE_TOKEN`")
	}
	if len(pinged) > 0 {
		rep.Manual = append(rep.Manual, "the workflow's repository_dispatch type is now diel-ping (was "+strings.Join(pinged, ", ")+"): anything outside this repo that pings it (a cron service, another repo's workflow) must send event_type diel-ping, or it stops starting runs")
	}

	// The instance's own files (custom skills, scripts, other workflows)
	// still using old names the engine no longer reads.
	skip := map[string]bool{"diel.toml": true, legacyConfig: true, LockFile: true}
	for _, l := range legacyLocks {
		skip[l] = true
	}
	for p := range lock.Files {
		skip[p] = true
		if np, ok := renameLockKey(p); ok {
			skip[np] = true
		}
	}
	for _, r := range removes {
		skip[r] = true
	}
	refFiles, ignoredRefs, err := instanceRefs(filepath.Clean(ws), filepath.Clean(root), skip)
	if err != nil {
		return rep, err
	}
	if len(ignoredRefs) > 0 {
		left := "left it as is, but it still uses"
		if len(ignoredRefs) > 1 {
			left = "left them as they are, but they still use"
		}
		rep.Manual = append(rep.Manual, "git ignores "+strings.Join(ignoredRefs, ", ")+", so migrate "+left+" old names (MINIAEON_* or AEON_*, miniaeon.yml or aeon.yml, miniaeon-ping or aeon-ping, aeon.toml, .aeon/ or .miniaeon/, `miniaeon` commands): rename them to DIEL_*, diel.yml, diel-ping, diel.toml, .diel/ and `diel` yourself")
	}
	if len(refFiles) > 0 {
		var names []string
		refs := 0
		for _, f := range refFiles {
			names = append(names, f.rel)
			refs += f.refs
		}
		rep.Steps = append(rep.Steps, fmt.Sprintf("renamed %d old name(s) in %d of your own files (MINIAEON_* and AEON_* -> DIEL_*, which is all the engine exports and reads now; miniaeon.yml and aeon.yml -> diel.yml; miniaeon-ping and aeon-ping -> diel-ping; aeon.toml, aeon.lock, .aeon/ and ./aeon -> diel.toml, diel.lock, .diel/ and ./diel; .miniaeon/, ./miniaeon and `miniaeon` commands -> .diel/, ./diel and `diel`): %s", refs, len(refFiles), strings.Join(names, ", ")))
	}
	rep.Manual = append(rep.Manual, machineLeftovers(ws, scheduleOnActions(cfg))...)
	var envOld []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); k != "" {
			if _, ok := legacyEnv(k); ok {
				envOld = append(envOld, k)
			}
		}
	}
	if len(envOld) > 0 {
		sort.Strings(envOld)
		rep.Manual = append(rep.Manual, "your shell still sets "+strings.Join(envOld, ", ")+": the engine reads the DIEL_* names now, rename them where you export them")
	}

	// Every file the migration writes or removes, in order.
	var ops []migrateOp
	for _, r := range removes {
		ops = append(ops, migrateOp{abs: legacyPath(ws, root, r), remove: true})
	}
	for _, k := range sortedKeys(keptCopies) {
		ops = append(ops, migrateOp{abs: legacyPath(ws, root, k), content: keptCopies[k]})
	}
	if lockChanged {
		ops = append(ops, migrateOp{abs: filepath.Join(ws, LockFile), content: lockRaw})
	}
	for _, l := range oldLocks {
		ops = append(ops, migrateOp{abs: filepath.Join(ws, l), remove: true})
	}
	if newCfg != string(rawCfg) || cfgFrom != cfgPath {
		ops = append(ops, migrateOp{abs: cfgPath, content: []byte(newCfg)})
	}
	if oldCfgErr == nil {
		ops = append(ops, migrateOp{abs: oldCfgPath, remove: true})
	}
	if pinned != nil {
		ops = append(ops, migrateOp{abs: scaffold.WorkflowPath(ws), content: pinned})
	}
	if dropNotice {
		ops = append(ops, migrateOp{abs: notice, remove: true})
	}
	for _, f := range refFiles {
		ops = append(ops, migrateOp{abs: f.abs, content: f.content})
	}
	var rels, backups []string
	for i := range ops {
		rel, err := filepath.Rel(ws, ops[i].abs)
		if err != nil {
			return rep, err
		}
		ops[i].rel = filepath.ToSlash(rel)
		rels = append(rels, ops[i].rel)
		if _, err := os.Stat(ops[i].abs); err == nil {
			backups = append(backups, ops[i].rel+backupSuffix)
		}
	}
	if !inRepo && len(backups) > 0 {
		rep.Steps = append(rep.Steps, "not a git checkout, so the old copies are kept: "+strings.Join(backups, ", "))
	}
	// The names found, for the report and the commit. aeon.toml alone was
	// MiniAeon's config too, so it counts only when nothing else says.
	for _, e := range legacyEras {
		if seen[e.product] {
			rep.From = append(rep.From, e.product)
		}
	}
	if len(rep.From) == 0 && cfgFrom != cfgPath {
		rep.From = []string{"Aeon Next"}
	}

	if dry {
		return rep, nil
	}

	// Nothing is touched while one of those files (or one the update then
	// writes) has uncommitted changes: removing or rewriting it would lose them.
	if inRepo {
		check := append([]string{}, rels...)
		check = append(check, LockFile, "diel.toml", legacyConfig)
		check = append(check, legacyLocks...)
		for p := range newLock.Files {
			check = append(check, p)
		}
		dirty, err := statusPaths(ws, check)
		if err != nil {
			return rep, err
		}
		if len(dirty) > 0 {
			return rep, fmt.Errorf("commit or stash these first, migrate removes or rewrites them (or the update after it does), and nothing was changed: %s", strings.Join(dirty, ", "))
		}
	} else {
		for _, b := range backups {
			if _, err := os.Stat(filepath.Join(ws, filepath.FromSlash(b))); err == nil {
				return rep, fmt.Errorf("%s is already there (from an earlier migrate?): move it away first, nothing was changed", b)
			}
		}
	}

	// Writes. Any failure puts back what was already done.
	type saved struct {
		abs  string
		data []byte
		mode fs.FileMode
	}
	var undoList []saved
	var made []string
	undo := func() {
		for i := len(undoList) - 1; i >= 0; i-- {
			s := undoList[i]
			if s.data == nil {
				_ = os.Remove(s.abs)
				continue
			}
			_ = os.MkdirAll(filepath.Dir(s.abs), 0o755)
			_ = ledger.WriteFileAtomic(s.abs, s.data, s.mode)
		}
		for _, b := range made {
			_ = os.Remove(b)
		}
	}
	fail := func(err error) (MigrateReport, error) {
		undo()
		rep.Changed = nil
		return rep, fmt.Errorf("%w (migrate put back every file it had changed)", err)
	}
	for _, o := range ops {
		var s saved
		s.abs = o.abs
		if st, err := os.Stat(o.abs); err == nil {
			b, err := os.ReadFile(o.abs)
			if err != nil {
				return fail(err)
			}
			s.data, s.mode = b, st.Mode().Perm()
			if !inRepo {
				if err := ledger.WriteFileAtomic(o.abs+backupSuffix, b, s.mode); err != nil {
					return fail(err)
				}
				made = append(made, o.abs+backupSuffix)
			}
		}
		undoList = append(undoList, s)
		if o.remove {
			if err := os.Remove(o.abs); err != nil && !os.IsNotExist(err) {
				return fail(err)
			}
		} else {
			mode := s.mode
			if mode == 0 {
				mode = 0o644
			}
			if err := ledger.WriteFileAtomic(o.abs, o.content, mode); err != nil {
				return fail(err)
			}
		}
		rep.Changed = append(rep.Changed, o.rel)
	}
	if _, err := config.Load(cfgPath); err != nil {
		return fail(fmt.Errorf("diel.toml does not load after the migration: %w", err))
	}
	if len(rep.Changed) > 0 && inRepo {
		ok, err := commitPaths(ws, rep.Changed, migrateCommit(rep.From))
		if err != nil {
			changed := rep.Changed
			out, _ := fail(err)
			if _, specs, rerr := rootRelative(ws, changed); rerr == nil {
				_, _ = git(root, append([]string{"reset", "-q", "--"}, specs...)...)
			}
			return out, fmt.Errorf("commit: %w (migrate put back every file it had changed)", err)
		}
		rep.Committed = ok
	}
	return rep, nil
}

// migrateCommit is the message of migrate's commit.
func migrateCommit(from []string) string {
	if len(from) == 0 {
		return "diel: migrate to the Diel names"
	}
	return "diel: migrate from " + strings.Join(from, " and ")
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// tomlHasKey reports whether TOML text sets key in table (a "[name]" header).
func tomlHasKey(text, table, key string) bool {
	cur := ""
	for _, ln := range strings.Split(text, "\n") {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "[") {
			if i := strings.Index(t, "]"); i > 0 {
				cur = strings.TrimSpace(t[:i+1])
			}
			continue
		}
		if k, _, ok := strings.Cut(t, "="); ok && cur == table && strings.TrimSpace(k) == key {
			return true
		}
	}
	return false
}

// setTOMLKey adds key = value under table in TOML text (the table appended
// when missing). The key must not be set there yet.
func setTOMLKey(text, table, key, value string) string {
	lines := strings.Split(text, "\n")
	for i, ln := range lines {
		if strings.TrimSpace(ln) == table {
			out := append(append(append([]string{}, lines[:i+1]...), key+" = "+value), lines[i+1:]...)
			return strings.Join(out, "\n")
		}
	}
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return text + "\n" + table + "\n" + key + " = " + value + "\n"
}

// backupSuffix names the copy migrate keeps of a file it removes or rewrites
// outside git; oldBackupSuffix is the one earlier migrates kept.
const (
	backupSuffix    = ".migrate.bak"
	oldBackupSuffix = ".miniaeon.bak"
)

// migrateOp is one file migrate writes (content) or removes.
type migrateOp struct {
	abs, rel string
	content  []byte
	remove   bool
}

// renameLegacyKeys renames MINIAEON_* and AEON_* keys to DIEL_* in diel.toml
// text. A key whose DIEL_ name is already in the same table is left alone and
// returned in clashes as {table, key}: renaming it would make a duplicate key.
func renameLegacyKeys(text string) (out string, renamed []string, clashes [][2]string) {
	lines := strings.Split(text, "\n")
	table := func(t string) (string, bool) {
		if strings.HasPrefix(t, "[") {
			if i := strings.Index(t, "]"); i > 0 {
				return strings.TrimSpace(t[:i+1]), true
			}
		}
		return "", false
	}
	keys := map[string]bool{}
	cur := ""
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if h, ok := table(t); ok {
			cur = h
			continue
		}
		if k, _, ok := strings.Cut(t, "="); ok && !strings.HasPrefix(t, "#") {
			keys[cur+"\x00"+strings.TrimSpace(k)] = true
		}
	}
	cur = ""
	for i, ln := range lines {
		t := strings.TrimSpace(ln)
		if h, ok := table(t); ok {
			cur = h
			continue
		}
		k, _, ok := strings.Cut(t, "=")
		if !ok || strings.HasPrefix(t, "#") {
			continue
		}
		key := strings.TrimSpace(k)
		e, ok := legacyEnv(key)
		if !ok {
			continue
		}
		if keys[cur+"\x00"+dielEnv(key)] {
			clashes = append(clashes, [2]string{cur, key})
			continue
		}
		lines[i] = strings.Replace(ln, e.env, "DIEL_", 1)
		renamed = append(renamed, key)
	}
	return strings.Join(lines, "\n"), renamed, clashes
}

// machineLeftovers lists MiniAeon and Aeon Next state on this machine,
// outside the repo. actionsOnly (the schedule runs on Actions) leaves out the
// old daemon settings, which only a machine running the schedule ever had.
func machineLeftovers(ws string, actionsOnly bool) []string {
	var out []string
	for _, e := range legacyEras {
		for _, d := range []string{"." + e.word, "." + e.word + "-src"} {
			if isDir(filepath.Join(ws, d)) {
				out = append(out, fmt.Sprintf("%s/ is %s's local state and is not used any more: delete it (Diel keeps its own in .diel/, and the new .gitignore no longer ignores %s/)", d, e.product, d))
			}
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return out
	}
	for _, e := range legacyEras {
		oldEnv := filepath.Join(home, "Library", "Application Support", e.word)
		if _, err := os.Stat(oldEnv); err == nil && !actionsOnly {
			out = append(out, fmt.Sprintf("%q holds the old daemon settings of %s (daemon.env): copy what you still need to %q", oldEnv, e.product, filepath.Join(home, "Library", "Application Support", "diel")))
		}
	}
	// The old LaunchAgents: MiniAeon's, and Aeon Next's per-workspace ones
	// and the one fixed label from before its v0.2.3. Each still runs the old
	// launcher, so it is listed when it ticks this workspace.
	abs, _ := filepath.Abs(ws)
	var agents []string
	for _, g := range []string{"fun.aeon.miniaeon.*.plist", "fun.aeon.aeon.*.plist", "fun.aeon.aeon.plist"} {
		m, _ := filepath.Glob(filepath.Join(home, "Library", "LaunchAgents", g))
		agents = append(agents, m...)
	}
	sort.Strings(agents)
	for _, a := range agents {
		if b, err := os.ReadFile(a); err != nil || abs == "" || !strings.Contains(string(b), abs) {
			continue
		}
		out = append(out, fmt.Sprintf("the old scheduler is still installed: launchctl bootout gui/%d %q && rm %q (then `diel daemon install` if this machine runs the schedule)", os.Getuid(), a, a))
	}
	return out
}

// PrintMigrate writes a migrate report for the operator.
func PrintMigrate(w io.Writer, rep MigrateReport, dry bool) {
	if len(rep.Steps) == 0 && len(rep.Secrets) == 0 && len(rep.Manual) == 0 {
		fmt.Fprintln(w, "nothing to migrate: this workspace has no MiniAeon or Aeon Next names left")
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
		fmt.Fprintln(w, "  committed: "+migrateCommit(rep.From))
	}
	switch {
	case len(rep.Secrets) > 0 && rep.SecretsEnv:
		fmt.Fprintf(w, "repo secrets to set again under their new names: those set on %s, plus every name the old workflow reads, because its jobs use an environment and environment secrets were not checked (only repo and org secrets were; Settings > Environments shows them). Set again only those you had set; `diel secrets push --from pass` does it from pass:\n", rep.SecretsRepo)
	case len(rep.Secrets) > 0 && rep.SecretsRepo != "":
		fmt.Fprintf(w, "repo secrets set on %s to set again under their new names (GitHub cannot read the old values back; `diel secrets push --from pass` does it from pass):\n", rep.SecretsRepo)
	case len(rep.Secrets) > 0:
		why := "this checkout's origin is not on GitHub"
		if rep.SecretsNote != "" {
			why = "the repo's secrets could not be listed: " + rep.SecretsNote
		}
		fmt.Fprintf(w, "repo secrets the old workflow reads (%s, so set again under the new name only those you had set; `gh secret list` shows them, and `diel secrets push --from pass` sets them from pass):\n", why)
	case rep.SecretsRepo != "":
		fmt.Fprintf(w, "no MINIAEON_* or AEON_* secrets are set on %s: none to set again\n", rep.SecretsRepo)
	}
	for _, s := range rep.Secrets {
		fmt.Fprintln(w, "  - "+s)
	}
	for _, m := range rep.Manual {
		fmt.Fprintln(w, "  to do: "+m)
	}
	if !dry {
		fmt.Fprintln(w, "next: `diel update --here` (or `diel update --to <version> --here`) brings the launcher, workflows, .gitignore and skills to the current templates; then `diel secrets workflow`, `diel doctor`, and push")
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

// lockBaseRepo is the repo the first update reads the old templates from.
func lockBaseRepo(l Lock) string {
	if l.BaseRepo != "" {
		return l.BaseRepo
	}
	return "aeonfun/miniaeon"
}

// quotedLegacyName is a bare old name in quotes in a comment, such as the
// Langfuse project "miniaeon": the name of something outside the engine,
// which the rename did not change.
var quotedLegacyName = regexp.MustCompile(`(?i)"(?:mini)?aeon"|'(?:mini)?aeon'`)

// anBefore is "an" in front of a renamed name: "an aeon" or "an AEON_X"
// now reads "a diel", "a DIEL_X".
var anBefore = regexp.MustCompile(`\b([Aa])n (DIEL_|diel\b|Diel\b)`)

// renameLegacyComments gives diel.toml's whole-line comments today's names
// (the secret names, the miniaeon and aeon commands, the product names), and counts the lines it
// changed. A quoted bare name keeps its spelling. Settings are never touched
// here: a comment cannot change what diel.toml means.
func renameLegacyComments(text string) (string, int) {
	lines := strings.Split(text, "\n")
	n := 0
	for i, ln := range lines {
		if !strings.HasPrefix(strings.TrimSpace(ln), "#") {
			continue
		}
		keep := quotedLegacyName.FindAllStringIndex(ln, -1)
		var b strings.Builder
		at := 0
		for _, k := range keep {
			b.WriteString(renameLegacyText(ln[at:k[0]]))
			b.WriteString(ln[k[0]:k[1]])
			at = k[1]
		}
		b.WriteString(renameLegacyText(ln[at:]))
		if r := b.String(); r != ln {
			lines[i] = anBefore.ReplaceAllString(r, "${1} $2")
			n++
		}
	}
	return strings.Join(lines, "\n"), n
}

// scheduleOnActions reports whether Actions runs the workspace's schedule,
// set or by default (the workflow present and origin on GitHub; an old
// workspace's workflow is still miniaeon.yml or aeon.yml, so that counts too).
func scheduleOnActions(cfg *config.File) bool {
	if o := cfg.Scheduler.Owner; o != "" {
		return o == "actions"
	}
	if owner, _ := due.Owner(cfg); owner == "actions" {
		return true
	}
	root := scaffold.RepoRoot(cfg.WorkspaceDir)
	found := false
	for _, e := range legacyEras {
		if _, err := os.Stat(filepath.Join(root, ".github", "workflows", e.word+".yml")); err == nil {
			found = true
		}
	}
	if !found {
		return false
	}
	github, _ := gitpub.GitHubRemoteKnown(gitpub.OriginURL(cfg.WorkspaceDir))
	return github
}
