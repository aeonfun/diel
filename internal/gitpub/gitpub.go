package gitpub

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mattn/go-isatty"

	"github.com/aeonfun/aeon-next/internal/gitsafe"
)

// Publisher commits a run's own paths. Git's Commit is path-scoped (it is
// CommitPaths), so nothing else staged in the checkout is swept in.
type Publisher interface {
	Commit(workspace string, paths []string, message string) (committed bool, err error)
}

// PathCommitter commits exactly the given paths and nothing else (Git's
// CommitPaths), for an operator-facing action in a checkout the operator also
// works in, so a file the operator staged by hand is never swept into it.
type PathCommitter interface {
	CommitPaths(workspace string, paths []string, message string) (committed bool, err error)
}

type Pusher interface {
	Push(workspace string) error
}

// ConflictResolver is invoked mid-rebase, during a push, with the workspace-
// relative paths that came back unmerged from a pull --rebase. It should resolve
// them in the working tree (e.g. regenerate the derived rollups from the ledger)
// and return nil to let the push continue the rebase, or an error to decline -
// which aborts the rebase so no half-merged tree is pushed. A nil resolver keeps
// the historical behavior: any conflict aborts.
type ConflictResolver func(workspace string, conflicted []string) error

// ResolvingPusher is the optional richer form of Pusher: a push that can hand a
// rebase conflict to a resolver. Git implements it; callers that want the
// self-healing sync type-assert to it and pass their resolver.
type ResolvingPusher interface {
	PushResolving(workspace string, resolve ConflictResolver) error
}

type Puller interface {
	Pull(workspace string) error
}

// ResolvingPuller is the optional richer form of Puller: a pull that hands a
// rebase conflict to a resolver instead of aborting on it.
type ResolvingPuller interface {
	PullResolving(workspace string, resolve ConflictResolver) error
}

// Header reports the current commit of a workspace, so a run can record the
// snapshot it published and be rewound to it later (J3).
type Header interface {
	HeadSHA(workspace string) (string, error)
}

// BranchHeader reports the commit a local branch points at. Propose builds its
// proposal branch in the workspace repository and pushes that commit, so the
// caller reads the branch head right after Propose to pin the approval's merge
// to exactly the commit that went up for review.
type BranchHeader interface {
	BranchSHA(workspace, branch string) (string, error)
}

type Proposal struct {
	Branch string
	Title  string
	Body   string
	Paths  []string
	// Draft opens the pull request as a draft (an update with conflicts the
	// operator still has to settle).
	Draft bool
}

type Proposer interface {
	Propose(workspace string, p Proposal) (url string, err error)
}

type Git struct{}

// Commit publishes the given paths, and only them, as one commit: it is
// CommitPaths. A run publishes from the same checkout the operator works in,
// and committing the whole index (the old `git add <paths>` then a bare `git
// commit`) swept whatever the operator had staged by hand into the run's
// commit, which the run then pushed. Every caller names its own path list, so
// nothing relied on the sweep.
func (g Git) Commit(workspace string, paths []string, message string) (bool, error) {
	return g.CommitPaths(workspace, paths, message)
}

// CommitPaths commits the given paths and nothing else, for a run's publication
// or an operator action (a pack install or remove) in a checkout the operator
// also works in. It runs `git commit -- <paths>` rather than committing the
// whole index, which leaves other staged changes staged and out of the commit.
// Paths git ignores are dropped (`git add` fails hard on an explicitly named
// ignored path, e.g. a /.scan/ throwaway clone). A path gone from disk has its
// deletion staged (git rm --cached), so a removal commits in one call. When
// the commit fails the paths are unstaged again (git reset), leaving nothing
// half-staged. It reports false with no error outside a git repo or when the
// paths hold no change.
func (Git) CommitPaths(workspace string, paths []string, message string) (bool, error) {
	if ok, err := checkRepo(workspace, false); !ok {
		return false, err
	}
	var present, gone []string
	for _, p := range paths {
		rel := p
		if filepath.IsAbs(p) {
			r, err := filepath.Rel(workspace, p)
			if err != nil {
				continue
			}
			rel = r
		}
		if _, err := os.Stat(filepath.Join(workspace, rel)); err == nil {
			present = append(present, rel)
		} else {
			gone = append(gone, rel)
		}
	}
	if len(present) > 0 {
		present = filterIgnored(workspace, present)
	}
	scope := append(append([]string{}, present...), gone...)
	if len(scope) == 0 {
		return false, nil
	}
	unstage := func() { _ = run(workspace, append([]string{"reset", "-q", "--"}, scope...)...) }
	if len(present) > 0 {
		if err := run(workspace, append([]string{"add", "--"}, present...)...); err != nil {
			unstage()
			return false, err
		}
	}
	if len(gone) > 0 {
		if err := run(workspace, append([]string{"rm", "-r", "-q", "--cached", "--ignore-unmatch", "--"}, gone...)...); err != nil {
			unstage()
			return false, err
		}
	}
	// The staged files under scope, relative to the workspace (which may sit
	// below the repo root), NUL-separated so no name is quoted. --no-renames
	// keeps a deletion listed under its own name: a removed file whose bytes
	// match a new one (a promoted variant) otherwise shows only as the new
	// name, and the deletion is left out of the commit.
	raw, err := output(workspace, append([]string{"diff", "--cached", "--name-only", "--no-renames", "--relative", "-z", "--"}, scope...)...)
	if err != nil {
		unstage()
		return false, err
	}
	var changed []string
	for _, f := range strings.Split(raw, "\x00") {
		if f != "" {
			changed = append(changed, f)
		}
	}
	if len(changed) == 0 {
		return false, nil
	}
	// Name the caller's own paths rather than every changed file, so a first
	// publish of a large output or memory directory cannot overflow the
	// argument list. Only a path covering a change is named: git refuses a
	// pathspec that matches nothing it knows.
	if err := run(workspace, append([]string{"commit", "-q", "-m", message, "--"}, coveringPaths(scope, changed)...)...); err != nil {
		unstage()
		return false, err
	}
	return true, nil
}

