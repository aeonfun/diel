package gitpub

import (
	"bytes"
	"context"
	"fmt"
	"os"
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

// BundleCommit is one commit of a bundle as a BundleCheck sees it: its sha,
// subject line, whether it is a merge, and every path it changes (both sides
// of a merge).
type BundleCommit struct {
	SHA     string
	Subject string
	Merge   bool
	Changes []BundleChange
}

// BundleCheck vets one commit of a bundle. An error refuses that commit: it is
// dropped from the replay and reported in BundleResult.Refused, and the
// commits around it still land (see ApplyBundle).
type BundleCheck func(c BundleCommit) error

// RefusedCommit is a bundle commit a BundleCheck refused, and why.
type RefusedCommit struct {
	SHA, Subject string
	Reason       error
}

// BundleResult is what ApplyBundle did: how many commits landed, and the ones
// it dropped because the check refused them.
type BundleResult struct {
	Applied int
	Refused []RefusedCommit
}

// RefusedError says which commits a check refused, for a caller that reports
// them as a failure; nil when there are none.
func (r BundleResult) RefusedError() error {
	if len(r.Refused) == 0 {
		return nil
	}
	parts := make([]string, 0, len(r.Refused))
	for _, c := range r.Refused {
		sha := c.SHA
		if len(sha) > 12 {
			sha = sha[:12]
		}
		parts = append(parts, fmt.Sprintf("%s %q: %v", sha, c.Subject, c.Reason))
	}
	return fmt.Errorf("refused %d commit(s), not published: %s", len(r.Refused), strings.Join(parts, "; "))
}

// The uncompressed limits of what a bundle may add: a git bundle is
// compressed, so its file size says little about what a checkout of it
// writes to disk (a blob of zeros packs to almost nothing).
const (
	MaxBundleBlob  = 64 << 20
	MaxBundleTotal = 1 << 30
)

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
// files goes to resolve. It does not push.
//
// Before anything is replayed the fetched objects are checked (git fsck, so
// a malformed object or a tree naming .git is refused) and sized (no blob
// over MaxBundleBlob, no more than MaxBundleTotal in all, uncompressed), and
// check sees each commit: one it refuses is dropped from the replay and
// listed in the result, while the others still land, so one bad commit never
// holds back the rest. A bundle with a merge commit is all or nothing (its
// commits cannot be replayed one by one): one refused commit refuses it all.
// nil check accepts any commit. A bundle whose base this clone lacks, a
// detached checkout, bad objects, or a conflict resolve declines leaves the
// branch as it was and returns an error.
func (Git) ApplyBundle(workspace, bundle string, resolve ConflictResolver, check BundleCheck) (BundleResult, error) {
	var res BundleResult
	if ok, err := checkRepo(workspace, false); !ok {
		if err == nil {
			err = fmt.Errorf("not a git repo")
		}
		return res, err
	}
	unlock, err := acquirePublishLock(workspace)
	if err != nil {
		return res, err
	}
	defer unlock()
	branch, err := out(workspace, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return res, err
	}
	if branch == "HEAD" {
		return res, fmt.Errorf("apply bundle: the checkout is detached; switch to the branch it publishes to")
	}
	if err := run(workspace, "bundle", "verify", "--quiet", bundle); err != nil {
		return res, fmt.Errorf("apply bundle: %w", err)
	}
	if err := run(workspace, "fetch", "--quiet", "--no-tags", bundle, "+HEAD:"+ingestRef); err != nil {
		return res, fmt.Errorf("apply bundle: %w", err)
	}
	defer func() { _ = run(workspace, "update-ref", "-d", ingestRef) }()
	before, err := out(workspace, "rev-parse", "HEAD")
	if err != nil {
		return res, err
	}
	base, err := out(workspace, "merge-base", "HEAD", ingestRef)
	if err != nil {
		return res, fmt.Errorf("apply bundle: no common history with the checkout: %w", err)
	}
	if n, _ := out(workspace, "rev-list", "--count", base+".."+ingestRef); n == "0" {
		return res, nil
	}
	if err := fsckBundle(workspace); err != nil {
		return res, fmt.Errorf("apply bundle: %w", err)
	}
	if err := sizeObjects(workspace, base+".."+ingestRef, MaxBundleBlob, MaxBundleTotal); err != nil {
		return res, fmt.Errorf("apply bundle: %w", err)
	}
	var keep []string
	if check != nil {
		commits, err := bundleCommits(workspace, base)
		if err != nil {
			return res, fmt.Errorf("apply bundle: %w", err)
		}
		merges := false
		for _, c := range commits {
			if err := check(c); err != nil {
				res.Refused = append(res.Refused, RefusedCommit{SHA: c.SHA, Subject: c.Subject, Reason: err})
			} else {
				keep = append(keep, c.SHA)
			}
			merges = merges || c.Merge
		}
		if len(res.Refused) > 0 && merges {
			return BundleResult{}, fmt.Errorf("apply bundle: it holds a merge commit, so it applies whole or not at all: %w", res.RefusedError())
		}
		if len(keep) == 0 {
			return res, nil
		}
	}
	if err := run(workspace, "branch", "-f", ingestBranch, ingestRef); err != nil {
		return res, err
	}
	cleanup := func() {
		if rebaseInProgress(workspace) {
			_ = run(workspace, "rebase", "--abort")
		}
		_ = run(workspace, "checkout", "--quiet", branch)
		_ = run(workspace, "branch", "-D", ingestBranch)
	}
	editor := []string{"GIT_EDITOR=true"}
	args := []string{"rebase", "--autostash", "--onto", before, base, ingestBranch}
	if len(res.Refused) > 0 {
		// Replay only the accepted commits: an interactive rebase whose todo
		// list is written here, every refused commit left out.
		todo, rm, err := writeTodo(keep)
		if err != nil {
			cleanup()
			return BundleResult{}, err
		}
		defer rm()
		editor = append(editor, "GIT_SEQUENCE_EDITOR=cp "+shellQuote(todo))
		args = []string{"rebase", "-i", "--empty=drop", "--autostash", "--onto", before, base, ingestBranch}
	}
	rerr := runEnv(workspace, editor, args...)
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
				return BundleResult{}, fmt.Errorf("apply bundle: conflict on %s; branch left as it was", strings.Join(conflicted, ", "))
			}
			return BundleResult{}, fmt.Errorf("apply bundle: conflict on %s; branch left as it was: %w", strings.Join(conflicted, ", "), resolveErr)
		}
		return BundleResult{}, fmt.Errorf("apply bundle: %w", rerr)
	}
	if err := run(workspace, "checkout", "--quiet", branch); err != nil {
		cleanup()
		return BundleResult{}, err
	}
	if err := run(workspace, "merge", "--quiet", "--ff-only", ingestBranch); err != nil {
		cleanup()
		return BundleResult{}, fmt.Errorf("apply bundle: %w", err)
	}
	_ = run(workspace, "branch", "-D", ingestBranch)
	n, err := out(workspace, "rev-list", "--count", before+"..HEAD")
	if err != nil {
		return BundleResult{}, err
	}
	res.Applied, _ = strconv.Atoi(n)
	return res, nil
}

