package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/gitpub"
	"github.com/aeonfun/diel/internal/gitsafe"
	"github.com/aeonfun/diel/internal/ledger"
	"github.com/aeonfun/diel/internal/merge3"
	"github.com/aeonfun/diel/internal/pack"
	"github.com/aeonfun/diel/internal/scaffold"
	"github.com/aeonfun/diel/internal/secrets"
	"github.com/aeonfun/diel/internal/selfcheck"
	"github.com/aeonfun/diel/internal/setup"
)

// Modes: an update lands as a pull request, or as a commit in this checkout.
const (
	ModePR   = "pr"
	ModeHere = "here"
)

// ApplyOptions drive Apply, which runs in the engine being updated TO, so its
// templates and config migrations are the new version's.
type ApplyOptions struct {
	WS      string
	From    string
	To      string
	Repo    string
	Channel string
	Mode    string
	DryRun  bool
	NoPacks bool
	// SourceDir is the target's source tree, for catalog packs. Empty fetches
	// it when a catalog pack needs it.
	SourceDir string
	Out       io.Writer
}

// FileChange is one workspace file the update writes or leaves alone.
type FileChange struct {
	Path   string        `json:"path"`
	Action merge3.Action `json:"action"`
}

// Report is what an update did, or (dry run) would do. Config lists the
// tables added to diel.toml for built-in skills it had none for.
type Report struct {
	From       string              `json:"from"`
	To         string              `json:"to"`
	Files      []FileChange        `json:"files,omitempty"`
	Conflicts  []string            `json:"conflicts,omitempty"`
	Notes      []string            `json:"notes,omitempty"`
	Migrations []string            `json:"migrations,omitempty"`
	Config     []string            `json:"config,omitempty"`
	Pin        string              `json:"pin,omitempty"`
	Packs      []pack.UpdateResult `json:"packs,omitempty"`
	PR         string              `json:"pr,omitempty"`
	Committed  bool                `json:"committed,omitempty"`
	// Applied is set when the update landed in this checkout (committed, or
	// written in a workspace that is not a git repo), so the local engines
	// follow it.
	Applied bool `json:"applied,omitempty"`
	Pending bool `json:"pending,omitempty"`
	// Paths are the workspace paths the update changed.
	Paths []string `json:"paths,omitempty"`
}

// shippedSkills maps each built-in skill this version ships to its skill.toml,
// for the skills that are in the workspace once the update's writes land: on
// disk already, or written by this update. A skill the operator deleted, and
// the update leaves deleted, is not one.
func shippedSkills(ws string, files []scaffold.ManagedFile, written map[string]bool) map[string][]byte {
	out := map[string][]byte{}
	for _, f := range files {
		rest, ok := strings.CutPrefix(f.Path, "skills/")
		if !ok {
			continue
		}
		name, file, ok := strings.Cut(rest, "/")
		if !ok || file != "skill.toml" {
			continue
		}
		if _, err := os.Stat(filepath.Join(ws, "skills", name, "skill.toml")); err == nil || written[f.Path] {
			out[name] = f.Content
		}
	}
	return out
}

// UpdateCommitPrefix starts every update commit and PR title, so rollback can
// find the last one.
const UpdateCommitPrefix = "diel: update to "

// ownedRoots are the workspace paths an update may write besides the managed
// files: the config, both locks, and the pack and skill trees.
var ownedRoots = []string{"diel.toml", LockFile, "packs", "skills"}