// coveringPaths returns the scope entries that are, or are a directory
// holding, at least one of the changed files (both workspace-relative).
func coveringPaths(scope, changed []string) []string {
	var keep []string
	for _, p := range scope {
		dir := filepath.ToSlash(filepath.Clean(p))
		for _, f := range changed {
			if dir == "." || f == dir || strings.HasPrefix(f, dir+"/") {
				keep = append(keep, p)
				break
			}
		}
	}
	return keep
}

func (Git) HeadSHA(workspace string) (string, error) {
	if ok, err := checkRepo(workspace, false); !ok {
		return "", err
	}
	return out(workspace, "rev-parse", "HEAD")
}

// BranchSHA returns the commit the local branch refs/heads/<branch> points at.
func (Git) BranchSHA(workspace, branch string) (string, error) {
	if strings.TrimSpace(branch) == "" {
		return "", fmt.Errorf("empty branch")
	}
	if ok, err := checkRepo(workspace, false); !ok {
		if err != nil {
			return "", err
		}
		return "", fmt.Errorf("not a git repo")
	}
	return out(workspace, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch+"^{commit}")
}

func (g Git) Pull(workspace string) error { return g.PullResolving(workspace, nil) }

// PullResolving is Pull with an optional resolver for rebase conflicts, the
// pull-only half of PushResolving: it rebases the local commits onto origin,
// hands any conflict to resolve and never pushes. With a nil resolver, or one
// that declines, the rebase is aborted and the local commits are kept.
func (Git) PullResolving(workspace string, resolve ConflictResolver) error {
	if ok, err := checkRepo(workspace, true); !ok {
		return err
	}
	unlock, err := acquirePublishLock(workspace)
	if err != nil {
		return err
	}
	defer unlock()
	branch, err := out(workspace, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return err
	}
	before := snapshotPrePull(workspace)
	perr := run(workspace, "pull", "--rebase", "--autostash", "origin", branch)
	if perr == nil {
		return undoAutostashConflict(workspace, before)
	}
	if !rebaseInProgress(workspace) {
		return perr
	}
	// A conflicting rebase (both sides edited the same line) would stay
	// mid-rebase with conflict markers and wedge every later git call on this
	// checkout. Resolve it when a resolver can; otherwise abort, as
	// PushResolving does: the tree goes back to the local commit, which the next
	// push retries against the new remote tip.
	conflicted, _ := unmergedPaths(workspace)
	if settleRebase(workspace, resolve) {
		// The autostash is re-applied once the rebase ends, and can conflict
		// there too.
		return undoAutostashConflict(workspace, before)
	}
	if aerr := run(workspace, "rebase", "--abort"); aerr != nil {
		return fmt.Errorf("pull left a rebase in progress and could not abort it: %w", errors.Join(perr, aerr))
	}
	return fmt.Errorf("pull conflicted on %s; rebase aborted, local commits kept: %w", strings.Join(conflicted, ", "), perr)
}

