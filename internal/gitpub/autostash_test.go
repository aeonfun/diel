package gitpub_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/gitpub"
)

// autostashFixture is the two-clone setup of #514: local and other share a
// base on origin, other then publishes an edit to state.txt.
type autostashFixture struct {
	remote, local, other string
}

func newAutostashFixture(t *testing.T) autostashFixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	f := autostashFixture{
		remote: filepath.Join(root, "remote.git"),
		local:  filepath.Join(root, "local"),
		other:  filepath.Join(root, "other"),
	}
	gitInitBare(t, f.remote)
	gitClone(t, f.remote, f.local)
	gitConfig(t, f.local)
	writeAndCommit(t, f.local, "state.txt", "line1\nbase\nline3\n", "base")
	writeAndCommit(t, f.local, "notes.txt", "notes\n", "notes")
	gitPush(t, f.local)

	gitClone(t, f.remote, f.other)
	gitConfig(t, f.other)
	writeAndCommit(t, f.other, "state.txt", "line1\nUPSTREAM\nline3\n", "upstream edit")
	gitPush(t, f.other)
	return f
}

// worktreeState is what a pull that gave up must leave exactly as it was.
type worktreeState struct {
	head, status, stashes, state string
}

func captureState(t *testing.T, ws string) worktreeState {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(ws, "state.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return worktreeState{
		head:    localHead(t, ws),
		status:  gitOut(t, ws, "status", "--porcelain"),
		stashes: gitOut(t, ws, "stash", "list", "--format=%H %gs"),
		state:   string(b),
	}
}

func assertRestored(t *testing.T, err error, ws string, before worktreeState) {
	t.Helper()
	if err == nil {
		t.Fatal("a pull whose autostash conflicted returned nil")
	}
	if !strings.Contains(err.Error(), "state.txt") || !strings.Contains(err.Error(), "conflict with origin") {
		t.Fatalf("want an error naming state.txt and the conflict, got %v", err)
	}
	after := captureState(t, ws)
	if strings.Contains(after.state, "<<<<<<<") || strings.Contains(after.state, ">>>>>>>") {
		t.Fatalf("conflict markers left in state.txt:\n%s", after.state)
	}
	if after != before {
		t.Fatalf("pre-pull state not restored:\n got %+v\nwant %+v", after, before)
	}
	if left := gitOut(t, ws, "diff", "--name-only", "--diff-filter=U"); left != "" {
		t.Fatalf("unmerged paths left: %q", left)
	}
}