// writeTodo writes an interactive rebase todo list that picks shas in order.
func writeTodo(shas []string) (string, func(), error) {
	dir, err := os.MkdirTemp("", "diel-todo-")
	if err != nil {
		return "", nil, err
	}
	var b strings.Builder
	for _, s := range shas {
		b.WriteString("pick " + s + "\n")
	}
	path := filepath.Join(dir, "todo")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	return path, func() { _ = os.RemoveAll(dir) }, nil
}

// shellQuote quotes s for sh, which runs GIT_SEQUENCE_EDITOR.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// fsckBundle runs git fsck over the objects the bundle brought, with the
// checks that guard a checkout raised to errors: a tree entry named .git (in
// any case, or a name HFS+ or NTFS reads as .git), "." or "..", and
// malformed objects. A bad object refuses the bundle.
func fsckBundle(workspace string) error {
	_, err := output(workspace, "-c", "fsck.hasDotgit=error", "-c", "fsck.hasDot=error", "-c", "fsck.hasDotdot=error",
		"-c", "fsck.fullPathname=error", "-c", "fsck.nullSha1=error", "-c", "fsck.badFilemode=error",
		"fsck", "--no-dangling", "--no-progress", "--no-reflogs", ingestRef)
	if err != nil {
		return fmt.Errorf("the bundle's objects do not pass git fsck: %w", err)
	}
	return nil
}