// rebaseInProgress reports whether the checkout is stopped mid-rebase, i.e.
// git left its rebase-merge or rebase-apply state directory behind.
func rebaseInProgress(workspace string) bool {
	for _, d := range []string{"rebase-merge", "rebase-apply"} {
		p, err := out(workspace, "rev-parse", "--git-path", d)
		if err != nil {
			continue
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(workspace, p)
		}
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

// prePull is what a pull --rebase --autostash must give back when git cannot
// re-apply the autostash: the commit HEAD was on and the stash list.
type prePull struct {
	head    string   // "" when HEAD could not be read
	stashes []string // stash commit ids, newest first; nil when unreadable
	ok      bool     // the stash list was read
}

func snapshotPrePull(workspace string) prePull {
	head, _ := out(workspace, "rev-parse", "-q", "--verify", "HEAD")
	stashes, err := stashIDs(workspace)
	return prePull{head: head, stashes: stashes, ok: err == nil}
}

func stashIDs(workspace string) ([]string, error) {
	return outLines(workspace, "stash", "list", "--format=%H")
}

// undoAutostashConflict checks a pull --rebase --autostash that git reported
// as done (#514). When the stashed uncommitted edits cannot be re-applied on
// the new tip, git still exits 0: it leaves the files unmerged with conflict
// markers and keeps the edits in stash@{0}, and no rebase is in progress, so
// no resolver ever sees it. Publishing then would push the markers. Here the
// checkout goes back to exactly where it was before the pull (HEAD, the edits,
// what was staged) and an error names the files, so the caller neither runs
// nor pushes on top of it. The autostash is popped only when it is the one
// entry this pull added on top of the stash list, so an operator's own stash
// is never touched.
func undoAutostashConflict(workspace string, before prePull) error {
	if rebaseInProgress(workspace) {
		return nil
	}
	conflicted, err := unmergedPaths(workspace)
	if err != nil {
		return fmt.Errorf("pull: check for unmerged paths: %w", err)
	}
	if len(conflicted) == 0 {
		return nil
	}
	files := strings.Join(conflicted, ", ")
	stuck := func(why string) error {
		return fmt.Errorf("uncommitted edits to %s conflict with origin and the pull left conflict markers there (%s); git kept the edits in its stash (git stash list): resolve the files by hand, then pull", files, why)
	}
	after, lerr := stashIDs(workspace)
	if before.head == "" || !before.ok || lerr != nil || !addedOneOnTop(before.stashes, after) {
		return stuck("could not tell the autostash apart")
	}
	if msg, _ := out(workspace, "stash", "list", "-1", "--format=%gs"); !strings.HasSuffix(msg, "autostash") {
		return stuck("the newest stash is not git's autostash")
	}
	if err := run(workspace, "reset", "-q", "--hard", before.head); err != nil {
		return stuck("could not reset: " + err.Error())
	}
	// --index brings back what was staged too; the stash was made on this
	// very commit, so it applies cleanly, and the plain pop is only a fallback.
	if err := run(workspace, "stash", "pop", "-q", "--index"); err != nil {
		if err := run(workspace, "stash", "pop", "-q"); err != nil {
			return fmt.Errorf("uncommitted edits to %s conflict with origin; the checkout is back on %s but the edits are still in stash@{0} (git stash pop restores them): %w", files, before.head, err)
		}
	}
	return fmt.Errorf("uncommitted edits to %s conflict with origin; commit or stash them, then pull (nothing was pulled, the edits are kept as they were)", files)
}

// addedOneOnTop reports whether after is before with exactly one new entry on
// top: the autostash git just stored.
func addedOneOnTop(before, after []string) bool {
	if len(after) != len(before)+1 {
		return false
	}
	for i, id := range before {
		if after[i+1] != id {
			return false
		}
	}
	return true
}

// Push publishes the workspace with no conflict resolver: any rebase conflict
// aborts and the push is retried, matching the historical behavior.
func (g Git) Push(workspace string) error { return g.PushResolving(workspace, nil) }

// PushResolving is Push with an optional resolver for rebase conflicts. When a
// pull --rebase comes back conflicted and a resolver is set, the unmerged paths
// are handed to it; if it resolves them (returns nil) the rebase is staged and
// continued, otherwise the rebase is aborted so a half-merged tree is never
// pushed. This is what lets a bidirectional sync converge on the derived rollup
// files (cron-state, ranking, daily log) that both a local and an Actions run
// rewrite - see internal/statesync.
func (Git) PushResolving(workspace string, resolve ConflictResolver) error {
	if ok, err := checkRepo(workspace, true); !ok {
		return err
	}
	unlock, err := acquirePublishLock(workspace)
	if err != nil {
		return err
	}
	defer unlock()
	branch, err := out(workspace, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return err
	}
	var last error
	for i := 1; i <= 5; i++ {
		var pullErr error
		before := snapshotPrePull(workspace)
		perr := run(workspace, "pull", "--rebase", "--autostash", "origin", branch)
		resolved := false
		if perr != nil {
			// A conflicting rebase (e.g. two checkouts publishing the same base both
			// edited memory/cron-state.json - finding 15) leaves the checkout mid-
			// rebase with conflict markers. When a resolver can regenerate the
			// conflicted derived files from the immutable ledger, resolve and
			// continue; otherwise abort so the working tree stays clean and the local
			// commit is preserved, rather than wedging the checkout for every later
			// run. `--abort` is a no-op error (ignored) when no rebase is in progress
			// (a non-conflict pull failure, e.g. network).
			resolved = rebaseInProgress(workspace) && settleRebase(workspace, resolve)
			if !resolved {
				_ = run(workspace, "rebase", "--abort")
				pullErr = perr
			}
			// A remote that does not answer within gitTimeout will not answer on
			// the next attempt either; retrying only holds the workspace longer.
			if errors.Is(perr, errTimedOut) {
				return perr
			}
		}
		// A pull that landed (or a rebase the resolver settled) can still have
		// failed to re-apply the autostash: the checkout is restored and nothing
		// is pushed, so the publish stays pending instead of carrying markers.
		// Retrying would only meet the same edits again.
		if perr == nil || resolved {
			if err := undoAutostashConflict(workspace, before); err != nil {
				return err
			}
		}
		if err := run(workspace, "push", "origin", branch); err == nil {
			return nil
		} else {
			// A push rejected as non-fast-forward is usually the symptom of the
			// pull that failed first; keep both so the cause is not lost.
			last = errors.Join(pullErr, err)
			if errors.Is(err, errTimedOut) {
				return last
			}
		}
		time.Sleep(time.Duration(i) * pushRetryDelay)
	}
	if last == nil {
		last = fmt.Errorf("push failed")
	}
	return last
}

// PushHead pushes the current branch to origin as a plain fast-forward,
// without pulling or rebasing first, so it fails whenever origin moved since
// the last pull. The outbound dispatcher claims a send with it: only the
// checkout whose claim lands first may send.
func (Git) PushHead(workspace string) error {
	ok, err := checkRepo(workspace, true)
	if !ok {
		if err == nil {
			err = errors.New("no git checkout with an origin to push to")
		}
		return err
	}
	unlock, err := acquirePublishLock(workspace)
	if err != nil {
		return err
	}
	defer unlock()
	branch, err := out(workspace, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return err
	}
	return run(workspace, "push", "origin", branch)
}

// UndoHeadCommit moves the branch back over its last commit and unstages
// paths, leaving the working tree as it is for the caller to restore. It
// undoes a claim commit whose push was refused.
func (Git) UndoHeadCommit(workspace string, paths []string) error {
	if err := run(workspace, "reset", "-q", "--soft", "HEAD~1"); err != nil {
		return err
	}
	return run(workspace, append([]string{"reset", "-q", "HEAD", "--"}, paths...)...)
}

// HistoryHas reports whether any commit on HEAD's history (merges' other
// parents included) added or removed needle in the workspace-relative path
// (git log -S). The outbound
// dispatcher asks it whether an approval was already used for a send, which
// a later commit that rewrote the file cannot hide.
func (Git) HistoryHas(workspace, path, needle string) (bool, error) {
	if ok, err := checkRepo(workspace, false); !ok {
		if err == nil {
			err = errors.New("not a git checkout")
		}
		return false, err
	}
	// --full-history: without it a merge whose tree matches one parent
	// hides the other parent's commits from a path-limited log.
	s, err := out(workspace, "log", "--full-history", "--format=%H", "-S"+needle, "--", path)
	return strings.TrimSpace(s) != "", err
}

// SubjectsSince lists the subjects, starting with prefix, of every commit on
// HEAD's history (merges' other parents included) committed since t.
// Outside a git checkout, or before its first commit, there is no history:
// nil, nil.
func (Git) SubjectsSince(workspace string, t time.Time, prefix string) ([]string, error) {
	if ok, err := checkRepo(workspace, false); !ok || err != nil {
		return nil, err
	}
	if err := run(workspace, "rev-parse", "-q", "--verify", "HEAD"); err != nil {
		if errors.Is(err, errTimedOut) {
			return nil, err
		}
		return nil, nil
	}
	// The dates are filtered here, not with --since, which stops the walk
	// at the first older commit: a pushed commit with an old date on top
	// would hide everything under it.
	lines, err := outLines(workspace, "log", "--full-history", "--format=%ct %s")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range lines {
		ts, subj, ok := strings.Cut(l, " ")
		sec, err := strconv.ParseInt(ts, 10, 64)
		if ok && err == nil && sec >= t.Unix() && strings.HasPrefix(subj, prefix) {
			out = append(out, subj)
		}
	}
	return out, nil
}

// unmergedPaths lists the workspace-relative paths left unmerged by a conflicted
// rebase (git's "U" diff filter), so a resolver can decide whether it can handle
// them.
func unmergedPaths(workspace string) ([]string, error) {
	o, err := out(workspace, "diff", "--name-only", "--diff-filter=U")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, ln := range strings.Split(o, "\n") {
		if s := strings.TrimSpace(ln); s != "" {
			paths = append(paths, s)
		}
	}
	return paths, nil
}

func acquirePublishLock(workspace string) (func(), error) {
	dir := filepath.Join(workspace, ".aeon")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "publish.lock")
	st, err := os.Stat(path)
	if err == nil {
		if time.Since(st.ModTime()) > 10*time.Minute {
			_ = os.RemoveAll(path)
		}
	}
	for i := 0; i < 25; i++ {
		if err := os.Mkdir(path, 0o700); err == nil {
			return func() { _ = os.RemoveAll(path) }, nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return nil, fmt.Errorf("publish lock busy")
}

// OriginURL returns the workspace's origin remote URL as configured, or "" when
// there is none.
func OriginURL(workspace string) string {
	u, err := out(workspace, "remote", "get-url", "origin")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(u)
}

// IsGitHubRemote reports whether a git remote URL points at GitHub, in URL
// form (https://, ssh://, with or without userinfo or port) or scp form
// (git@github.com:owner/repo). GitHub's hosts are github.com, www.github.com,
// ssh.github.com (ssh over port 443) and a GitHub Enterprise Cloud tenant
// under ghe.com. An ssh remote whose host is none of those may be an alias in
// ~/.ssh/config (Host gh-work, HostName github.com): it is resolved once per
// process with `ssh -G`, bounded by sshResolveTimeout. A self-hosted GitHub
// Enterprise Server cannot be told from any other host, so it reads as not
// GitHub. A local path, even a two-segment one like /srv/repo, is never
// GitHub. An alias ssh did not answer for reads as not GitHub; a caller that
// must tell that apart uses GitHubRemoteKnown.
func IsGitHubRemote(u string) bool {
	github, _ := GitHubRemoteKnown(u)
	return github
}

// GitHubRemoteKnown is IsGitHubRemote with whether the answer is known. It is
// unknown only for an ssh alias whose `ssh -G` was killed at
// sshResolveTimeout (or by a signal), since a slow ssh says nothing about
// where the alias points. No ssh on PATH, an ssh that exits non-zero, or a
// name ssh would not be asked about is a known "not GitHub".
func GitHubRemoteKnown(u string) (github, known bool) {
	host, overSSH := remoteHost(u)
	if host == "" {
		return false, true
	}
	if gitHubHost(host) {
		return true, true
	}
	if !overSSH {
		return false, true
	}
	h, known := sshHostname(host)
	return known && gitHubHost(h), known
}

// RemoteHost is the host a git remote URL names, or "" for a local path.
func RemoteHost(u string) string {
	host, _ := remoteHost(u)
	return host
}

// remoteHost splits a git remote URL into its host and whether git reaches
// it over ssh. Like git, it reads a colon after a slash as part of a local
// path, not the scp form's host separator.
func remoteHost(u string) (host string, overSSH bool) {
	u = strings.TrimSpace(u)
	if scheme, rest, ok := strings.Cut(u, "://"); ok {
		switch strings.ToLower(scheme) {
		case "ssh", "git+ssh", "ssh+git":
			overSSH = true
		}
		u = rest
		if i := strings.Index(u, "/"); i >= 0 {
			u = u[:i]
		}
		if i := strings.LastIndex(u, "@"); i >= 0 {
			u = u[i+1:]
		}
		if i := strings.Index(u, ":"); i >= 0 {
			u = u[:i]
		}
		return u, overSSH && u != ""
	}
	i := strings.Index(u, ":")
	if i <= 0 || strings.Contains(u[:i], "/") {
		return "", false
	}
	u = u[:i]
	if j := strings.LastIndex(u, "@"); j >= 0 {
		u = u[j+1:]
	}
	return u, u != ""
}

// gitHubHost reports whether host is one of GitHub's own.
func gitHubHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	switch host {
	case "github.com", "www.github.com", "ssh.github.com":
		return true
	}
	return strings.HasSuffix(host, ".ghe.com") && len(host) > len(".ghe.com")
}

// sshResolveTimeout bounds one `ssh -G`. It only reads ssh's config, so it
// usually answers in milliseconds; the bound is for a Match exec that never
// returns. It is generous because a slow answer is not a "no": an alias that
// runs past it reads as unknown, not as "not GitHub" (#555).
var sshResolveTimeout = 10 * time.Second

// sshAnswer is one alias's `ssh -G` outcome: the HostName ssh connects to, and
// whether ssh answered at all.
type sshAnswer struct {
	host  string
	known bool
}

var (
	sshHostMu    sync.Mutex
	sshHostCache = map[string]sshAnswer{}
)

// SetSSHResolveTimeout sets the bound on one `ssh -G` and empties the alias
// cache, for tests that put a fake ssh on PATH; restore puts the bound back
// and empties the cache again.
func SetSSHResolveTimeout(d time.Duration) (restore func()) {
	sshHostMu.Lock()
	old := sshResolveTimeout
	sshResolveTimeout, sshHostCache = d, map[string]sshAnswer{}
	sshHostMu.Unlock()
	return func() {
		sshHostMu.Lock()
		sshResolveTimeout, sshHostCache = old, map[string]sshAnswer{}
		sshHostMu.Unlock()
	}
}

// sshAliasRe is what an ssh config Host alias may look like here; anything
// else (a leading "-" ssh would read as a flag, an IPv6 literal) is not
// resolved.
var sshAliasRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)

// sshHostname is the HostName ssh connects to for alias, per the operator's
// ssh config, or "" when ssh is missing, fails or runs past
// sshResolveTimeout. known is false only for the last: ssh was killed before
// it answered. The answer is cached for the process, unknown and failures
// too, so a slow ssh costs one bounded wait, not one per call, and every
// caller in one process (several Owner calls in one tick) agrees.
func sshHostname(alias string) (host string, known bool) {
	if !sshAliasRe.MatchString(alias) {
		return "", true
	}
	sshHostMu.Lock()
	defer sshHostMu.Unlock()
	if a, ok := sshHostCache[alias]; ok {
		return a.host, a.known
	}
	host, known = resolveSSHHost(alias)
	sshHostCache[alias] = sshAnswer{host, known}
	return host, known
}

func resolveSSHHost(alias string) (host string, known bool) {
	bin, err := exec.LookPath("ssh")
	if err != nil {
		return "", true
	}
	ctx, cancel := context.WithTimeout(context.Background(), sshResolveTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-G", "--", alias)
	boundProcessGroup(cmd)
	cmd.WaitDelay = time.Second
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		// Killed at the bound, by a signal, or its output cut off when a child
		// held the pipe: ssh never said where the alias points.
		var ee *exec.ExitError
		if ctx.Err() != nil || errors.Is(err, exec.ErrWaitDelay) || (errors.As(err, &ee) && !ee.Exited()) {
			return "", false
		}
		return "", true
	}
	for _, line := range strings.Split(stdout.String(), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), " "); ok && strings.EqualFold(k, "hostname") {
			return strings.TrimSpace(v), true
		}
	}
	return "", true
}

