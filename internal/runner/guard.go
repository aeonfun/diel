package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitsafe"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/outbound"
	"github.com/aeonfun/aeon-next/internal/providerpause"
	"github.com/aeonfun/aeon-next/internal/scope"
)

// guardGitPaths are the parts of .git that decide what a git command runs: the
// config (hooksPath, fsmonitor, filter and diff drivers, sshCommand, includes,
// credential helpers), info/attributes (which files a filter applies to) and
// the hooks. scope.Take skips .git as a whole, so without this a skill could
// leave any of them for the engine's next git command, or the operator's.
// commondir makes git read the config, refs and objects of another dir it
// names, config.worktree is a second config file, and remotes/ and branches/
// define remotes the old way; none of them belongs in a main checkout's .git.
var guardGitPaths = []string{".git/config", ".git/info", ".git/hooks", ".git/commondir", ".git/config.worktree", ".git/remotes", ".git/branches"}

// errCommonDir refuses a checkout whose .git redirects git elsewhere: with a
// .git/commondir every git command the engine runs would read a config the
// engine never pinned.
var errCommonDir = errors.New(".git/commondir is present: git would read another dir's config and refs; remove it before running")

// guardLaunchPaths are what the local daemon runs or loads outside the
// sandbox: the committed ./aeon launcher (the LaunchAgent runs it with
// daemon.env exported) and the legacy in-workspace daemon.env (its keys are
// migrated into the real one). Scope skips both, so a run could rewrite the
// launcher, or plant a daemon.env, for the next unsandboxed tick. Both are
// restored exactly.
var guardLaunchPaths = []string{"aeon", ".aeon/daemon.env"}

// guardExecPaths are executable dirs under the scope-skipped .aeon/: the
// staged toolchain (its bin dir on omp's PATH and the venvs and npm prefixes
// those bin links point into), the engine binary the local launcher runs, and
// the engine source it builds that binary from. They are too large to copy
// every run, so a change there is removed rather than restored, and the
// launcher or toolchain stages it again.
var guardExecPaths = []string{".aeon/toolchain", ".aeon/bin", ".aeon-src"}

// guardToolDirs hold one install folder per staged tool (pyenv/semgrep,
// npm/deepsec). A changed file in one is removed with the whole folder (see
// dropToolDirs).
var guardToolDirs = []string{".aeon/toolchain/pyenv/", ".aeon/toolchain/npm/"}

// guardCounterPaths are the engine's own counters under memory/. scope.Take
// skips them because the engine rewrites them during a run, but they gate
// max_daily_actions, the circuit breaker and the provider pause, so a skill
// must not be able to reset them. The outbound dispatcher's records are
// pinned with them: an approval there is what lets the engine send a
// disclosure, so no run may write one.
var guardCounterPaths = []string{"memory/cron-state.json", config.GrantUsageFile, providerpause.File, providerpause.AlertFile, outbound.Dir}

// guardAnchorPaths are the engine's top-level trees, pinned by identity: a
// run that renames or moves one (mv .git .GIT, mv .git backup) has it put
// back under its own name before anything else is restored (#534).
var guardAnchorPaths = []string{".git", ".aeon", ompDir}

// runGuard pins, around every omp invocation, the engine-owned paths scope.Take
// skips, and restores them the moment omp exits: before the engine runs git,
// reads its counters or starts omp again. A change it had to undo is a scope
// violation.
type runGuard struct {
	workspace string
	store     *ledger.Store
	cfg       *config.File
	root      *ledger.Record // the engine's own record of the guarded run
	delegates bool

	anchors *scope.Anchors // .git, .aeon and .omp themselves: moved back
	git     *scope.Pin     // .git paths: restored exactly
	refs    gitRefs        // HEAD, branches and tags: put back unless a child moved them
	hasRefs bool
	// settled is the refs as restore left them, for settle.
	settled    gitRefs
	hasSettled bool
	omp        *scope.Pin // the engine's .omp (MCP config, task agents): restored exactly
	exec       *scope.Pin // executable dirs: a change is removed
	counters   *scope.Pin
	children   map[string]bool // child runs that existed when pinned
	// childPaths is what a delegated child run commits (publishPaths), so a
	// commit a child made during the omp call can be told from the skill's.
	childPaths func(*ledger.Record) []string

	viol []string
	err  error
}