// Apply brings the workspace's engine-owned files, diel.toml and packs to
// opts.To. Every write is checked (the config still loads, selfcheck has no
// new failure) and undone when a check fails. In PR mode the result goes up
// as a branch and pull request and this checkout is put back as it was; in
// here mode it is committed, or, with conflicts, left for `update continue`.
func Apply(ctx context.Context, o ApplyOptions) (Report, error) {
	rep := Report{From: o.From, To: o.To}
	ws := o.WS
	if SelfSource(ws) {
		return rep, fmt.Errorf("this workspace is the engine's own source; update it with git pull")
	}
	if cfg, err := config.Load(filepath.Join(ws, "diel.toml")); err == nil {
		if msg := PinMismatch(ws, cfg); msg != "" {
			return rep, errors.New(msg)
		}
	}
	if o.Out == nil {
		o.Out = io.Discard
	}
	lock, haveLock, err := ReadLock(ws)
	if err != nil {
		return rep, fmt.Errorf("%s: %w", LockFile, err)
	}
	newFiles, err := scaffold.Managed(ws)
	if err != nil {
		return rep, err
	}
	var managed []string
	for _, f := range newFiles {
		managed = append(managed, f.Path)
	}
	for p := range lock.Files {
		managed = append(managed, p)
	}
	// An old (MiniAeon or Aeon Next) workflow migrate kept because it was edited: carried over
	// to the new workflow below, then removed.
	var kept []string
	for _, f := range newFiles {
		if kw, ok := keptWorkflow(ws, f.Path); ok {
			kept = append(kept, kw.edited)
		}
	}
	if !o.DryRun {
		if err := refuseDirty(ws, append(append(append([]string{}, ownedRoots...), managed...), kept...)); err != nil {
			return rep, err
		}
	}

	baseRef := lock.Version
	if !haveLock || baseRef == "" {
		baseRef = o.From
	}
	// The base is looked up where the engine comes from now, then where the
	// lock says it came from (`diel source set` moves the first).
	base := &baseTree{ws: ws, repos: uniq(o.Repo, lock.Repo, lock.BaseRepo), ref: baseRef}
	defer base.close()
	hashes := lock.Files
	if !haveLock {
		// No lock (a workspace from before update existed): the shipped copies
		// are the templates of the version it runs, when that is known.
		// That version is a guess (an unpinned engine moves on without the
		// files), so it counts as the base only for a file that still matches
		// it byte for byte; any other difference is the operator's to settle.
		hashes = map[string]string{}
		if files, ok := base.files(ctx); ok {
			for p, b := range files {
				if disk, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(p))); err == nil && merge3.Hash(disk) == merge3.Hash(b) {
					hashes[p] = merge3.Hash(b)
				}
			}
		}
	}

	type write struct {
		path    string
		content []byte
		mode    os.FileMode
		remove  bool
	}
	var writes []write
	newByPath := map[string]scaffold.ManagedFile{}
	for _, f := range newFiles {
		newByPath[f.Path] = f
	}
	all := map[string]bool{}
	for _, p := range managed {
		all[p] = true
	}
	for p := range hashes {
		all[p] = true
	}
	paths := make([]string, 0, len(all))
	for p := range all {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		var ours, theirs []byte
		if b, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(p))); err == nil {
			ours = b
		}
		nf, shipped := newByPath[p]
		if shipped {
			theirs = nf.Content
		}
		kw, kept := keptWorkflow(ws, p)
		if kept && shipped && (ours != nil || hashes[p] != "") {
			// The new workflow is already there: the kept copy is not
			// merged onto it, so it must not sit there unsaid.
			rep.Notes = append(rep.Notes, fmt.Sprintf("%s: your edited %s workflow is still kept as %s, but %s was already there, so its edits were not carried over: copy the ones you still want into %s by hand, then delete %s", p, productOf(kw.old), kw.edited, p, p, kw.edited))
		}
		if kept && shipped && ours == nil && hashes[p] == "" {
			r, note, carried, err := carryKept(ctx, base, kw, theirs, Display(baseRef), o.To, p)
			if err != nil {
				return rep, fmt.Errorf("%s: %w", p, err)
			}
			if note != "" {
				rep.Notes = append(rep.Notes, note)
			}
			rep.Files = append(rep.Files, FileChange{Path: p, Action: r.Action})
			if r.Action == merge3.Conflict {
				rep.Conflicts = append(rep.Conflicts, p)
			}
			writes = append(writes, write{path: p, content: r.Content, mode: nf.Mode | 0o644})
			if carried {
				rep.Files = append(rep.Files, FileChange{Path: kw.edited, Action: merge3.Remove})
				writes = append(writes, write{path: kw.edited, remove: true})
			}
			continue
		}
		if strings.HasSuffix(p, "/skill.toml") {
			// A tools list both sides hold in a different order is the same
			// list: take the new order rather than conflict on it.
			ours = alignToolsOrder(ours, theirs)
		}
		in := merge3.Input{
			Ours: ours, Theirs: theirs, BaseHash: hashes[p],
			Base: func() ([]byte, bool) {
				files, ok := base.files(ctx)
				if !ok {
					return nil, false
				}
				b, ok := files[p]
				return b, ok
			},
			OursLabel: "yours", BaseLabel: "diel " + Display(baseRef), TheirsLabel: "diel " + Display(o.To),
		}
		renamed := renameEdited(ctx, &in, base, p)
		oursRegions := managedSides(&in)
		r, err := merge3.Decide(ctx, in)
		if err != nil {
			return rep, fmt.Errorf("%s: %w", p, err)
		}
		if renamed {
			if r.Action == merge3.Same || r.Action == merge3.Keep {
				// The edits stay, under today's names.
				r = merge3.Result{Action: merge3.Merged, Content: in.Ours}
			}
			if r.Action.Changes() && r.Action != merge3.Update {
				rep.Notes = append(rep.Notes, p+": your edits were given today's names (MINIAEON_* and AEON_* -> DIEL_*, aeon.toml -> diel.toml, `aeon` and `miniaeon` commands -> `diel`); check them")
			}
		}
		if oursRegions != nil && r.Action.Changes() && r.Content != nil {
			// The managed regions go back as they were; the sync steps below
			// rewrite them from diel.toml.
			r.Content = scaffold.WithRegions(r.Content, oursRegions)
			if bytes.Equal(r.Content, ours) {
				r = merge3.Result{Action: merge3.Same}
			}
		}
		if r.Action == merge3.Same {
			continue
		}
		if r.Action == merge3.Conflict && nf.Mode&0o111 != 0 {
			// Conflict markers would make the launcher (or a script) fail to
			// run, and with it `update continue`: the new version wins, and
			// the operator's copy stays in git history.
			r = merge3.Result{Action: merge3.Update, Content: theirs}
			rep.Notes = append(rep.Notes, p+": you and the new version both changed it; it has to stay runnable, so the new version replaced yours (your copy is in git history)")
		}
		rep.Files = append(rep.Files, FileChange{Path: p, Action: r.Action})
		switch r.Action {
		case merge3.Conflict:
			rep.Conflicts = append(rep.Conflicts, p)
		case merge3.KeptDeleted:
			rep.Notes = append(rep.Notes, p+": you deleted it and the new version changed it; it stays deleted")
		case merge3.KeptChanged:
			rep.Notes = append(rep.Notes, p+": the new version drops it; your edited copy stays")
		}
		if r.Action.Changes() {
			mode := nf.Mode
			if mode == 0 {
				mode = 0o644
			}
			writes = append(writes, write{path: p, content: r.Content, mode: mode, remove: r.Action == merge3.Remove})
		}
	}

	cfgPath := filepath.Join(ws, "diel.toml")
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		return rep, err
	}
	migrated, ran, err := config.Migrate(rawCfg)
	if err != nil {
		return rep, err
	}
	rep.Migrations = ran
	// A built-in skill this version ships gets the [skills.<name>] table (and
	// any grant it needs) a fresh init writes, disabled, when diel.toml has
	// none: the migrations only run on a config version bump, so without this
	// an updated workspace carried the skill's files but no settings for it.
	tmplCfg, err := fs.ReadFile(scaffold.Templates(), "diel.toml")
	if err != nil {
		return rep, err
	}
	written := map[string]bool{}
	for _, w := range writes {
		if !w.remove {
			written[w.path] = true
		}
	}
	migrated, rep.Config, err = addMissingSkillBlocks(migrated, tmplCfg, shippedSkills(ws, newFiles, written))
	if err != nil {
		return rep, err
	}
	cfgNow, err := config.ParseBytes(migrated, ws)
	if err != nil {
		return rep, fmt.Errorf("diel.toml after migration: %w", err)
	}
	// The repo pinned from here on is the one this update came from (o.Repo,
	// from the workflow pin or the lock), never diel.toml's, which a skill
	// run can push.
	pinRepo := ""
	if strings.TrimSpace(cfgNow.Actions.SourceRepo) != "" {
		pinRepo = o.Repo
	}
	if pinRepo != "" && (strings.TrimSpace(cfgNow.Actions.SourceRef) != o.To || strings.TrimSpace(cfgNow.Actions.SourceRepo) != pinRepo) {
		rep.Pin = fmt.Sprintf("[actions] source_ref %q -> %q", cfgNow.Actions.SourceRef, o.To)
	}

	newLock := Lock{Version: o.To, Repo: o.Repo, Channel: o.Channel, UpdatedAt: time.Now().UTC().Format(time.RFC3339), Files: map[string]string{}}
	for _, f := range newFiles {
		newLock.Files[f.Path] = merge3.Hash(f.Content)
	}

	packLock, _ := pack.LoadLock(ws)
	if o.DryRun {
		if !o.NoPacks {
			for _, e := range packLock.Packs {
				res, err := pack.Update(ctx, ws, e.Name, pack.UpdateOptions{CatalogRoot: o.SourceDir, EngineRepo: o.Repo, EngineRef: o.To, DryRun: true, InstallOptions: pack.InstallOptions{NonInteractive: true}})
				if err != nil {
					rep.Notes = append(rep.Notes, "pack "+e.Name+": "+err.Error())
					continue
				}
				rep.Packs = append(rep.Packs, res)
			}
		}
		return rep, nil
	}

	roots := append(append(append([]string{}, ownedRoots...), managed...), kept...)
	snap, err := takeSnapshot(ws, roots)
	if err != nil {
		return rep, err
	}
	before := failing(ws, time.Now())
	fail := func(err error) (Report, error) {
		if rerr := snap.restore(); rerr != nil {
			return rep, fmt.Errorf("%w; putting the files back also failed: %v", err, rerr)
		}
		return rep, fmt.Errorf("%w (nothing was changed)", err)
	}

	for _, w := range writes {
		p := filepath.Join(ws, filepath.FromSlash(w.path))
		if w.remove {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				return fail(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return fail(err)
		}
		if err := ledger.WriteFileAtomic(p, w.content, w.mode); err != nil {
			return fail(err)
		}
		if err := os.Chmod(p, w.mode); err != nil {
			return fail(err)
		}
	}
	if string(migrated) != string(rawCfg) {
		if err := ledger.WriteFileAtomic(cfgPath, migrated, 0o644); err != nil {
			return fail(err)
		}
	}
	if rep.Pin != "" {
		if err := setup.SetActionsSource(ws, pinRepo, o.To); err != nil {
			return fail(err)
		}
	}
	// The workflow just merged may be the template's, with an empty pin.
	pinRef := cfgNow.Actions.SourceRef
	if rep.Pin != "" {
		pinRef = o.To
	}
	if _, err := setup.SyncEnginePin(ws, setup.EnginePin(pinRepo, pinRef)); err != nil {
		return fail(err)
	}
	if !o.NoPacks {
		src, srcCommit := o.SourceDir, ""
		if src != "" {
			// The commit the catalog packs come from, recorded in
			// packs/lock.json (without it the next update reads "local").
			srcCommit = repoHead(ctx, src)
		}
		for _, e := range packLock.Packs {
			if src == "" && pack.CatalogSource(e.Source) != "" && o.To != "" {
				fmt.Fprintf(o.Out, "fetching %s@%s for the catalog packs\n", o.Repo, Display(o.To))
				dir, commit, err := FetchSource(ctx, o.Repo, o.To)
				if err != nil {
					rep.Notes = append(rep.Notes, "catalog packs not updated: "+err.Error())
					src = "-"
				} else {
					defer os.RemoveAll(dir)
					src, srcCommit = dir, commit
				}
			}
			if src == "-" && pack.CatalogSource(e.Source) != "" {
				continue
			}
			catalog := src
			if catalog == "-" {
				catalog = ""
			}
			res, err := pack.Update(ctx, ws, e.Name, pack.UpdateOptions{CatalogRoot: catalog, CatalogCommit: srcCommit, EngineRepo: o.Repo, EngineRef: o.To, TheirsLabel: "pack " + e.Name + " (diel " + Display(o.To) + ")", InstallOptions: pack.InstallOptions{NonInteractive: true}})
			if err != nil {
				rep.Notes = append(rep.Notes, "pack "+e.Name+" not updated: "+err.Error())
				continue
			}
			rep.Packs = append(rep.Packs, res)
			for _, c := range res.Conflicts {
				rep.Conflicts = append(rep.Conflicts, c)
			}
		}
	}
	// The workflow's managed parts follow the new template and config, as
	// `diel secrets workflow` writes them: the Run skill step's
	// skill-secrets block (the merged template brings an empty one) and the
	// dispatch job's engine pin (the new source_ref).
	if cfgAfter, err := config.Load(cfgPath); err == nil {
		if items, err := secrets.Required(cfgAfter, ws); err != nil {
			rep.Notes = append(rep.Notes, "workflow secrets not synced: "+err.Error())
		} else if _, _, err := secrets.SyncFile(cfgAfter, items); err != nil {
			rep.Notes = append(rep.Notes, "workflow secrets not synced: "+err.Error())
		}
	}
	if err := WriteLock(ws, newLock); err != nil {
		return fail(err)
	}

	// Checks: the workspace still loads with this engine, and selfcheck has
	// no failure it did not have before.
	if _, err := config.Load(cfgPath); err != nil {
		return fail(fmt.Errorf("check failed: diel.toml does not load after the update: %w", err))
	}
	if nf := newFailures(before, failing(ws, time.Now())); len(nf) > 0 {
		return fail(fmt.Errorf("check failed: selfcheck %s after the update", strings.Join(nf, ", ")))
	}
	if checkHook != nil {
		if err := checkHook(ws); err != nil {
			return fail(fmt.Errorf("check failed: %w", err))
		}
	}

	changed, err := changedPaths(ws, roots)
	if err != nil {
		return fail(err)
	}
	rep.Paths = changed
	if len(changed) == 0 {
		return rep, nil
	}

	switch o.Mode {
	case ModePR:
		url, err := propose(ws, rep, changed)
		if rerr := snap.restore(); rerr != nil && err == nil {
			err = fmt.Errorf("putting this checkout back after opening the PR: %w", rerr)
		}
		rep.PR = url
		return rep, err
	default:
		if len(rep.Conflicts) > 0 {
			rep.Pending = true
			if err := savePending(ws, Pending{From: o.From, To: o.To, Repo: o.Repo, Conflicts: rep.Conflicts, Paths: changed, Started: time.Now().UTC()}); err != nil {
				return fail(err)
			}
			return rep, nil
		}
		ok, err := commitPaths(ws, changed, commitMessage(rep))
		if err != nil {
			return fail(err)
		}
		rep.Committed = ok
		rep.Applied = ok || !inGit(ws)
		return rep, nil
	}
}

