package gitpub_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/gitpub"
)

// TestPullAbortsConflictedRebase: Pull has no resolver, so a pull --rebase that
// conflicts used to return the error and leave the checkout mid-rebase, with
// .git/rebase-merge behind and conflict markers in the tree, wedging every later
// git call on that workspace. Pull now aborts the rebase and says so, keeping the
// local commit for the next push to retry.
func TestPullAbortsConflictedRebase(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	local := filepath.Join(root, "local")
	other := filepath.Join(root, "other")

	gitInitBare(t, remote)
	gitClone(t, remote, local)
	gitConfig(t, local)
	writeAndCommit(t, local, "state.txt", "base\n", "base")
	gitPush(t, local)

	// Another checkout edits the same line and publishes first.
	gitClone(t, remote, other)
	gitConfig(t, other)
	writeAndCommit(t, other, "state.txt", "other\n", "other edit")
	gitPush(t, other)

	// The local checkout edits that line too, from the same base, unpushed.
	writeAndCommit(t, local, "state.txt", "local\n", "local edit")
	localCommit := localHead(t, local)

	err := (gitpub.Git{}).Pull(local)
	if err == nil {
		t.Fatal("Pull of a conflicting remote returned nil")
	}
	if !strings.Contains(err.Error(), "rebase aborted") || !strings.Contains(err.Error(), "state.txt") {
		t.Fatalf("want an error naming the aborted rebase and the conflicted path, got %v", err)
	}
	for _, d := range []string{"rebase-merge", "rebase-apply"} {
		if _, serr := os.Stat(filepath.Join(local, ".git", d)); serr == nil {
			t.Fatalf("Pull left a rebase in progress: %s", d)
		}
	}
	if got := localHead(t, local); got != localCommit {
		t.Fatalf("local commit not kept: HEAD %q, want %q", strings.TrimSpace(got), strings.TrimSpace(localCommit))
	}
	if b, rerr := os.ReadFile(filepath.Join(local, "state.txt")); rerr != nil || string(b) != "local\n" {
		t.Fatalf("working tree not restored: %q (%v)", b, rerr)
	}
}

func writeAndCommit(t *testing.T, ws, name, content, msg string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(ws, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, ws, "add", name)
	gitRun(t, ws, "commit", "-q", "-m", msg)
}