// newRunGuard guards the run root. delegates is whether the skill may delegate
// at all; without it no child run can appear, so the ledger is never listed.
func newRunGuard(workspace string, store *ledger.Store, cfg *config.File, root *ledger.Record, delegates bool) *runGuard {
	return &runGuard{workspace: workspace, store: store, cfg: cfg, root: root, delegates: delegates}
}

// pin snapshots every guarded path. A failure leaves the run unguarded, so the
// caller does not start omp.
func (g *runGuard) pin() error {
	if g == nil {
		return nil
	}
	g.close()
	if _, err := os.Lstat(filepath.Join(g.workspace, ".git", "commondir")); err == nil {
		return fmt.Errorf("pin engine paths: %w", errCommonDir)
	}
	var err error
	if g.anchors, err = scope.PinAnchors(g.workspace, guardAnchorPaths); err != nil {
		return fmt.Errorf("pin engine paths: %w", err)
	}
	if g.git, err = scope.PinPaths(g.workspace, append(slices.Clone(guardGitPaths), guardLaunchPaths...), true); err != nil {
		return fmt.Errorf("pin engine paths: %w", err)
	}
	g.refs, g.hasRefs = readRefs(g.workspace)
	// Pinned with the engine's own modes, then locked for the invocation; the
	// restore unlocks first, so the lock is never mistaken for a change.
	if err := unlockWorkspaceOMP(g.workspace); err != nil {
		return fmt.Errorf("pin engine paths: %w", err)
	}
	if g.omp, err = scope.PinPaths(g.workspace, []string{ompDir}, true); err != nil {
		return fmt.Errorf("pin engine paths: %w", err)
	}
	if err := lockWorkspaceOMP(g.workspace); err != nil {
		return fmt.Errorf("pin engine paths: %w", err)
	}
	if g.exec, err = scope.PinPaths(g.workspace, guardExecPaths, false); err != nil {
		return fmt.Errorf("pin engine paths: %w", err)
	}
	if g.counters, err = scope.PinPaths(g.workspace, guardCounterPaths, true); err != nil {
		return fmt.Errorf("pin engine paths: %w", err)
	}
	g.children = map[string]bool{}
	for _, c := range g.childRuns() {
		g.children[c.ID] = true
	}
	return nil
}

// restore undoes every change to a guarded path since pin and records it.
//
// A delegated child runs as its own engine process during the parent's omp
// call, in the same workspace, and legitimately writes some of these paths
// itself: its own MCP config, a toolchain it stages, its counters. Those
// changes cannot be told apart from the skill's, so when a child ran they are
// still undone but not flagged. .git is flagged regardless; no engine run
// writes the guarded parts of it.
//
// Anything a skill added under .omp (a custom tool, a settings file, an agent)
// is removed here, before the next cascade or variant invocation starts omp.
func (g *runGuard) restore() {
	if g == nil || g.git == nil {
		return
	}
	// First, so every check below finds .git, .aeon and .omp where it
	// looks. No engine run moves them, so a move is flagged even when a
	// delegated child ran.
	moved, err := g.anchors.Restore()
	g.viol = append(g.viol, moved...)
	g.err = errors.Join(g.err, err)
	g.err = errors.Join(g.err, unlockWorkspaceOMP(g.workspace))
	var fresh []*ledger.Record
	for _, c := range g.childRuns() {
		if !g.children[c.ID] {
			fresh = append(fresh, c)
		}
	}
	undone, err := g.git.Restore()
	g.viol = append(g.viol, undone...)
	g.err = errors.Join(g.err, err)
	// After .git/config is back, so the git commands below run none of a
	// skill's config.
	if g.hasRefs {
		undone, err := g.restoreRefs(fresh)
		g.viol = append(g.viol, undone...)
		g.err = errors.Join(g.err, err)
	}
	for _, p := range []*scope.Pin{g.omp, g.exec} {
		undone, err := p.Restore()
		if len(fresh) == 0 {
			g.viol = append(g.viol, undone...)
		}
		g.err = errors.Join(g.err, err)
		if p == g.exec {
			g.err = errors.Join(g.err, dropToolDirs(g.workspace, undone))
		}
	}
	g.restoreCounters(fresh)
	// The .git pin stays open for settle: a process the run left behind can
	// still write .git after this point, before the engine commits and pushes.
	git := g.git
	g.git = nil
	g.close()
	g.git = git
	g.settled, g.hasSettled = readRefs(g.workspace)
}