// managedSides sets aside the managed regions of a workflow (engine pin,
// outbound mode, schedule, skill secrets) before the merge: they are written
// from diel.toml, so they differ from the template in every workspace, and
// left in they made the merge conflict on the lines around them (or, with no
// base recorded, on the whole file). Ours and the base take the new
// template's region bodies; the operator's are returned to be put back after
// the merge. A base the lock does not record (a workspace initialized before
// init recorded the workflow) is the old version's template when the file
// matches it outside the regions. nil when the file has no regions.
func managedSides(in *merge3.Input) map[string][]string {
	if in.Ours == nil || in.Theirs == nil || !scaffold.HasRegions(in.Theirs) {
		return nil
	}
	mine, ok := scaffold.Regions(in.Ours)
	if !ok || len(mine) == 0 {
		return nil
	}
	tr, ok := scaffold.Regions(in.Theirs)
	if !ok {
		return nil
	}
	orig := in.Ours
	in.Ours = scaffold.WithRegions(orig, tr)
	if in.BaseHash != "" && merge3.Hash(in.Ours) == in.BaseHash {
		return mine
	}
	if in.Base == nil {
		return mine
	}
	b, ok := in.Base()
	if !ok {
		return mine
	}
	if (in.BaseHash != "" && merge3.Hash(b) == in.BaseHash) || (in.BaseHash == "" && scaffold.SameOutsideRegions(orig, b)) {
		bn := scaffold.WithRegions(b, tr)
		in.BaseHash = merge3.Hash(bn)
		in.Base = func() ([]byte, bool) { return bn, true }
	}
	return mine
}