func OriginRepo(workspace string) string {
	u := OriginURL(workspace)
	u = strings.TrimSuffix(u, ".git")
	if i := strings.LastIndex(u, "github.com"); i >= 0 {
		u = u[i+len("github.com"):]
		u = strings.TrimPrefix(u, ":")
		u = strings.TrimPrefix(u, "/")
	}
	return strings.TrimPrefix(u, "/")
}

var repoSlugRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// WebBranch returns the github.com page of the workspace's origin repository
// and the branch a publish pushes to (the checked-out one, else the Actions
// ref), so a message can link a file it names. Both are "" when origin is not
// a github.com repository or no branch is known.
func WebBranch(workspace string) (repoURL, branch string) {
	u := OriginURL(workspace)
	slug := OriginRepo(workspace)
	if !repoSlugRe.MatchString(slug) || !IsGitHubRemote(u) {
		return "", ""
	}
	branch, err := out(workspace, "symbolic-ref", "--short", "-q", "HEAD")
	if err != nil || branch == "" {
		ref := os.Getenv("GITHUB_REF")
		if !strings.HasPrefix(ref, "refs/heads/") {
			return "", ""
		}
		branch = strings.TrimPrefix(ref, "refs/heads/")
	}
	return "https://github.com/" + slug, branch
}

