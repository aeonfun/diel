package gitpub

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

// Upstream reports on the branch a checkout publishes to. Git implements it.
type Upstream interface {
	// HasUpstream reports whether the checkout's branch tracks one, so a push
	// has somewhere to go (a pull request's detached merge ref does not).
	HasUpstream(workspace string) bool
	// OnUpstream reports whether path (workspace-relative) exists in the
	// upstream branch as this checkout last saw it.
	OnUpstream(workspace, path string) bool
}

func (Git) HasUpstream(workspace string) bool {
	_, err := out(workspace, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}")
	return err == nil
}

func (Git) OnUpstream(workspace, path string) bool {
	return run(workspace, "cat-file", "-e", "@{u}:./"+filepath.ToSlash(path)) == nil
}

// BundleChange is one path a bundle's commits change. Path is exactly as git
// names it, relative to the workspace; a path outside the workspace keeps its
// repository-root form and sets Outside. Link is set when the path is a
// symlink (mode 120000) or a submodule (160000) on either side of a change:
// a check that judges paths cannot judge what those point at.
type BundleChange struct {
	Path    string
	Outside bool
	Link    bool
}

// BundleCheck vets the paths a bundle's commits change.
type BundleCheck func(changed []BundleChange) error

// ingestRef and ingestBranch hold a bundle's commits while ApplyBundle replays
// them; both are removed before it returns.
const (
	ingestRef    = "refs/diel/ingest"
	ingestBranch = "diel-ingest"
)

// ApplyBundle replays the commits of a git bundle made on another checkout of
// this repository (`git bundle create f HEAD --not @{u}`: the commits that
// checkout could not push) onto the current branch, as a pull --rebase would:
// a commit already upstream is dropped, and a conflict on the derived state
// files goes to resolve. It returns how many commits landed. It does not push.
// check sees every path the bundle's commits change, before anything is
// replayed; an error from it refuses the bundle. nil accepts any path.
// A bundle whose base this clone lacks, a detached checkout, or a conflict
// resolve declines leaves the branch as it was and returns an error.
func (Git) ApplyBundle(workspace, bundle string, resolve ConflictResolver, check BundleCheck) (int, error) {
	if ok, err := checkRepo(workspace, false); !ok {
		if err == nil {
			err = fmt.Errorf("not a git repo")
		}
		return 0, err
	}
	unlock, err := acquirePublishLock(workspace)
	if err != nil {
		return 0, err
	}
	defer unlock()
	branch, err := out(workspace, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return 0, err
	}
	if branch == "HEAD" {
		return 0, fmt.Errorf("apply bundle: the checkout is detached; switch to the branch it publishes to")
	}
	if err := run(workspace, "bundle", "verify", "--quiet", bundle); err != nil {
		return 0, fmt.Errorf("apply bundle: %w", err)
	}
	if err := run(workspace, "fetch", "--quiet", "--no-tags", bundle, "+HEAD:"+ingestRef); err != nil {
		return 0, fmt.Errorf("apply bundle: %w", err)
	}
	defer func() { _ = run(workspace, "update-ref", "-d", ingestRef) }()
	before, err := out(workspace, "rev-parse", "HEAD")
	if err != nil {
		return 0, err
	}
	base, err := out(workspace, "merge-base", "HEAD", ingestRef)
	if err != nil {
		return 0, fmt.Errorf("apply bundle: no common history with the checkout: %w", err)
	}
	if n, _ := out(workspace, "rev-list", "--count", base+".."+ingestRef); n == "0" {
		return 0, nil
	}
	if check != nil {
		changed, err := bundleChanges(workspace, base)
		if err != nil {
			return 0, fmt.Errorf("apply bundle: %w", err)
		}
		if err := check(changed); err != nil {
			return 0, fmt.Errorf("apply bundle: %w", err)
		}
	}
	if err := run(workspace, "branch", "-f", ingestBranch, ingestRef); err != nil {
		return 0, err
	}
	cleanup := func() {
		if rebaseInProgress(workspace) {
			_ = run(workspace, "rebase", "--abort")
		}
		_ = run(workspace, "checkout", "--quiet", branch)
		_ = run(workspace, "branch", "-D", ingestBranch)
	}
	editor := []string{"GIT_EDITOR=true"}
	rerr := runEnv(workspace, editor, "rebase", "--autostash", "--onto", before, base, ingestBranch)
	var resolveErr error
	for i := 0; rerr != nil && rebaseInProgress(workspace); i++ {
		if i >= 1000 {
			break
		}
		conflicted, cerr := unmergedPaths(workspace)
		if cerr != nil {
			rerr = cerr
			break
		}
		if len(conflicted) > 0 {
			if resolve == nil {
				break
			}
			if err := resolve(workspace, conflicted); err != nil {
				rerr, resolveErr = err, err
				break
			}
			if err := run(workspace, "add", "-u", "--", "."); err != nil {
				rerr = err
				break
			}
		}
		// A commit the resolution left with nothing to change is already
		// upstream in substance: skip it rather than stop on an empty commit.
		if run(workspace, "diff", "--cached", "--quiet") == nil {
			rerr = runEnv(workspace, editor, "rebase", "--skip")
		} else {
			rerr = runEnv(workspace, editor, "rebase", "--continue")
		}
	}
	if rerr != nil {
		conflicted, _ := unmergedPaths(workspace)
		cleanup()
		if len(conflicted) > 0 {
			// git's own "resolve all conflicts manually ... rebase --continue"
			// hints are dropped: the rebase is aborted by now.
			if resolveErr == nil {
				return 0, fmt.Errorf("apply bundle: conflict on %s; branch left as it was", strings.Join(conflicted, ", "))
			}
			return 0, fmt.Errorf("apply bundle: conflict on %s; branch left as it was: %w", strings.Join(conflicted, ", "), resolveErr)
		}
		return 0, fmt.Errorf("apply bundle: %w", rerr)
	}
	if err := run(workspace, "checkout", "--quiet", branch); err != nil {
		cleanup()
		return 0, err
	}
	if err := run(workspace, "merge", "--quiet", "--ff-only", ingestBranch); err != nil {
		cleanup()
		return 0, fmt.Errorf("apply bundle: %w", err)
	}
	_ = run(workspace, "branch", "-D", ingestBranch)
	n, err := out(workspace, "rev-list", "--count", before+"..HEAD")
	if err != nil {
		return 0, err
	}
	count, _ := strconv.Atoi(n)
	return count, nil
}

