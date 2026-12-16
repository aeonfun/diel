package gitpub

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// commitPathsRepo is a repo with one commit holding a.txt and d/f.txt, plus
// other.txt the operator has staged but not committed.
func commitPathsRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	global := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(global, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	runOr(t, root, "git", "init", "-q", "-b", "main")
	runOr(t, root, "git", "config", "user.email", "diel@users.noreply.github.com")
	runOr(t, root, "git", "config", "user.name", "diel")
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", "a\n")
	write("d/f.txt", "f\n")
	runOr(t, root, "git", "add", "-A")
	runOr(t, root, "git", "commit", "-q", "-m", "seed")
	write("other.txt", "operator work\n")
	runOr(t, root, "git", "add", "other.txt")
	write("a.txt", "a2\n")
	return root
}

func staged(t *testing.T, root string) string {
	t.Helper()
	s, err := out(root, "diff", "--cached", "--name-only")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestCommitPathsLeavesOtherStagedChanges: only the named paths land in the
// commit, a deleted path's removal included; what the operator staged
// elsewhere stays staged and uncommitted. Commit would have swept it in.
func TestCommitPathsLeavesOtherStagedChanges(t *testing.T) {
	root := commitPathsRepo(t)
	if err := os.RemoveAll(filepath.Join(root, "d")); err != nil {
		t.Fatal(err)
	}
	ok, err := Git{}.CommitPaths(root, []string{"a.txt", "d", "never-there"}, "scoped")
	if err != nil || !ok {
		t.Fatalf("CommitPaths = %v, %v", ok, err)
	}
	files, err := out(root, "show", "--name-status", "--format=", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(files, "M\ta.txt") || !strings.Contains(files, "D\td/f.txt") || strings.Contains(files, "other.txt") {
		t.Fatalf("commit holds:\n%s\nwant a.txt and the d/f.txt deletion only", files)
	}
	if got := staged(t, root); got != "other.txt" {
		t.Fatalf("staged after commit = %q, want the operator's other.txt left staged", got)
	}
	if ok, err := (Git{}).CommitPaths(root, []string{"a.txt"}, "again"); ok || err != nil {
		t.Fatalf("nothing left to commit, got %v, %v", ok, err)
	}
}

// TestCommitPathsUnstagesOnFailure: a commit that fails (no identity, here;
// engine git ignores hooks and signing) returns the error and leaves the
// paths unstaged, not half-staged for the next unrelated commit to pick up.
func TestCommitPathsUnstagesOnFailure(t *testing.T) {
	root := commitPathsRepo(t)
	noIdentity(t, root)
	if err := os.RemoveAll(filepath.Join(root, "d")); err != nil {
		t.Fatal(err)
	}
	ok, err := Git{}.CommitPaths(root, []string{"a.txt", "d"}, "scoped")
	if ok || err == nil || !strings.Contains(err.Error(), "email") {
		t.Fatalf("CommitPaths = %v, %v; want the identity error", ok, err)
	}
	if got := staged(t, root); got != "other.txt" {
		t.Fatalf("staged after a failed commit = %q, want only the operator's other.txt", got)
	}
}

// TestEngineGitIgnoresPlantedHooksAndFSMonitor: a skill can write .git/hooks
// and .git/config in the checkout it runs in. The engine's own commit must run
// neither a planted hook nor a planted core.fsmonitor command, which would
// execute with GH_TOKEN in the environment.
func TestEngineGitIgnoresPlantedHooksAndFSMonitor(t *testing.T) {
	root := commitPathsRepo(t)
	marker := filepath.Join(t.TempDir(), "ran")
	script := "#!/bin/sh\necho ran >> " + marker + "\n"
	hook := filepath.Join(root, ".git", "hooks", "pre-commit")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte(script+"exit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	monitor := filepath.Join(t.TempDir(), "fsmonitor")
	if err := os.WriteFile(monitor, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	runOr(t, root, "git", "config", "core.fsmonitor", monitor)
	// A hooksPath pointing elsewhere is overridden too.
	runOr(t, root, "git", "config", "core.hooksPath", filepath.Dir(hook))
	ok, err := Git{}.CommitPaths(root, []string{"a.txt"}, "scoped")
	if err != nil || !ok {
		t.Fatalf("CommitPaths = %v, %v; a planted hook must not run, let alone block the commit", ok, err)
	}
	if b, err := os.ReadFile(marker); err == nil {
		t.Fatalf("engine git ran a planted command: %q", b)
	}
}

// TestCommitLeavesOperatorStagedFiles: a run's publish commit (Commit, the
// Publisher path) is path-scoped too. A file the operator staged by hand stays
// staged and out of the run's commit, which the run would otherwise push, and a
// directory path commits every change under it, new files included.
func TestCommitLeavesOperatorStagedFiles(t *testing.T) {
	root := commitPathsRepo(t)
	if err := os.WriteFile(filepath.Join(root, "d", "f.txt"), []byte("f2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "d", "new.txt"), []byte("n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ok, err := Git{}.Commit(root, []string{"d", "memory/never-there"}, "diel: run")
	if err != nil || !ok {
		t.Fatalf("Commit = %v, %v", ok, err)
	}
	files, err := out(root, "show", "--name-status", "--format=", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if files != "M\td/f.txt\nA\td/new.txt" {
		t.Fatalf("run commit holds:\n%s\nwant only d/f.txt and d/new.txt", files)
	}
	if got := staged(t, root); got != "other.txt" {
		t.Fatalf("staged after the run commit = %q, want the operator's other.txt left staged", got)
	}
	if st, _ := out(root, "status", "--porcelain", "--", "a.txt"); st != "M a.txt" {
		t.Fatalf("a.txt status = %q, want its unstaged edit left alone", st)
	}
}

// TestCommitPathsDeletionMatchingNewFile: a removed path whose bytes equal a
// new file in the same commit is still committed as a removal. Git's rename
// detection used to list the pair under the new name only, so the deletion was
// left staged and out of the commit (a "choose neither" whose latest.md held
// the same text as another run's variant).
func TestCommitPathsDeletionMatchingNewFile(t *testing.T) {
	root := commitPathsRepo(t)
	if err := os.RemoveAll(filepath.Join(root, "d")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "e.txt"), []byte("f\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ok, err := Git{}.CommitPaths(root, []string{"d/f.txt", "e.txt"}, "move")
	if err != nil || !ok {
		t.Fatalf("CommitPaths = %v, %v", ok, err)
	}
	files, err := out(root, "show", "--name-status", "--no-renames", "--format=", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(files, "D\td/f.txt") || !strings.Contains(files, "A\te.txt") {
		t.Fatalf("commit holds:\n%s\nwant the d/f.txt removal and e.txt", files)
	}
	if got := staged(t, root); got != "other.txt" {
		t.Fatalf("staged after commit = %q, want only the operator's other.txt", got)
	}
}

// TestCoveringPaths: only the caller's paths that hold a change are named to
// `git commit`, a directory covering the files under it.
func TestCoveringPaths(t *testing.T) {
	t.Parallel()
	got := coveringPaths([]string{"memory/logs", "output/x", "memory/events/r.json", "memory/topics"},
		[]string{"memory/events/r.json", "output/x/latest.md", "output/xy/a.md"})
	if strings.Join(got, ",") != "output/x,memory/events/r.json" {
		t.Fatalf("coveringPaths = %v", got)
	}
	if got := coveringPaths([]string{"."}, []string{"a"}); len(got) != 1 {
		t.Fatalf("the workspace root covers everything, got %v", got)
	}
}

// noIdentity makes every commit in root fail: no name or email anywhere, and
// git may not guess one.
func noIdentity(t *testing.T, root string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "EMAIL"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	runOr(t, root, "git", "config", "--unset-all", "user.email")
	runOr(t, root, "git", "config", "--unset-all", "user.name")
	runOr(t, root, "git", "config", "user.useConfigOnly", "true")
}