// Tracked reports whether git tracks the path (a file, or a directory with a
// tracked file under it) in the workspace.
func Tracked(workspace, path string) bool {
	_, err := out(workspace, "ls-files", "--error-unmatch", "--", path)
	return err == nil
}

func (Git) Propose(workspace string, p Proposal) (string, error) {
	if ok, err := checkRepo(workspace, false); !ok {
		if err != nil {
			return "", err
		}
		return "", fmt.Errorf("not a git repo")
	}
	if strings.TrimSpace(p.Branch) == "" {
		return "", fmt.Errorf("empty branch")
	}
	orig, err := out(workspace, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", err
	}
	if err := refuseDirty(workspace, p.Paths); err != nil {
		return "", err
	}
	_ = run(workspace, "worktree", "prune")
	wt, err := os.MkdirTemp("", "aeon-wt-")
	if err != nil {
		return "", err
	}
	if err := os.Remove(wt); err != nil {
		return "", err
	}
	if err := run(workspace, "worktree", "add", "-B", p.Branch, wt, "HEAD"); err != nil {
		return "", err
	}
	defer func() {
		_ = run(workspace, "worktree", "remove", "--force", wt)
		_ = os.RemoveAll(wt)
		_ = run(workspace, "worktree", "prune")
	}()
	if err := copyPaths(workspace, wt, p.Paths); err != nil {
		return "", err
	}
	committed, err := Git{}.Commit(wt, p.Paths, firstLine(p.Title))
	if err != nil {
		return "", err
	}
	if !committed {
		return "", nil
	}
	url := "local:" + p.Branch
	// A timed-out origin check must fail the proposal, not read as "no origin"
	// and report a local branch as if nothing needed pushing.
	remote, err := checkRepo(workspace, true)
	if err != nil {
		return "", err
	}
	var prErr error
	if remote {
		// No -u: an upstream is written to .git/config, which the runner
		// holds as pinned until the run's last push (runGuard.settle).
		if err := run(wt, "push", "origin", p.Branch); err != nil {
			return "", err
		}
		u, perr := createPR(wt, p)
		if perr == nil && u == "" {
			perr = fmt.Errorf("no pull request URL was returned")
		}
		if perr != nil {
			// The branch is on origin but there is nothing to merge. Reporting its
			// tree URL as the result made the caller queue an approval for a pull
			// request that does not exist, and dropped why it could not be opened.
			// Return the branch with the cause, and say it was left on origin so the
			// operator can open the PR by hand or delete it. Nothing deletes it here.
			url = originWeb(workspace) + "/tree/" + p.Branch
			prErr = fmt.Errorf("pushed branch %s and left it on origin (%s), but opening the pull request failed: %w; open the pull request by hand or delete the branch", p.Branch, url, perr)
		} else {
			url = u
		}
	}
	// The primary checkout check runs on every path that got this far, including
	// a pushed branch whose pull request could not be opened.
	head, err := out(workspace, "rev-parse", "--abbrev-ref", "HEAD")
	if err == nil && head != orig {
		err = fmt.Errorf("primary checkout moved from %s to %s", orig, head)
	}
	if prErr != nil && err != nil {
		return url, fmt.Errorf("%w; %w", prErr, err)
	}
	if prErr != nil {
		return url, prErr
	}
	return url, err
}