// settle runs right before each engine git command that publishes (the
// run's commit, its push): it puts the guarded .git paths back as pinned once
// more and returns what it undid, so a write by a process that outlived omp
// never reaches git. With head, HEAD is also held where restore left it: no
// engine step between restore and the run's commit moves it, so a move is the
// leftover process committing on its own.
func (g *runGuard) settle(head bool) ([]string, error) {
	if g == nil || g.git == nil {
		return nil, nil
	}
	undone, err := g.git.Restore()
	if !head || !g.hasSettled {
		return undone, err
	}
	now, ok := readRefs(g.workspace)
	if ok && now.head == g.settled.head && now.sha == g.settled.sha {
		return undone, err
	}
	pinned := g.refs
	g.refs = g.settled
	moved, rerr := g.restoreRefs(nil)
	g.refs = pinned
	return append(undone, moved...), errors.Join(err, rerr)
}

// dropToolDirs removes the whole install folder of every staged tool the run
// changed. Removing only the changed file is not enough: pip would still list
// the package as installed and the recipe's install would do nothing. With the
// folder gone, the bin link dangles, the recipe's check fails, and the next run
// that needs the tool stages it again from scratch.
func dropToolDirs(workspace string, undone []string) error {
	var dirs []string
	for _, v := range undone {
		_, rel, _ := strings.Cut(v, ":")
		for _, base := range guardToolDirs {
			tool, _, _ := strings.Cut(strings.TrimPrefix(rel, base), "/")
			if strings.HasPrefix(rel, base) && tool != "" {
				dirs = append(dirs, base+tool)
			}
		}
	}
	slices.Sort(dirs)
	var errs []error
	for _, d := range slices.Compact(dirs) {
		errs = append(errs, scope.Remove(workspace, d))
	}
	return errors.Join(errs...)
}

// restoreCounters puts the counters back as pinned. When a delegated child ran
// (fresh), its effects are carried over instead of flagged: its cron entry is
// folded in again from its ledger record, and the grant counters and provider
// pauses are merged so they can only go up, never back down.
func (g *runGuard) restoreCounters(fresh []*ledger.Record) {
	usage, _, _ := scope.ReadFileNoFollow(g.workspace, config.GrantUsageFile)
	pause, _, _ := scope.ReadFileNoFollow(g.workspace, providerpause.File)
	alerts, _, _ := scope.ReadFileNoFollow(g.workspace, providerpause.AlertFile)
	undone, err := g.counters.Restore()
	g.err = errors.Join(g.err, err)
	if len(fresh) == 0 {
		g.viol = append(g.viol, undone...)
		return
	}
	if len(undone) == 0 {
		return
	}
	for _, c := range fresh {
		g.err = errors.Join(g.err, g.store.TouchCron(c.Skill, c))
	}
	if usage != nil {
		base, _ := g.counters.Before(config.GrantUsageFile)
		g.err = errors.Join(g.err, config.MergeDailyUsage(g.workspace, base, base, usage))
	}
	if pause != nil {
		before, _ := g.counters.Before(providerpause.File)
		g.err = errors.Join(g.err, providerpause.Merge(g.workspace, before, pause, time.Now()))
	}
	if alerts != nil {
		before, _ := g.counters.Before(providerpause.AlertFile)
		g.err = errors.Join(g.err, providerpause.MergeAlerts(g.workspace, before, alerts))
	}
}