// checkHook is an extra post-update check, for tests.
var checkHook func(ws string) error

// failing lists selfcheck's hard failures in the workspace as it is now.
func failing(ws string, now time.Time) map[string]bool {
	out := map[string]bool{}
	cfg, err := config.Load(filepath.Join(ws, "diel.toml"))
	if err != nil {
		return out
	}
	for _, r := range selfcheck.Run(ws, cfg, now).Results {
		if r.Status == selfcheck.Fail {
			out[fmt.Sprintf("%d (%s)", r.ID, r.Name)] = true
		}
	}
	return out
}

func newFailures(before, after map[string]bool) []string {
	var out []string
	for k := range after {
		if !before[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// refuseDirty stops an update over uncommitted edits to the paths it writes:
// the merge needs to know which copy is the operator's, and a failed update
// puts back what was committed. Outside git there is nothing to check.
// RefuseDirty is refuseDirty over every path an update may write: the owned
// roots, the files diel.lock records and the ones this build ships.
func RefuseDirty(ws string) error {
	paths := append([]string{}, ownedRoots...)
	if l, _, err := ReadLock(ws); err == nil {
		for p := range l.Files {
			paths = append(paths, p)
		}
	}
	if files, err := scaffold.Managed(ws); err == nil {
		for _, f := range files {
			paths = append(paths, f.Path)
		}
	}
	return refuseDirty(ws, paths)
}

func refuseDirty(ws string, paths []string) error {
	if !inGit(ws) {
		return nil
	}
	dirty, err := statusPaths(ws, paths)
	if err != nil {
		return err
	}
	if len(dirty) > 0 {
		if len(dirty) > 8 {
			dirty = append(dirty[:8], "...")
		}
		return fmt.Errorf("commit or stash these first, an update writes them: %s", strings.Join(dirty, ", "))
	}
	return nil
}

// existingPathspecs keeps the paths git can take as pathspecs (a path that
// leaves the repo is an error to git status).
func existingPathspecs(ws string, paths []string) []string {
	root := scaffold.RepoRoot(ws)
	var out []string
	seen := map[string]bool{}
	for _, p := range paths {
		abs := filepath.Join(ws, filepath.FromSlash(p))
		if rel, err := filepath.Rel(root, abs); err != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, filepath.FromSlash(p))
		}
	}
	return out
}

// changedPaths lists the workspace paths under roots that differ from HEAD
// (or, outside git, every file under them).
func changedPaths(ws string, roots []string) ([]string, error) {
	if !inGit(ws) {
		return roots, nil
	}
	rels, err := statusPaths(ws, roots)
	if err != nil {
		return nil, err
	}
	root := scaffold.RepoRoot(ws)
	var paths []string
	for _, rel := range rels {
		// git status prints paths relative to the repo root; turn them back
		// into workspace paths.
		abs := filepath.Join(root, filepath.FromSlash(rel))
		wsRel, err := filepath.Rel(ws, abs)
		if err != nil {
			continue
		}
		paths = append(paths, filepath.ToSlash(wsRel))
	}
	sort.Strings(paths)
	return paths, nil
}

// statusPaths lists the repo-root-relative paths under the given workspace
// paths that differ from HEAD. -z keeps names with unusual characters intact.
func statusPaths(ws string, paths []string) ([]string, error) {
	args := append([]string{"status", "--porcelain", "-z", "-uall", "--no-renames", "--"}, existingPathspecs(ws, paths)...)
	out, err := gitRaw(ws, args...)
	if err != nil {
		return nil, err
	}
	var rels []string
	for _, entry := range strings.Split(out, "\x00") {
		if len(entry) > 3 {
			rels = append(rels, entry[3:])
		}
	}
	return rels, nil
}

func inGit(ws string) bool {
	_, err := git(ws, "rev-parse", "--is-inside-work-tree")
	return err == nil
}

func git(dir string, args ...string) (string, error) {
	out, err := gitRaw(dir, args...)
	return strings.TrimRight(out, "\n"), err
}

func gitRaw(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", gitsafe.With(append([]string{"-c", "status.relativePaths=false"}, args...)...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// commitPaths commits workspace paths from the repo root: a workspace in a
// subdirectory has engine-owned files (the workflows) above it, which a
// commit run inside the subdirectory would leave out.
func commitPaths(ws string, paths []string, msg string) (bool, error) {
	if !inGit(ws) {
		return false, nil
	}
	root, rootPaths, err := rootRelative(ws, paths)
	if err != nil {
		return false, err
	}
	return gitpub.Git{}.CommitPaths(root, rootPaths, msg)
}

// rootRelative turns workspace paths into repo-root paths.
func rootRelative(ws string, paths []string) (string, []string, error) {
	root := scaffold.RepoRoot(ws)
	var out []string
	for _, p := range paths {
		rel, err := filepath.Rel(root, filepath.Join(ws, filepath.FromSlash(p)))
		if err != nil {
			return "", nil, err
		}
		out = append(out, filepath.ToSlash(rel))
	}
	return root, out, nil
}

// propose opens the update as a pull request from the paths written in ws.
func propose(ws string, rep Report, paths []string) (string, error) {
	branch := "diel/update-" + branchSafe(Display(rep.To))
	// A second run for the same version would collide with the first one's
	// branch on origin: point at it instead.
	if out, err := git(ws, "ls-remote", "--heads", "origin", branch); err == nil && strings.TrimSpace(out) != "" {
		return "", fmt.Errorf("branch %s is already on origin (an update PR for %s is open or was left behind): merge or close it, or delete the branch, then retry", branch, Display(rep.To))
	}
	root, rootPaths, err := rootRelative(ws, paths)
	if err != nil {
		return "", err
	}
	return gitpub.Git{}.Propose(root, gitpub.Proposal{
		Branch: branch,
		Title:  UpdateCommitPrefix + Display(rep.To),
		Body:   prBody(rep),
		Paths:  rootPaths,
		Draft:  len(rep.Conflicts) > 0,
	})
}

func branchSafe(s string) string {
	s = strings.ReplaceAll(s, "commit ", "")
	var b strings.Builder
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '-', c == '_':
			b.WriteRune(c)
		default:
			b.WriteRune('-')
		}
	}
	return b.String()
}