func refuseDirty(workspace string, allow []string) error {
	lines, err := outLines(workspace, "status", "--porcelain", "-uall")
	if err != nil {
		return err
	}
	ok := map[string]bool{}
	for _, p := range allow {
		ok[filepath.ToSlash(p)] = true
	}
	for _, line := range lines {
		path := porcelainPath(line)
		if path == "" || ok[path] || ignoreDirty(path) {
			continue
		}
		return fmt.Errorf("working tree has local changes in %s; commit or stash them", path)
	}
	return nil
}

func porcelainPath(line string) string {
	if len(line) < 4 {
		return ""
	}
	rest := strings.TrimSpace(line[3:])
	if i := strings.Index(rest, " -> "); i >= 0 {
		rest = rest[i+4:]
	}
	return filepath.ToSlash(strings.Trim(rest, `"`))
}

func ignoreDirty(path string) bool {
	path = filepath.ToSlash(path)
	if path == ".aeon" || strings.HasPrefix(path, ".aeon/") {
		return true
	}
	if path == "aeon" || path == ".DS_Store" {
		return true
	}
	// memory/proposals/<runID>/ is this same proposal's own bookkeeping
	// (paths.txt, the gate record, copies of the mutation files) written by
	// proposeMutations between the mid-run commit and this call, before
	// anything else has a chance to commit it - never an operator's unrelated
	// change, and it would otherwise refuse every proposal on its own sibling
	// output.
	if path == "memory/proposals" || strings.HasPrefix(path, "memory/proposals/") {
		return true
	}
	return false
}

func copyPaths(srcRoot, dstRoot string, paths []string) error {
	for _, p := range paths {
		rel := filepath.FromSlash(p)
		src := filepath.Join(srcRoot, rel)
		dst := filepath.Join(dstRoot, rel)
		st, err := os.Stat(src)
		if err != nil {
			if os.IsNotExist(err) {
				_ = os.RemoveAll(dst)
				continue
			}
			return err
		}
		if st.IsDir() {
			return fmt.Errorf("%s is a directory", p)
		}
		b, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, b, st.Mode()); err != nil {
			return err
		}
	}
	return nil
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return "aeon: proposal"
	}
	return s
}

func originWeb(dir string) string {
	u, err := out(dir, "remote", "get-url", "origin")
	if err != nil {
		return ""
	}
	u = strings.TrimSuffix(u, ".git")
	if strings.HasPrefix(u, "git@github.com:") {
		return "https://github.com/" + strings.TrimPrefix(u, "git@github.com:")
	}
	if strings.HasPrefix(u, "github.com/") {
		return "https://" + u
	}
	return u
}

