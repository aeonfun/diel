package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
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

// MiniDiel is what Diel was called before it moved to aeonfun/diel.
// Its workspaces carry the old names: a miniaeon launcher and lock, workflows
// named miniaeon*.yml with "# miniaeon:" markers, and an engine pin and lock
// pointing at the old repo, which is now an archive. `diel update` followed
// that archive (and offered its old release as an update), so it refuses
// until `diel update migrate` moves the names over.

// legacyRepos are the engine repos of MiniDiel-era workspaces.
var legacyRepos = map[string]bool{"aeonfun/miniaeon": true, "aeonfun/aeon-next-archive": true}

// LegacyRepo reports whether repo is the old MiniDiel engine repo.
func LegacyRepo(repo string) bool { return legacyRepos[strings.ToLower(strings.TrimSpace(repo))] }

// legacyRenames maps MiniDiel-era workspace paths to today's.
var legacyRenames = map[string]string{
	"miniaeon":                               "diel",
	"miniaeon.lock":                          LockFile,
	".github/workflows/miniaeon.yml":         ".github/workflows/diel.yml",
	".github/workflows/miniaeon-secrets.yml": ".github/workflows/diel-secrets.yml",
}

// Legacy lists what marks ws as a MiniDiel-era workspace still to migrate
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
		out = append(out, ".github/workflows/diel.yml has # miniaeon: markers")
	}
	return out
}

// LegacyAdvice is the refusal for a MiniDiel-era workspace.
func LegacyAdvice(found []string) string {
	return "this workspace is still set up for MiniDiel (" + strings.Join(found, "; ") + "), whose engine repo is now an archive: run `diel update migrate` first, then `diel update` (see docs/updating.md)"
}

// legacyPath is a workspace path on disk; the workflows live at the repo root.
func legacyPath(ws, root, p string) string {
	if strings.HasPrefix(p, ".github/") {
		return filepath.Join(root, filepath.FromSlash(p))
	}
	return filepath.Join(ws, filepath.FromSlash(p))
}