// TestPullResolvingRestoresDirtyTreeOnAutostashConflict: git pull --rebase
// --autostash exits 0 when the stashed edit cannot be re-applied, leaving
// conflict markers and the edit in stash@{0}. PullResolving used to report
// that as success (#514); it now puts the checkout back as it was and errors.
func TestPullResolvingRestoresDirtyTreeOnAutostashConflict(t *testing.T) {
	t.Parallel()
	f := newAutostashFixture(t)
	// The uncommitted edit to the line origin changed, plus a staged new file,
	// whose staged state must come back too.
	if err := os.WriteFile(filepath.Join(f.local, "state.txt"), []byte("line1\nLOCAL-DIRTY\nline3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.local, "staged.txt"), []byte("staged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, f.local, "add", "staged.txt")
	before := captureState(t, f.local)

	err := (gitpub.Git{}).PullResolving(f.local, nil)
	assertRestored(t, err, f.local, before)
	if before.state != "line1\nLOCAL-DIRTY\nline3\n" {
		t.Fatalf("local edit lost: %q", before.state)
	}
}

// TestPullResolvingKeepsUnrelatedUserStash: a stash the operator made by hand
// sits under the autostash; restoring pops only git's autostash and leaves the
// operator's entry in place.
func TestPullResolvingKeepsUnrelatedUserStash(t *testing.T) {
	t.Parallel()
	f := newAutostashFixture(t)
	if err := os.WriteFile(filepath.Join(f.local, "notes.txt"), []byte("parked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, f.local, "stash", "push", "-q", "-m", "operator parked notes")
	if err := os.WriteFile(filepath.Join(f.local, "state.txt"), []byte("line1\nLOCAL-DIRTY\nline3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := captureState(t, f.local)
	if !strings.Contains(before.stashes, "operator parked notes") {
		t.Fatalf("fixture: operator stash missing: %q", before.stashes)
	}

	err := (gitpub.Git{}).Pull(f.local)
	assertRestored(t, err, f.local, before)
}

// TestPushResolvingRefusesAutostashConflict: the publish path pulls before it
// pushes. A conflicted autostash must not be pushed (it would publish the
// markers, or the run's commit on top of a tree holding them): the push is
// refused, the checkout restored, and origin left where it was.
func TestPushResolvingRefusesAutostashConflict(t *testing.T) {
	t.Parallel()
	f := newAutostashFixture(t)
	// A run's own commit, not on origin yet, on a file origin did not touch.
	writeAndCommit(t, f.local, "notes.txt", "run output\n", "run commit")
	if err := os.WriteFile(filepath.Join(f.local, "state.txt"), []byte("line1\nLOCAL-DIRTY\nline3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := captureState(t, f.local)
	originBefore := gitOut(t, f.remote, "rev-parse", "main")

	err := (gitpub.Git{}).PushResolving(f.local, nil)
	assertRestored(t, err, f.local, before)
	if got := gitOut(t, f.remote, "rev-parse", "main"); got != originBefore {
		t.Fatalf("origin moved: %q, want %q", got, originBefore)
	}
	if strings.Contains(gitOut(t, f.remote, "show", "main:state.txt"), "<<<<<<<") {
		t.Fatal("conflict markers pushed to origin")
	}
}

// TestPullResolvingRestoresAfterSettledRebase: the resolver settles a conflict
// in a local commit, then the autostash re-applied at the end of the rebase
// conflicts on a dirty file. The checkout goes back to before the pull (local
// commit and edit kept) rather than keeping half the result with markers.
func TestPullResolvingRestoresAfterSettledRebase(t *testing.T) {
	t.Parallel()
	f := newAutostashFixture(t)
	writeAndCommit(t, f.other, "notes.txt", "upstream notes\n", "upstream notes")
	gitPush(t, f.other)
	writeAndCommit(t, f.local, "notes.txt", "local notes\n", "local notes")
	if err := os.WriteFile(filepath.Join(f.local, "state.txt"), []byte("line1\nLOCAL-DIRTY\nline3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := captureState(t, f.local)
	resolved := false
	resolve := func(ws string, conflicted []string) error {
		resolved = true
		return os.WriteFile(filepath.Join(ws, "notes.txt"), []byte("merged notes\n"), 0o644)
	}

	err := (gitpub.Git{}).PullResolving(f.local, resolve)
	if !resolved {
		t.Fatal("fixture: the resolver was never called")
	}
	assertRestored(t, err, f.local, before)
}

// TestPullResolvingDirtyTreeWithoutConflictStillPulls: a dirty edit origin did
// not touch is stashed, the pull lands, and the edit comes back as before.
func TestPullResolvingDirtyTreeWithoutConflictStillPulls(t *testing.T) {
	t.Parallel()
	f := newAutostashFixture(t)
	if err := os.WriteFile(filepath.Join(f.local, "notes.txt"), []byte("dirty notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := (gitpub.Git{}).PullResolving(f.local, nil); err != nil {
		t.Fatalf("PullResolving: %v", err)
	}
	if got, want := localHead(t, f.local), gitOut(t, f.remote, "rev-parse", "main"); got != want {
		t.Fatalf("HEAD %q, want origin %q", got, want)
	}
	if b, _ := os.ReadFile(filepath.Join(f.local, "notes.txt")); string(b) != "dirty notes\n" {
		t.Fatalf("dirty edit lost: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(f.local, "state.txt")); string(b) != "line1\nUPSTREAM\nline3\n" {
		t.Fatalf("upstream edit not pulled: %q", b)
	}
	if s := gitOut(t, f.local, "stash", "list"); s != "" {
		t.Fatalf("stash list not empty: %q", s)
	}
}