// childRuns lists the runs delegated from this one so far, including the runs
// its children delegated in turn: they ran inside this run's omp call too.
// Only records delegatedRuns accepts count, so a record the skill wrote itself
// neither hides its changes to the guarded paths nor folds a cron entry in.
func (g *runGuard) childRuns() []*ledger.Record {
	if !g.delegates || g.store == nil {
		return nil
	}
	runs, _ := delegatedRuns(g.cfg, g.store, g.root)
	out := make([]*ledger.Record, 0, len(runs))
	for _, r := range runs {
		out = append(out, r.Record)
	}
	return out
}

func (g *runGuard) close() {
	if g == nil {
		return
	}
	g.anchors.Close()
	for _, p := range []*scope.Pin{g.git, g.omp, g.exec, g.counters} {
		p.Close()
	}
	g.anchors, g.git, g.omp, g.exec, g.counters = nil, nil, nil, nil, nil
}

// prepareOutputDir makes output/<skill> a real directory and removes any
// symlink (or other non-file) at a name the engine writes there this run:
// latest.md and every <runID>* result, variant and score file. A skill can
// write its own output dir, so it could plant a link there for the engine's
// write to follow out of the dir after the scope check. Each removed path is
// returned as a "symlink:<path>" scope violation.
func prepareOutputDir(workspace, skillName, runID string) ([]string, error) {
	rel := filepath.Join("output", skillName)
	replaced, err := scope.EnsureDir(workspace, rel)
	var viol []string
	for _, p := range replaced {
		viol = append(viol, "symlink:"+p)
	}
	if err != nil {
		return viol, err
	}
	entries, err := os.ReadDir(filepath.Join(workspace, rel))
	if err != nil {
		return viol, err
	}
	for _, e := range entries {
		name := e.Name()
		if e.Type().IsRegular() || e.IsDir() || (name != "latest.md" && !strings.HasPrefix(name, runID)) {
			continue
		}
		if err := os.Remove(filepath.Join(workspace, rel, name)); err != nil {
			return viol, err
		}
		viol = append(viol, "symlink:"+filepath.ToSlash(filepath.Join(rel, name)))
	}
	return viol, nil
}

// writeOutputFile writes name directly inside a skill's output dir (an
// absolute path, already prepared) without following a link at name. A link
// that appeared there since prepareOutputDir is removed, never written
// through.
func writeOutputFile(outDir, name string, data []byte) error {
	_, err := scope.WriteFileNoFollow(outDir, name, data)
	return err
}

// staleBannerSentinel heads a latest.md the engine marked stale after a failed
// run. It is an HTML comment so a second consecutive failure can detect it and
// not stack a second banner, and so it stays unobtrusive when the file renders.
const staleBannerSentinel = "<!-- aeon-stale -->"

// staleLatest annotates the prior good latest.md of a run that stopped before it
// produced output (a failure, an interrupt, or a provider-limit stop). The
// previous bytes are kept below the banner so the last good result is not lost,
// but the banner stops anything that reads output/<skill>/latest.md as the
// current status from mistaking that earlier result for this run's (a failed
// scan must not read as a clean one). A file the marker already heads is left
// unchanged, so repeated stops neither stack banners nor churn the published
// file. The banner therefore names the first run that did not finish, in
// neutral wording that stays true while later runs keep stopping, whatever
// kind of stop each one is.
func staleLatest(prior []byte, skillName, runID string, failedAt time.Time) []byte {
	if bytes.HasPrefix(prior, []byte(staleBannerSentinel)) {
		return prior
	}
	banner := fmt.Sprintf("%s\n> stale result: a %s run did not finish since this result was written (first: %s at %s). what follows is an earlier run's result, kept for reference; do not read it as the current status. run `aeon trace %s` for why it stopped.\n\n",
		staleBannerSentinel, skillName, runID, failedAt.UTC().Format(time.RFC3339), runID)
	return append([]byte(banner), prior...)
}