// createPR opens a pull request for the pushed branch. It uses `gh pr create` by
// default; when GITHUB_API_URL names a non-github.com host (a GitHub Enterprise
// server or a local emulate base), it routes through the REST API instead, since
// gh's PR-create path needs GraphQL that such a host may not serve.
func createPR(dir string, p Proposal) (string, error) {
	if base := githubAPIBase(); base != "" {
		return createPRViaREST(dir, base, p)
	}
	return createPRViaGh(dir, p)
}

// pushRetryDelay is the base back-off between PushResolving attempts.
var pushRetryDelay = time.Second

// ghTimeout bounds `gh pr create`, one API call plus a push check.
var ghTimeout = 2 * time.Minute

func createPRViaGh(dir string, p Proposal) (string, error) {
	if _, err := exec.LookPath("gh"); err != nil {
		return "", err
	}
	body := filepath.Join(dir, ".aeon", "pr-body.md")
	if err := os.MkdirAll(filepath.Dir(body), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(body, []byte(p.Body+"\n"), 0o644); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), ghTimeout)
	defer cancel()
	args := []string{"pr", "create", "--title", firstLine(p.Title), "--body-file", body, "--head", p.Branch}
	if p.Draft {
		args = append(args, "--draft")
	}
	cmd := exec.CommandContext(ctx, "gh", args...)
	boundProcessGroup(cmd)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("gh pr create: %w after %s", errTimedOut, ghTimeout)
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("gh pr create: %s", msg)
	}
	return strings.TrimSpace(stdout.String()), nil
}

// checkRepo reports whether dir is a git repository and, when needOrigin is
// set, whether it has an origin remote. A check that timed out is an error,
// never "not a repository": a publish path reads false as nothing to do, so a
// slow git would otherwise skip publication and report success.
func checkRepo(dir string, needOrigin bool) (bool, error) {
	if err := run(dir, "rev-parse", "--is-inside-work-tree"); err != nil {
		if errors.Is(err, errTimedOut) {
			return false, err
		}
		return false, nil
	}
	if needOrigin {
		if err := run(dir, "remote", "get-url", "origin"); err != nil {
			if errors.Is(err, errTimedOut) {
				return false, err
			}
			return false, nil
		}
	}
	return true, nil
}

// output runs a git command in dir and returns its raw stdout, folding stderr
// (or the bare process error when git printed nothing to stderr) into the
// returned error. out() and outLines() share this exec/stderr-fold core and
// differ only in how they trim the stdout blob.
func output(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := gitCommand(ctx, dir, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", gitError(ctx, args, stderr.String(), err)
	}
	return stdout.String(), nil
}

// out runs a git command and returns its stdout with the whole blob
// TrimSpace()d - safe for single-value output (a SHA, a branch name).
func out(dir string, args ...string) (string, error) {
	s, err := output(dir, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(s), nil
}

// outLines runs a git command and returns its stdout split into lines, each
// only right-trimmed of "\r"/"\n" - unlike out(), which TrimSpace()s the whole
// blob before any caller sees it. That is safe for single-value output (a SHA,
// a branch name) but corrupts fixed-width, whitespace-significant output line
// by line: `git status --porcelain`'s first column is a literal space for the
// common case of an unstaged-only change ("_M path"), and out()'s TrimSpace
// silently ate that leading space off the first line only, misaligning
// porcelainPath's fixed 3-character prefix slice and dropping that line's
// path's leading character - so a proposal's own whitelisted path (e.g.
// "skills/evolve/SKILL.md", reported back as "kills/evolve/SKILL.md") never
// matched refuseDirty's allow-list and a self-evolution proposal on that exact
// path was refused as if it were unrelated drift.
func outLines(dir string, args ...string) ([]string, error) {
	s, err := output(dir, args...)
	if err != nil {
		return nil, err
	}
	raw := strings.TrimRight(s, "\r\n")
	if raw == "" {
		return nil, nil
	}
	return strings.Split(raw, "\n"), nil
}

func run(dir string, args ...string) error {
	// Delegate to out and discard stdout: the error path (the "git %s: %s"
	// stderr fold) is identical, and git's stdout is dropped either way.
	_, err := out(dir, args...)
	return err
}

// runEnv is run with extra environment variables appended to the inherited
// environment (e.g. GIT_EDITOR=true so a subcommand never blocks on an editor).
func runEnv(dir string, extraEnv []string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := gitCommand(ctx, dir, args...)
	cmd.Env = append(cmd.Env, extraEnv...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return gitError(ctx, args, stderr.String(), err)
	}
	return nil
}

// gitTimeout bounds one engine-owned git command. A push or pull against a
// stalled remote otherwise blocks forever, and the run lock's lease renewal
// keeps the workspace held the whole time, so the watchdog never sees it age.
// Local commands finish in milliseconds; five minutes leaves a slow network
// operation room while still letting a wedged one fail.
var gitTimeout = 5 * time.Minute

// errTimedOut marks a git or gh command killed for running past its bound, so
// a retry loop can stop instead of waiting out the bound again.
var errTimedOut = errors.New("timed out")

// gitError folds a failed git command's stderr into one error, and names the
// timeout when the command was killed for running past gitTimeout.
func gitError(ctx context.Context, args []string, stderr string, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("git %s: %w after %s", strings.Join(args, " "), errTimedOut, gitTimeout)
	}
	msg := strings.TrimSpace(stderr)
	if msg == "" {
		msg = err.Error()
	}
	return fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
}