// MigrateReport is what `diel update migrate` did, or would do.
type MigrateReport struct {
	Changed []string // workspace paths written or removed
	Steps   []string // what was done, one line each
	Secrets []string // "MINIAEON_X -> DIEL_X" repo secrets to set again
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

var oldSecretRe = regexp.MustCompile(`secrets\.(MINIAEON_[A-Z0-9_]+)\b`)

// jobEnvRe finds a job's `environment:`, whose secrets are not in the repo's
// secret list.
var jobEnvRe = regexp.MustCompile(`(?m)^\s+environment:`)

// Migrate moves a MiniDiel-era workspace to today's names so `diel update`
// can bring it to the current templates:
//
//   - miniaeon.lock becomes diel.lock, its file keys renamed and its repo set
//     to aeonfun/diel on the stable channel;
//   - the old launcher and the miniaeon*.yml workflows are removed (the update
//     adds the new ones; running both workflows would run every skill twice);
//   - [actions] source_repo moves off the archive, [update] channel edge
//     becomes stable, and [secrets.pass] MINIAEON_* names become DIEL_*;
//   - memory/update.json (the last update announced, from the old repo) goes.
//
// It lists the repo secrets to set again under their new names (the values
// cannot be read back) and what is left on this machine. In a git checkout
// the result is one commit. dry reports without writing.
func Migrate(ws string, dry bool) (MigrateReport, error) {
	var rep MigrateReport
	root := scaffold.RepoRoot(ws)
	cfgPath := filepath.Join(ws, "diel.toml")
	if _, err := os.Stat(cfgPath); err != nil {
		return rep, err
	}
	inRepo := inGit(ws)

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
	pinged, usesEnv := false, false
	for _, old := range []string{".github/workflows/miniaeon.yml", ".github/workflows/miniaeon-secrets.yml", ".github/workflows/diel.yml", ".github/workflows/diel-secrets.yml"} {
		raw, err := os.ReadFile(legacyPath(ws, root, old))
		if err != nil {
			continue
		}
		for _, m := range oldSecretRe.FindAllStringSubmatch(string(raw), -1) {
			secretSet[m[1]] = true
		}
		if strings.Contains(string(raw), "miniaeon-ping") {
			pinged = true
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
	// An edited MiniDiel workflow is kept as <old>.edited (Actions never
	// reads it), keyed by its old name: the first update carries its edits
	// over to the new workflow, merged against the MiniDiel template.
	keptCopies := map[string][]byte{}
	keepEdited := func(old string, raw []byte) {
		keptCopies[old+editedSuffix] = raw
	}
	for _, old := range sortedKeys(legacyRenames) {
		if old == "miniaeon.lock" {
			continue
		}
		p := legacyPath(ws, root, old)
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		removes = append(removes, old)
		line := "removed " + old + " (the update adds " + legacyRenames[old] + ")"
		// A workflow is kept when edited, or when there is no lock to tell.
		edited := lock.Files[old] != "" && merge3.Hash(raw) != lock.Files[old]
		if strings.HasPrefix(old, ".github/") && (edited || lock.Files[old] == "") {
			keepEdited(old, raw)
			line += "; kept as " + old + editedSuffix + " for the update to carry your edits over"
		} else if edited {
			line += "; you had edited it, " + kept(old)
		}
		rep.Steps = append(rep.Steps, line)
	}
	// A workflow already renamed by hand but still the MiniDiel one.
	for _, hand := range []struct{ now, old string }{
		{".github/workflows/diel.yml", ".github/workflows/miniaeon.yml"},
		{".github/workflows/diel-secrets.yml", ".github/workflows/miniaeon-secrets.yml"},
	} {
		raw, err := os.ReadFile(legacyPath(ws, root, hand.now))
		if err != nil {
			continue
		}
		if hand.now == ".github/workflows/diel.yml" && !strings.Contains(string(raw), "# miniaeon:") {
			continue
		}
		if hand.now == ".github/workflows/diel-secrets.yml" && !strings.Contains(string(raw), "MINIAEON_") {
			continue
		}
		removes = append(removes, hand.now)
		line := "removed " + hand.now + " (it is the MiniDiel workflow; the update adds the current one)"
		h := lock.Files[hand.old]
		if h == "" {
			h = lock.Files[hand.now]
		}
		if _, done := keptCopies[hand.old+editedSuffix]; !done && (h == "" || merge3.Hash(raw) != h) {
			keepEdited(hand.old, raw)
			line += "; kept as " + hand.old + editedSuffix + " for the update to carry your edits over"
		}
		rep.Steps = append(rep.Steps, line)
	}
	// The update carries a kept copy over only when it adds the new
	// workflow: one already there (a current workflow from an earlier hand
	// migration) stays as it is, so the edits are the operator's to copy.
	for _, k := range sortedKeys(keptCopies) {
		old := strings.TrimSuffix(k, editedSuffix)
		now := legacyRenames[old]
		if _, err := os.Stat(legacyPath(ws, root, now)); err == nil && !slices.Contains(removes, now) {
			rep.Manual = append(rep.Manual, fmt.Sprintf("you had edited %s: it is kept as %s, but a current %s is already there, so `diel update` does not carry those edits over: copy the ones you still want into %s by hand, then delete %s", old, k, now, now, k))
			continue
		}
		rep.Manual = append(rep.Manual, fmt.Sprintf("you had edited %s: it is kept as %s, and `diel update` carries those edits over to %s (merged against the MiniDiel template it came from; any clash is marked as a conflict). Check the new workflow before you push; a kept copy the update could not carry over stays, and says so", old, k, now))
	}

	// The new lock: renamed keys, and no entry for a removed file, so the
	// update adds the new one instead of merging against the old.
	newLock := Lock{Version: lock.Version, Repo: lock.Repo, BaseRepo: lock.BaseRepo, Channel: lock.Channel, UpdatedAt: lock.UpdatedAt, Files: map[string]string{}}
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
	// The MiniDiel commit stays the merge base: it is the version the
	// workspace's files came from, and Diel's history starts afresh,
	// so no Diel release stands for it. It lives only in the old repo,
	// which the first update reads it from.
	if LegacyRepo(newLock.Repo) && newLock.Version != "" && newLock.BaseRepo == "" {
		newLock.BaseRepo = newLock.Repo
	}
	if LegacyRepo(newLock.Repo) || newLock.Repo == "" {
		newLock.Repo = DefaultRepo
	}
	if newLock.Channel == "edge" || newLock.Channel == "" {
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
	if lockChanged {
		if lockFrom != LockFile {
			rep.Steps = append(rep.Steps, "miniaeon.lock -> diel.lock (repo "+newLock.Repo+", channel "+newLock.Channel+")")
		} else {
			rep.Steps = append(rep.Steps, "diel.lock: repo "+newLock.Repo+", channel "+newLock.Channel)
		}
		if newLock.BaseRepo != "" && newLock.BaseRepo != lock.BaseRepo {
			rep.Steps = append(rep.Steps, fmt.Sprintf("diel.lock keeps MiniDiel %s as the merge base: the first update reads its files from %s (it needs read access there), so built-in files you edited merge instead of all conflicting", Display(newLock.Version), newLock.BaseRepo))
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
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		return rep, err
	}
	cfg, err := config.ParseBytes(rawCfg, ws)
	if err != nil {
		return rep, fmt.Errorf("diel.toml: %w", err)
	}
	newCfg, renamedKeys, clashes := renameLegacyKeys(string(rawCfg))
	if len(renamedKeys) > 0 {
		rep.Steps = append(rep.Steps, "diel.toml: "+strings.Join(renamedKeys, ", ")+" renamed to DIEL_*")
	}
	for _, c := range clashes {
		rep.Manual = append(rep.Manual, fmt.Sprintf("diel.toml %s has both %s and DIEL_%s: %s was left as is and DIEL_%s is the one used; delete the %s line", c[0], c[1], strings.TrimPrefix(c[1], "MINIAEON_"), c[1], strings.TrimPrefix(c[1], "MINIAEON_"), c[1]))
	}
	if out, n := renameLegacyComments(newCfg); n > 0 {
		newCfg = out
		rep.Steps = append(rep.Steps, fmt.Sprintf("diel.toml: %d comment line(s) moved to today's names (MINIAEON_* -> DIEL_*, `miniaeon ...` commands -> `diel ...`)", n))
	}
	sourceMoves := LegacyRepo(cfg.Actions.SourceRepo)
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
	channelMoves := cfg.Update.Channel == "edge" && (LegacyRepo(lock.Repo) || sourceMoves)
	if channelMoves {
		rep.Steps = append(rep.Steps, `diel.toml: [update] channel "edge" -> "stable" (Diel has releases; set it back to "edge" to follow every commit)`)
		newCfg = setup.UpdateChannelText(newCfg, "stable")
	}
	if _, err := config.ParseBytes([]byte(newCfg), ws); err != nil {
		return rep, fmt.Errorf("diel.toml would not load after the migration, so nothing was changed: %w", err)
	}
	if cfg.OMP.Profile == "miniaeon" {
		rep.Manual = append(rep.Manual, `[omp] profile is still "miniaeon": kept, because your logins live under that profile. To use the default "diel", set it and run `+"`diel auth login`"+` again`)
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
				if strings.HasPrefix(n, "MINIAEON_") {
					secretSet[n] = true
				}
			}
		}
	}
	for _, s := range sortedKeys(secretSet) {
		rep.Secrets = append(rep.Secrets, s+" -> DIEL_"+strings.TrimPrefix(s, "MINIAEON_"))
	}
	if secretSet["MINIAEON_SOURCE_TOKEN"] || slices.Contains(renamedKeys, "MINIAEON_SOURCE_TOKEN") || sourceMoves {
		rep.Manual = append(rep.Manual, "DIEL_SOURCE_TOKEN must now read "+DefaultRepo+" (private for now; a fine-grained token with Contents: Read on it), and the first update also reads "+lockBaseRepo(newLock)+" for the old templates: a MiniDiel source token scoped to the old repo only will not do. Put such a token in pass, point [secrets.pass] DIEL_SOURCE_TOKEN in diel.toml at it, and set the repo secret with `diel secrets push DIEL_SOURCE_TOKEN`")
	}
	if pinged {
		rep.Manual = append(rep.Manual, "the workflow's repository_dispatch type is now diel-ping (was miniaeon-ping): anything outside this repo that pings it (a cron service, another repo's workflow) must send event_type diel-ping, or it stops starting runs")
	}

	// The instance's own files (custom skills, scripts, other workflows)
	// still using MiniDiel names the engine no longer reads.
	skip := map[string]bool{"diel.toml": true, LockFile: true, "miniaeon.lock": true}
	for p := range lock.Files {
		skip[p] = true
		if np, ok := legacyRenames[p]; ok {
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
		rep.Manual = append(rep.Manual, "git ignores "+strings.Join(ignoredRefs, ", ")+", so migrate "+left+" MiniDiel names (MINIAEON_*, miniaeon.yml or miniaeon-ping): rename them to DIEL_*, diel.yml and diel-ping yourself")
	}
	if len(refFiles) > 0 {
		var names []string
		refs := 0
		for _, f := range refFiles {
			names = append(names, f.rel)
			refs += f.refs
		}
		rep.Steps = append(rep.Steps, fmt.Sprintf("renamed %d MiniDiel reference(s) in %d of your own files (MINIAEON_* -> DIEL_*, which is all the engine exports and reads now; miniaeon.yml -> diel.yml; miniaeon-ping -> diel-ping): %s", refs, len(refFiles), strings.Join(names, ", ")))
	}
	rep.Manual = append(rep.Manual, machineLeftovers(ws, scheduleOnActions(cfg))...)
	var envOld []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "MINIAEON_") {
			envOld = append(envOld, k)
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
		if lockFrom != LockFile {
			ops = append(ops, migrateOp{abs: filepath.Join(ws, lockFrom), remove: true})
		}
	}
	if newCfg != string(rawCfg) {
		ops = append(ops, migrateOp{abs: cfgPath, content: []byte(newCfg)})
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

	if dry {
		return rep, nil
	}

	// Nothing is touched while one of those files (or one the update then
	// writes) has uncommitted changes: removing or rewriting it would lose them.
	if inRepo {
		check := append([]string{}, rels...)
		check = append(check, LockFile, "miniaeon.lock", "diel.toml")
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
		ok, err := commitPaths(ws, rep.Changed, "diel: migrate from MiniDiel")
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

// backupSuffix names the copy migrate keeps of a file it removes or rewrites
// outside git.
const backupSuffix = ".miniaeon.bak"

// migrateOp is one file migrate writes (content) or removes.
type migrateOp struct {
	abs, rel string
	content  []byte
	remove   bool
}

// renameLegacyKeys renames MINIAEON_* keys to DIEL_* in diel.toml text. A key
// whose DIEL_ name is already in the same table is left alone and returned
// in clashes as {table, key}: renaming it would make a duplicate key.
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
		if !strings.HasPrefix(t, "MINIAEON_") || !strings.Contains(t, "=") {
			continue
		}
		key := strings.TrimSpace(t[:strings.Index(t, "=")])
		if keys[cur+"\x00DIEL_"+strings.TrimPrefix(key, "MINIAEON_")] {
			clashes = append(clashes, [2]string{cur, key})
			continue
		}
		lines[i] = strings.Replace(ln, "MINIAEON_", "DIEL_", 1)
		renamed = append(renamed, key)
	}
	return strings.Join(lines, "\n"), renamed, clashes
}

// machineLeftovers lists MiniDiel state on this machine, outside the repo.
// actionsOnly (the schedule runs on Actions) leaves out the old daemon
// settings, which only a machine running the schedule ever had.
func machineLeftovers(ws string, actionsOnly bool) []string {
	var out []string
	for _, d := range []string{".miniaeon", ".miniaeon-src"} {
		if st, err := os.Stat(filepath.Join(ws, d)); err == nil && st.IsDir() {
			out = append(out, fmt.Sprintf("%s/ is MiniDiel's local state and is not used any more: delete it (Diel keeps its own in .diel/)", d))
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return out
	}
	oldEnv := filepath.Join(home, "Library", "Application Support", "miniaeon")
	if _, err := os.Stat(oldEnv); err == nil && !actionsOnly {
		out = append(out, fmt.Sprintf("%q holds the old daemon settings (daemon.env): copy what you still need to %q", oldEnv, filepath.Join(home, "Library", "Application Support", "diel")))
	}
	agents, _ := filepath.Glob(filepath.Join(home, "Library", "LaunchAgents", "fun.diel.miniaeon.*.plist"))
	for _, a := range agents {
		out = append(out, fmt.Sprintf("the old scheduler is still installed: launchctl bootout gui/%d %q && rm %q (then `diel daemon install` if this machine runs the schedule)", os.Getuid(), a, a))
	}
	return out
}

// PrintMigrate writes a migrate report for the operator.
func PrintMigrate(w io.Writer, rep MigrateReport, dry bool) {
	if len(rep.Steps) == 0 && len(rep.Secrets) == 0 && len(rep.Manual) == 0 {
		fmt.Fprintln(w, "nothing to migrate: this workspace has no MiniDiel names left")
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
		fmt.Fprintln(w, "  committed: diel: migrate from MiniDiel")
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
		fmt.Fprintf(w, "no MINIAEON_* secrets are set on %s: none to set again\n", rep.SecretsRepo)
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

// quotedLegacyName is a bare MiniDiel name in quotes in a comment, such as
// the Langfuse project "miniaeon": the name of something outside the engine,
// which the rename did not change.
var quotedLegacyName = regexp.MustCompile(`(?i)"miniaeon"|'miniaeon'`)

// anBefore is "a" in front of a renamed name that now starts with a vowel.
var anBefore = regexp.MustCompile(`\b([Aa]) (DIEL_|diel\b|Aeon\b)`)

// renameLegacyComments gives diel.toml's whole-line comments today's names
// (the secret names, the miniaeon command, MiniDiel), and counts the lines it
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
			lines[i] = anBefore.ReplaceAllString(r, "${1}n $2")
			n++
		}
	}
	return strings.Join(lines, "\n"), n
}

// scheduleOnActions reports whether Actions runs the workspace's schedule,
// set or by default (the workflow present and origin on GitHub; a MiniDiel
// workspace's workflow is still miniaeon.yml, so that counts too).
func scheduleOnActions(cfg *config.File) bool {
	if o := cfg.Scheduler.Owner; o != "" {
		return o == "actions"
	}
	if owner, _ := due.Owner(cfg); owner == "actions" {
		return true
	}
	root := scaffold.RepoRoot(cfg.WorkspaceDir)
	if _, err := os.Stat(filepath.Join(root, ".github", "workflows", "miniaeon.yml")); err != nil {
		return false
	}
	github, _ := gitpub.GitHubRemoteKnown(gitpub.OriginURL(cfg.WorkspaceDir))
	return github
}