func commitMessage(rep Report) string {
	return UpdateCommitPrefix + Display(rep.To)
}

// prBody is the update PR description: what moved, what merged, and the
// conflicts to settle before merging.
func prBody(rep Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Diel %s -> %s.\n\n", Display(rep.From), Display(rep.To))
	if len(rep.Conflicts) > 0 {
		b.WriteString("**Conflicts to settle before merging** (both you and the new version changed the same lines; the files carry `<<<<<<<` markers):\n\n")
		for _, c := range rep.Conflicts {
			fmt.Fprintf(&b, "- [ ] `%s`\n", c)
		}
		b.WriteString("\nThis PR is a draft until they are fixed. Edit the files on this branch, then mark it ready.\n\n")
	}
	b.WriteString(Summary(rep))
	b.WriteString("\nMerging moves the engine for Actions runs and the local launcher. `diel update rollback` undoes it.\n")
	return b.String()
}

// Summary lists an update's changes for the PR body and the terminal.
func Summary(rep Report) string {
	var b strings.Builder
	counts := map[merge3.Action][]string{}
	for _, f := range rep.Files {
		counts[f.Action] = append(counts[f.Action], f.Path)
	}
	line := func(label string, a merge3.Action) {
		if ps := counts[a]; len(ps) > 0 {
			fmt.Fprintf(&b, "- %s (%d): %s\n", label, len(ps), clipList(ps, 12))
		}
	}
	line("updated", merge3.Update)
	line("added", merge3.Add)
	line("removed", merge3.Remove)
	line("merged with your edits", merge3.Merged)
	line("kept your version", merge3.Keep)
	// Pack skill files in conflict count too: the closing line lists them,
	// and a count that left them out read as fewer files to fix.
	conflicts := append([]string{}, counts[merge3.Conflict]...)
	for _, p := range rep.Packs {
		for _, c := range p.Conflicts {
			if !slices.Contains(conflicts, c) {
				conflicts = append(conflicts, c)
			}
		}
	}
	if len(conflicts) > 0 {
		fmt.Fprintf(&b, "- conflicts (%d): %s\n", len(conflicts), clipList(conflicts, 12))
	}
	if rep.Pin != "" {
		fmt.Fprintf(&b, "- engine pin: %s\n", rep.Pin)
	}
	for _, m := range rep.Migrations {
		fmt.Fprintf(&b, "- diel.toml migration: %s\n", m)
	}
	for _, c := range rep.Config {
		fmt.Fprintf(&b, "- diel.toml added: %s\n", c)
	}
	for _, p := range rep.Packs {
		if !p.Changed {
			continue
		}
		s := fmt.Sprintf("- pack %s: %s -> %s", p.Name, short(p.From), short(p.To))
		if len(p.NewSkills) > 0 {
			s += ", new skills (disabled): " + strings.Join(p.NewSkills, ", ")
		}
		if n := len(p.Files); n > 0 {
			s += fmt.Sprintf(", %d skill files", n)
		}
		b.WriteString(s + "\n")
	}
	for _, n := range rep.Notes {
		fmt.Fprintf(&b, "- note: %s\n", n)
	}
	for _, p := range rep.Packs {
		for _, n := range p.Notes {
			fmt.Fprintf(&b, "- note (pack %s): %s\n", p.Name, n)
		}
	}
	return b.String()
}