// gitRefs is what a skill's own git commands can move: HEAD (the branch it
// names, or the commit when detached) and every local branch and tag. The
// engine commits named paths only, but it publishes HEAD, so a commit the
// skill made itself (git add -f .aeon/daemon.env && git commit) would
// reach origin with no scope check at all.
type gitRefs struct {
	head string            // symbolic ref of HEAD, "" when detached
	sha  string            // the commit HEAD resolves to
	refs map[string]string // refs/heads/*, refs/tags/* and refs/remotes/* to their objects
	// syms are the symbolic refs among them (refs/remotes/origin/HEAD, which
	// git 2.48+ creates on a plain fetch) to the ref each names. They are kept
	// out of refs and put back as symbolic refs: a symref restored as a plain
	// ref, or deleted without --no-deref, would write through to its target.
	syms map[string]string
	// index is the index as a tree ("" when it cannot be written, e.g. mid
	// merge) and staged the paths it stages, so what the operator had staged
	// stays staged and only the skill's staging is dropped.
	index  string
	staged map[string]bool
}

// readRefs reads ws's refs. ok is false outside a repository or before its
// first commit, where there is nothing to publish.
func readRefs(ws string) (gitRefs, bool) {
	sha, err := guardGit(ws, "rev-parse", "-q", "--verify", "HEAD^{commit}")
	if err != nil || sha == "" {
		return gitRefs{}, false
	}
	head, _ := guardGit(ws, "symbolic-ref", "-q", "HEAD")
	raw, err := guardGit(ws, "for-each-ref", "--format=%(refname) %(objectname) %(symref)", "refs/heads", "refs/tags", "refs/remotes")
	if err != nil {
		return gitRefs{}, false
	}
	r := gitRefs{head: head, sha: sha, refs: map[string]string{}, syms: map[string]string{}, staged: stagedPaths(ws)}
	for _, line := range strings.Split(raw, "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) == 3:
			r.syms[f[0]] = f[2]
		case len(f) == 2:
			r.refs[f[0]] = f[1]
		}
	}
	r.index, _ = guardGit(ws, "write-tree")
	return r, true
}

func stagedPaths(ws string) map[string]bool {
	out := map[string]bool{}
	raw, _ := guardGit(ws, "diff", "--cached", "--name-only", "--no-renames", "-z")
	for _, f := range strings.Split(raw, "\x00") {
		if f != "" {
			out[f] = true
		}
	}
	return out
}

func (a gitRefs) equal(b gitRefs) bool {
	return a.head == b.head && a.sha == b.sha && sameRefs(a.refs, b.refs) && sameRefs(a.syms, b.syms)
}