// bundleChanges lists every path any commit between base and the fetched
// bundle changes, including ones a later commit puts back and both sides of a
// merge: all of them are replayed onto the branch's history. It reads each
// commit with diff-tree (plumbing, so no diff or log config hides a root
// commit or a submodule) and judges the exact NUL-terminated path git prints.
// Renames are not detected so both ends show.
func bundleChanges(workspace, base string) ([]BundleChange, error) {
	// git prints paths from the repository root; the workspace may be a
	// subdirectory of it (DIEL_WORKSPACE).
	prefix, err := output(workspace, "rev-parse", "--show-prefix")
	if err != nil {
		return nil, err
	}
	prefix = strings.TrimRight(prefix, "\n")
	commits, err := outLines(workspace, "rev-list", base+".."+ingestRef)
	if err != nil {
		return nil, err
	}
	seen := map[string]int{}
	var changes []BundleChange
	for _, c := range commits {
		raw, err := output(workspace, "diff-tree", "-r", "-z", "-m", "--root", "--no-renames", "--ignore-submodules=none", "--no-commit-id", c)
		if err != nil {
			return nil, err
		}
		recs := strings.Split(strings.TrimSuffix(raw, "\x00"), "\x00")
		if len(recs) == 1 && recs[0] == "" {
			continue
		}
		if len(recs)%2 != 0 {
			return nil, fmt.Errorf("diff-tree %s: unexpected output", c)
		}
		for i := 0; i < len(recs); i += 2 {
			// ":<old mode> <new mode> <old id> <new id> <status>", then the path.
			meta, path := strings.Fields(recs[i]), recs[i+1]
			if len(meta) != 5 || !strings.HasPrefix(meta[0], ":") || path == "" {
				return nil, fmt.Errorf("diff-tree %s: unexpected record %q", c, recs[i])
			}
			ch := BundleChange{Path: path, Link: isLink(meta[0][1:]) || isLink(meta[1])}
			if rel, ok := strings.CutPrefix(path, prefix); ok {
				ch.Path = rel
			} else {
				ch.Outside = true
			}
			if j, ok := seen[path]; ok {
				changes[j].Link = changes[j].Link || ch.Link
				continue
			}
			seen[path] = len(changes)
			changes = append(changes, ch)
		}
	}
	return changes, nil
}

// isLink reports whether a git file mode is a symlink or a submodule.
func isLink(mode string) bool { return mode == "120000" || mode == "160000" }