// stdinIsTerminal reports whether an operator is at a terminal. Overridden in
// tests.
// /dev/null is a character device too, so this asks the terminal driver, as the
// tui and cli already do, rather than checking the file mode.
var stdinIsTerminal = func() bool { return isatty.IsTerminal(os.Stdin.Fd()) }

// boundProcessGroup makes cmd safe to kill when its context ends. Unattended
// (daemon, Actions, no terminal) it starts in a new session: its own process
// group, killed whole, so a helper it spawned (git-remote-https, ssh, a
// credential helper) cannot outlive it holding the pipes open; and no
// controlling terminal, so an ssh passphrase or host-key prompt fails at once
// instead of waiting on /dev/tty for an answer no one can give. The operator's
// own ssh setup (GIT_SSH_COMMAND, core.sshCommand, GIT_SSH) is left alone. At a
// terminal it stays in the operator's foreground group: Ctrl-C still reaches it
// and ssh can still prompt; only the process itself is killed on timeout.
func boundProcessGroup(cmd *exec.Cmd) {
	cmd.WaitDelay = 10 * time.Second
	if stdinIsTerminal() {
		cmd.Cancel = func() error {
			if cmd.Process == nil {
				return nil
			}
			return cmd.Process.Kill()
		}
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
}

// haveGH reports whether gh is on PATH to act as git's credential helper.
// Overridden in tests.
var haveGH = func() bool {
	_, err := exec.LookPath("gh")
	return err == nil
}

// gitTokenEnv carries the token to envCredentialHelper. The helper prints it
// with the shell's builtin printf, so it never appears in a process's argv.
// git appends the action (get, store, erase); only get answers.
const (
	gitTokenEnv         = "AEON_GIT_TOKEN"
	envCredentialHelper = `!f() { if [ "$1" = get ]; then printf 'username=x-access-token\npassword=%s\n' "$` + gitTokenEnv + `"; fi; }; f`
)

// gitCommand makes every engine-owned git invocation safe for an unattended
// process. Git otherwise inherits the platform credential helper; on macOS an
// isolated HOME can make credential-osxkeychain open a native dialog and block
// forever. GIT_TERMINAL_PROMPT=0 only silences git's own terminal prompt, not a
// GUI helper, so when Aeon Next has a GitHub token we also clear any inherited
// helper for github.com and supply a non-interactive replacement: gh when it is
// on PATH, otherwise a shell helper that prints the token from the git
// process's env. Either way the token lives only in the engine's environment
// and is never written to .git/config: the Actions checkout keeps no
// credential there (persist-credentials: false), so a skill's shell cannot
// read one from disk, and omp's env is allowlisted (omp.BuildEnv).
func gitCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	env := gitsafe.Env(append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never"))
	// Git commit/fetch may start `git maintenance run --auto --detach`. The
	// parent command can return while that process is still writing .git, which
	// races workspace cleanup and any immediate follow-up operation. Aeon Next
	// owns the publication operation, so keep it synchronous by suppressing the
	// detached post-command maintenance for every engine-owned invocation.
	//
	// A skill runs with a shell in this checkout, so .git/hooks and .git/config
	// are within its reach, and the engine runs git right after it with
	// GH_TOKEN in the environment. Hooks are switched off and fsmonitor (a
	// command git runs on every index refresh) disabled on the command line,
	// which outranks every config file; the runner also restores .git/config,
	// .git/info and .git/hooks after each omp run (see runner's runGuard), which
	// covers the filter drivers and other settings a flag cannot name.
	gitArgs := gitsafe.With(args...)
	if token := githubToken(); token != "" {
		cfg := []string{"-c", "credential.https://github.com.helper="}
		if haveGH() {
			cfg = append(cfg, "-c", "credential.https://github.com.helper=!gh auth git-credential")
			if os.Getenv("GH_TOKEN") == "" && os.Getenv("GITHUB_TOKEN") == "" {
				env = append(env, "GH_TOKEN="+token)
			}
		} else {
			cfg = append(cfg, "-c", "credential.https://github.com.helper="+envCredentialHelper)
			env = append(env, gitTokenEnv+"="+token)
		}
		gitArgs = append(cfg, gitArgs...)
	}
	cmd := exec.CommandContext(ctx, "git", gitArgs...)
	cmd.Dir = dir
	cmd.Env = env
	boundProcessGroup(cmd)
	return cmd
}

// filterIgnored drops paths that git ignores. It feeds every path to
// `git check-ignore --stdin -z` in one shot; the command prints the ignored
// subset and exits 1 when at least one path matched (0 when none did), so the
// exit status is deliberately ignored and only the output set is trusted.
func filterIgnored(workspace string, paths []string) []string {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := gitCommand(ctx, workspace, "check-ignore", "--stdin", "-z")
	cmd.Stdin = strings.NewReader(strings.Join(paths, "\x00"))
	out, err := cmd.Output()
	if err != nil && len(out) == 0 {
		// check-ignore is advisory here; if it cannot run, add everything as before.
		return paths
	}
	ignored := map[string]bool{}
	for _, p := range strings.Split(strings.TrimRight(string(out), "\x00"), "\x00") {
		// check-ignore echoes the matched path; a directory match covers its subtree.
		if p != "" {
			ignored[p] = true
		}
	}
	var kept []string
	for _, p := range paths {
		// Prefix match covers directory ignores applying to nested files.
		skip := false
		for ig := range ignored {
			if p == ig || strings.HasPrefix(p, ig+"/") {
				skip = true
				break
			}
		}
		// A path ignored only because its parent dir is ignored still needs the prefix check above;
		// an exact match on the dir itself already covers it.
		if !skip {
			kept = append(kept, p)
		}
	}
	return kept
}