func sameRefs(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// restoreRefs puts HEAD, the branches and the tags back as pinned and returns
// what it undid. The skill's files stay in the working tree (a mixed reset),
// so the run's scope check and guard judge them like any other write. The one
// move it keeps is the current branch fast-forwarding by commits that only a
// delegated child of this run could have made: every file they touch is in a
// fresh child's publish set, none is a self-modification or a path scope
// skips. Whatever the skill staged without committing is unstaged either way.
func (g *runGuard) restoreRefs(fresh []*ledger.Record) ([]string, error) {
	now, ok := readRefs(g.workspace)
	if ok && now.equal(g.refs) {
		return nil, g.unstage(now)
	}
	if ok && len(fresh) > 0 && g.childMoves(now, fresh) {
		return nil, g.unstage(now)
	}
	var undone []string
	var errs []error
	if !ok || now.head != g.refs.head {
		undone = append(undone, ".git/HEAD")
		if g.refs.head != "" {
			_, err := guardGit(g.workspace, "symbolic-ref", "HEAD", g.refs.head)
			errs = append(errs, err)
		} else {
			_, err := guardGit(g.workspace, "update-ref", "--no-deref", "HEAD", g.refs.sha)
			errs = append(errs, err)
		}
	}
	// Every delete and update is --no-deref: a symbolic ref the skill left (or
	// re-pointed) is changed itself, never the branch it names.
	for name := range now.refs {
		if _, kept := g.refs.refs[name]; !kept {
			undone = append(undone, ".git/"+name)
			_, err := guardGit(g.workspace, "update-ref", "--no-deref", "-d", name)
			errs = append(errs, err)
		}
	}
	for name := range now.syms {
		if _, kept := g.refs.syms[name]; !kept {
			undone = append(undone, ".git/"+name)
			_, err := guardGit(g.workspace, "update-ref", "--no-deref", "-d", name)
			errs = append(errs, err)
		}
	}
	for name, obj := range g.refs.refs {
		if cur, ok := now.refs[name]; !ok || cur != obj {
			undone = append(undone, ".git/"+name)
			_, err := guardGit(g.workspace, "update-ref", "--no-deref", name, obj)
			errs = append(errs, err)
		}
	}
	for name, target := range g.refs.syms {
		if cur, ok := now.syms[name]; !ok || cur != target {
			undone = append(undone, ".git/"+name)
			_, err := guardGit(g.workspace, "symbolic-ref", name, target)
			errs = append(errs, err)
		}
	}
	if g.refs.head == "" && ok && now.sha != g.refs.sha && !slices.Contains(undone, ".git/HEAD") {
		undone = append(undone, ".git/HEAD")
	}
	_, err := guardGit(g.workspace, "reset", "-q", "--mixed", g.refs.sha)
	errs = append(errs, err)
	if g.refs.index != "" {
		_, err := guardGit(g.workspace, "read-tree", g.refs.index)
		errs = append(errs, err)
	}
	slices.Sort(undone)
	return slices.Compact(undone), errors.Join(errs...)
}

// childMoves reports whether the only change from the pinned refs is the
// current branch fast-forwarding by commits a fresh child run could have made.
// No child moves a remote-tracking ref: one a skill starts may not push
// (mayPushRun), and the engine pulls before a run, under the run lock.
func (g *runGuard) childMoves(now gitRefs, fresh []*ledger.Record) bool {
	if g.childPaths == nil || now.head == "" || now.head != g.refs.head || !sameRefs(now.syms, g.refs.syms) {
		return false
	}
	for name, obj := range now.refs {
		if name != now.head && g.refs.refs[name] != obj {
			return false
		}
	}
	for name := range g.refs.refs {
		if _, ok := now.refs[name]; !ok {
			return false
		}
	}
	if _, err := guardGit(g.workspace, "merge-base", "--is-ancestor", g.refs.sha, now.sha); err != nil {
		return false
	}
	raw, err := guardGit(g.workspace, "diff", "--name-only", "--no-renames", "-z", g.refs.sha, now.sha)
	if err != nil {
		return false
	}
	var allow []string
	for _, c := range fresh {
		allow = append(allow, g.childPaths(c)...)
	}
	for _, f := range strings.Split(raw, "\x00") {
		if f == "" {
			continue
		}
		if scope.IsMutation(f) || engineRoot(f) || !scope.Covers(f, allow) {
			return false
		}
	}
	return true
}

// engineRoot reports whether f sits under a path no run may commit: git's
// own dir, the engine's state and source, omp's, the launcher, and CI.
func engineRoot(f string) bool {
	switch strings.SplitN(f, "/", 2)[0] {
	case ".git", ".aeon", ".aeon-src", ".omp", ".github", "aeon", "aeon.exe":
		return true
	}
	return false
}

// unstage drops what the skill staged without committing (git add -f of a
// path scope never publishes), so nothing rides along with a later engine
// commit or blocks its pull. What was staged when the run was pinned (the
// operator's own work) stays staged.
func (g *runGuard) unstage(now gitRefs) error {
	var drop []string
	for f := range now.staged {
		if !g.refs.staged[f] {
			drop = append(drop, f)
		}
	}
	if len(drop) == 0 {
		return nil
	}
	slices.Sort(drop)
	_, err := guardGit(g.workspace, append([]string{"reset", "-q", "--"}, drop...)...)
	return err
}

// guardGit runs git in ws with the hook, fsmonitor and maintenance settings
// off, as the engine's other git calls do.
func guardGit(ws string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := gitsafe.Command(ctx, args...)
	cmd.Dir = ws
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}