func clipList(ps []string, n int) string {
	if len(ps) > n {
		return strings.Join(ps[:n], ", ") + fmt.Sprintf(" and %d more", len(ps)-n)
	}
	return strings.Join(ps, ", ")
}

func short(c string) string {
	switch {
	case c == "":
		return "local"
	case IsSHA(c):
		return c[:7]
	}
	return c
}

// baseTree is the engine-owned files of the version the workspace came from,
// fetched from source only when a merge needs them.
type baseTree struct {
	ws, ref string
	repos   []string
	done    bool
	dir     string
	m       map[string][]byte
	// unfetched is set when no repo would give ref: most often a token
	// that cannot read the repo the base version lives in.
	unfetched bool
}

// legacySource is the repo the base version most likely lives in: the old
// engine repo when the base list has it, else the last one.
func (b *baseTree) legacySource() string {
	for _, r := range b.repos {
		if LegacyRepo(r) {
			return r
		}
	}
	if len(b.repos) == 0 {
		return ""
	}
	return b.repos[len(b.repos)-1]
}

func uniq(xs ...string) []string {
	var out []string
	for _, x := range xs {
		if x != "" && !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

func (b *baseTree) files(ctx context.Context) (map[string][]byte, bool) {
	if b.done {
		return b.m, b.m != nil
	}
	b.done = true
	if b.ref == "" {
		return nil, false
	}
	var dir string
	for _, repo := range b.repos {
		d, _, err := FetchSource(ctx, repo, b.ref)
		if err == nil {
			dir = d
			break
		}
	}
	if dir == "" {
		b.unfetched = true
		return nil, false
	}
	b.dir = dir
	files, err := scaffold.ManagedFrom(os.DirFS(templatesIn(dir)), b.ws)
	if err != nil {
		return nil, false
	}
	b.m = map[string][]byte{}
	for _, f := range files {
		b.m[f.Path] = f.Content
	}
	return b.m, true
}

func (b *baseTree) close() {
	if b.dir != "" {
		_ = os.RemoveAll(b.dir)
	}
}

// Pending is an in-place update stopped on conflicts, finished by
// `diel update continue`.
type Pending struct {
	From      string    `json:"from"`
	To        string    `json:"to"`
	Repo      string    `json:"repo"`
	Conflicts []string  `json:"conflicts"`
	Paths     []string  `json:"paths"`
	Started   time.Time `json:"started"`
	// Engine is the new engine binary waiting to be swapped in.
	Engine string `json:"engine,omitempty"`
	Self   string `json:"self,omitempty"`
}

func pendingFile(ws string) string { return filepath.Join(ws, ".diel", "update-pending.json") }

func savePending(ws string, p Pending) error {
	if err := os.MkdirAll(filepath.Join(ws, ".diel"), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return ledger.WriteFileAtomic(pendingFile(ws), raw, 0o644)
}

// LoadPending reads an unfinished in-place update.
func LoadPending(ws string) (Pending, bool) {
	raw, err := os.ReadFile(pendingFile(ws))
	if err != nil {
		return Pending{}, false
	}
	var p Pending
	if json.Unmarshal(raw, &p) != nil {
		return Pending{}, false
	}
	return p, true
}

// ClearPending drops the unfinished-update record.
func ClearPending(ws string) error {
	err := os.Remove(pendingFile(ws))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// repoHead is the commit checked out in dir when dir is the root of a git
// checkout, else "": a plain folder inside some other repo would report that
// repo's HEAD, which says nothing about where its files came from.
func repoHead(ctx context.Context, dir string) string {
	top, err := gitIn(ctx, dir, false, "rev-parse", "--show-toplevel")
	if err != nil {
		return ""
	}
	a, err1 := filepath.EvalSymlinks(strings.TrimSpace(top))
	b, err2 := filepath.EvalSymlinks(dir)
	if err1 != nil || err2 != nil || a != b {
		return ""
	}
	head, err := gitIn(ctx, dir, false, "rev-parse", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(head)
}
