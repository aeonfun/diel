package gitpub

import (
	"fmt"
	"strconv"
	"strings"
)

// settleRebase drives a conflicted rebase to the end with resolve: each stop's
// unmerged paths go to the resolver, the tracked files are staged and the
// rebase continues, until git has replayed every local commit. A stop whose
// resolution left nothing to commit is skipped. It reports false, leaving the
// rebase for the caller to abort, when there is no resolver, the resolver
// declines, or git does anything unexpected.
func settleRebase(workspace string, resolve ConflictResolver) bool {
	if resolve == nil {
		return false
	}
	// A rebase stops at most once per replayed commit; the bound only guards
	// against a git that keeps stopping without progress.
	for i := 0; i < 1000 && rebaseInProgress(workspace); i++ {
		conflicted, err := unmergedPaths(workspace)
		if err != nil {
			return false
		}
		if len(conflicted) > 0 {
			if rerr := resolve(workspace, conflicted); rerr != nil {
				return false
			}
			// Stage tracked files only. The conflicted paths are tracked
			// (unmerged index entries), and so are the derived siblings a
			// resolver regenerates with them (the skill-health ranking beside
			// cron-state), which `rebase --continue` refuses to leave unstaged.
			// `add -A` would also sweep in every untracked file in the checkout
			// (anything a skill left outside the paths a run publishes) and push
			// it with the replayed commit. A resolver stages a new file itself.
			if run(workspace, "add", "-u", "--", ".") != nil {
				return false
			}
			if left, _ := unmergedPaths(workspace); len(left) > 0 {
				return false
			}
		}
		// GIT_EDITOR=true keeps `rebase --continue` from opening an editor for
		// the reused commit message in a non-interactive run.
		if runEnv(workspace, []string{"GIT_EDITOR=true"}, "rebase", "--continue") == nil {
			continue
		}
		if !rebaseInProgress(workspace) {
			return false
		}
		if left, _ := unmergedPaths(workspace); len(left) > 0 {
			continue // the next commit stopped on its own conflict
		}
		// The resolution matched upstream, so this commit has nothing left to
		// apply: skip it, as git drops a replayed commit that became empty.
		if run(workspace, "diff", "--cached", "--quiet") != nil {
			return false
		}
		if runEnv(workspace, []string{"GIT_EDITOR=true"}, "rebase", "--skip") != nil && rebaseInProgress(workspace) {
			if left, _ := unmergedPaths(workspace); len(left) == 0 {
				return false
			}
		}
	}
	return !rebaseInProgress(workspace)
}

// AheadBehind counts the commits the checked-out branch has that its
// remote-tracking ref origin/<branch> lacks (ahead), and the reverse (behind),
// as of the last fetch or push. No origin, a detached HEAD or a branch never
// pushed reports 0, 0 with no error.
func AheadBehind(workspace string) (ahead, behind int, err error) {
	if ok, err := checkRepo(workspace, true); !ok {
		return 0, 0, err
	}
	branch, err := out(workspace, "symbolic-ref", "--short", "-q", "HEAD")
	if err != nil || branch == "" {
		return 0, 0, nil
	}
	ref := "refs/remotes/origin/" + branch
	if run(workspace, "rev-parse", "--verify", "--quiet", ref) != nil {
		return 0, 0, nil
	}
	return countAheadBehind(workspace, ref)
}

func countAheadBehind(workspace, ref string) (int, int, error) {
	o, err := out(workspace, "rev-list", "--left-right", "--count", "HEAD..."+ref)
	if err != nil {
		return 0, 0, err
	}
	f := strings.Fields(o)
	if len(f) != 2 {
		return 0, 0, fmt.Errorf("rev-list --count: unexpected output %q", o)
	}
	a, aerr := strconv.Atoi(f[0])
	b, berr := strconv.Atoi(f[1])
	if aerr != nil || berr != nil {
		return 0, 0, fmt.Errorf("rev-list --count: unexpected output %q", o)
	}
	return a, b, nil
}

// FFResult is what FastForward found and did.
type FFResult struct {
	Branch string
	// Ahead and Behind count commits against origin/<Branch> after the fetch
	// (Behind is 0 once Moved).
	Ahead, Behind int
	// Dirty is a tracked file with uncommitted changes.
	Dirty bool
	// Moved is the branch fast-forwarded to origin.
	Moved bool
}

// FastForward brings a checkout the operator works in up to origin, and only
// when that is a pure fast-forward: it fetches the checked-out branch, and
// moves it to origin/<branch> when the tree has no uncommitted tracked change
// and no local commit origin lacks. It never merges, rebases, stashes or
// touches a dirty tree; a checkout that is dirty or has commits of its own is
// reported in the result and left exactly as it was. No origin is a no-op.
func FastForward(workspace string) (FFResult, error) {
	var res FFResult
	if ok, err := checkRepo(workspace, true); !ok {
		return res, err
	}
	unlock, err := acquirePublishLock(workspace)
	if err != nil {
		return res, err
	}
	defer unlock()
	branch, err := out(workspace, "symbolic-ref", "--short", "-q", "HEAD")
	if err != nil || branch == "" {
		return res, fmt.Errorf("HEAD is detached; check out a branch")
	}
	res.Branch = branch
	ref := "refs/remotes/origin/" + branch
	if err := run(workspace, "fetch", "-q", "origin", "+refs/heads/"+branch+":"+ref); err != nil {
		return res, err
	}
	if res.Ahead, res.Behind, err = countAheadBehind(workspace, ref); err != nil {
		return res, err
	}
	lines, err := outLines(workspace, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return res, err
	}
	res.Dirty = len(lines) > 0
	if res.Behind == 0 || res.Ahead > 0 || res.Dirty {
		return res, nil
	}
	// --ff-only refuses anything but moving the branch forward, and git
	// refuses to overwrite an untracked file the incoming commits add.
	if err := run(workspace, "merge", "--ff-only", "-q", ref); err != nil {
		return res, err
	}
	res.Moved = true
	res.Behind = 0
	return res, nil
}