// sizeObjects refuses the commits of rng (a rev-list range) when the blobs
// they bring, uncompressed, are bigger than maxBlob each or maxTotal in all.
func sizeObjects(workspace, rng string, maxBlob, maxTotal int64) error {
	ids, err := outLines(workspace, "rev-list", "--objects", "--no-object-names", rng)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := gitCommand(ctx, workspace, "cat-file", "--batch-check=%(objecttype) %(objectsize)")
	cmd.Stdin = strings.NewReader(strings.Join(ids, "\n") + "\n")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return gitError(ctx, []string{"cat-file", "--batch-check"}, stderr.String(), err)
	}
	var total int64
	for _, l := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		typ, size, ok := strings.Cut(l, " ")
		n, err := strconv.ParseInt(size, 10, 64)
		if !ok || err != nil {
			return fmt.Errorf("cat-file: unexpected line %q", l)
		}
		if typ != "blob" {
			continue
		}
		if n > maxBlob {
			return fmt.Errorf("refused: a file in the bundle is %d bytes, over the %d byte limit", n, maxBlob)
		}
		if total += n; total > maxTotal {
			return fmt.Errorf("refused: the bundle's files come to over %d bytes", maxTotal)
		}
	}
	return nil
}

// bundleCommits lists every commit between base and the fetched bundle,
// oldest first, with every path each one changes, including ones a later
// commit puts back and both sides of a merge: all of them are replayed onto
// the branch's history. It reads each commit with diff-tree (plumbing, so no
// diff or log config hides a root commit or a submodule) and judges the exact
// NUL-terminated path git prints. Renames are not detected so both ends show.
func bundleCommits(workspace, base string) ([]BundleCommit, error) {
	// git prints paths from the repository root; the workspace may be a
	// subdirectory of it (DIEL_WORKSPACE).
	prefix, err := output(workspace, "rev-parse", "--show-prefix")
	if err != nil {
		return nil, err
	}
	prefix = strings.TrimRight(prefix, "\n")
	shas, err := outLines(workspace, "rev-list", "--reverse", "--topo-order", base+".."+ingestRef)
	if err != nil {
		return nil, err
	}
	var commits []BundleCommit
	for _, c := range shas {
		meta, err := output(workspace, "show", "-s", "--format=%P%x00%s", c)
		if err != nil {
			return nil, err
		}
		parents, subject, _ := strings.Cut(strings.TrimRight(meta, "\n"), "\x00")
		bc := BundleCommit{SHA: c, Subject: subject, Merge: len(strings.Fields(parents)) > 1}
		raw, err := output(workspace, "diff-tree", "-r", "-z", "-m", "--root", "--no-renames", "--ignore-submodules=none", "--no-commit-id", c)
		if err != nil {
			return nil, err
		}
		recs := strings.Split(strings.TrimSuffix(raw, "\x00"), "\x00")
		if len(recs) == 1 && recs[0] == "" {
			commits = append(commits, bc)
			continue
		}
		if len(recs)%2 != 0 {
			return nil, fmt.Errorf("diff-tree %s: unexpected output", c)
		}
		seen := map[string]int{}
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
				bc.Changes[j].Link = bc.Changes[j].Link || ch.Link
				continue
			}
			seen[path] = len(bc.Changes)
			bc.Changes = append(bc.Changes, ch)
		}
		commits = append(commits, bc)
	}
	return commits, nil
}

// isLink reports whether a git file mode is a symlink or a submodule.
func isLink(mode string) bool { return mode == "120000" || mode == "160000" }
