package gitpub

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/gitsafe"
)

func TestCommitAndProposeLocalBranch(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	runOr(t, root, "git", "init", "-b", "main")
	runOr(t, root, "git", "config", "user.email", "aeon@users.noreply.github.com")
	runOr(t, root, "git", "config", "user.name", "aeon")
	if err := os.MkdirAll(filepath.Join(root, "memory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "memory", "a.md"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ok, err := Git{}.Commit(root, []string{"memory"}, "aeon: seed")
	if err != nil || !ok {
		t.Fatalf("seed commit %v %v", ok, err)
	}
	if err := os.MkdirAll(filepath.Join(root, "skills", "heartbeat"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "skills", "heartbeat", "SKILL.md"), []byte("propose me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	url, err := Git{}.Propose(root, Proposal{
		Branch: "aeon/evolve-test",
		Title:  "aeon: test proposal",
		Body:   "fixture",
		Paths:  []string{"skills/heartbeat/SKILL.md"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if url != "local:aeon/evolve-test" {
		t.Fatalf("url %s", url)
	}
	branch, err := out(root, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil || branch != "main" {
		t.Fatalf("HEAD %s %v", branch, err)
	}
	if _, err := out(root, "rev-parse", "aeon/evolve-test"); err != nil {
		t.Fatal("proposal branch missing")
	}
}

func TestHeadSHA(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	// A non-repo reports empty, not an error, so a missing checkout never fails a
	// run's snapshot capture.
	if sha, err := (Git{}).HeadSHA(root); err != nil || sha != "" {
		t.Fatalf("non-repo HeadSHA = %q %v, want empty", sha, err)
	}
	runOr(t, root, "git", "init", "-b", "main")
	runOr(t, root, "git", "config", "user.email", "aeon@users.noreply.github.com")
	runOr(t, root, "git", "config", "user.name", "aeon")
	if err := os.WriteFile(filepath.Join(root, "a.md"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := (Git{}).Commit(root, []string{"a.md"}, "seed"); err != nil {
		t.Fatal(err)
	}
	sha, err := (Git{}).HeadSHA(root)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := out(root, "rev-parse", "HEAD")
	if sha != want || len(sha) < 40 {
		t.Fatalf("HeadSHA = %q, want the 40-char HEAD %q", sha, want)
	}
}

// BranchSHA reads the proposal commit Propose built on its branch (the commit it
// pushes), not the primary checkout's HEAD, and errors on a missing branch.
func TestBranchSHAReadsProposalHead(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	runOr(t, root, "git", "init", "-b", "main")
	runOr(t, root, "git", "config", "user.email", "aeon@users.noreply.github.com")
	runOr(t, root, "git", "config", "user.name", "aeon")
	if err := os.WriteFile(filepath.Join(root, "a.md"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := (Git{}).Commit(root, []string{"a.md"}, "seed"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "b.md"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := (Git{}).Propose(root, Proposal{Branch: "aeon/evolve-run_x", Title: "t", Paths: []string{"b.md"}}); err != nil {
		t.Fatal(err)
	}
	sha, err := (Git{}).BranchSHA(root, "aeon/evolve-run_x")
	if err != nil {
		t.Fatal(err)
	}
	want, _ := out(root, "rev-parse", "aeon/evolve-run_x")
	head, _ := out(root, "rev-parse", "HEAD")
	if sha != want || len(sha) != 40 || sha == head {
		t.Fatalf("BranchSHA = %q, want the proposal commit %q (HEAD %q)", sha, want, head)
	}
	if _, err := (Git{}).BranchSHA(root, "aeon/evolve-missing"); err == nil {
		t.Fatal("a missing branch must error")
	}
}

func TestPullWithoutOriginIsNoop(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	runOr(t, root, "git", "init", "-b", "main")
	if err := (Git{}).Pull(root); err != nil {
		t.Fatal(err)
	}
}

func TestGitCommandDisablesInteractiveCredentials(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_GLOBAL", "")
	cmd := gitCommand(context.Background(), t.TempDir(), "status")
	assertCommandEnv(t, cmd, "GIT_TERMINAL_PROMPT", "0")
	assertCommandEnv(t, cmd, "GCM_INTERACTIVE", "never")
}

func TestCommitDisablesDetachedAutoMaintenance(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	runOr(t, root, "git", "init", "-b", "main")
	runOr(t, root, "git", "config", "user.email", "aeon@users.noreply.github.com")
	runOr(t, root, "git", "config", "user.name", "aeon")
	runOr(t, root, "git", "config", "gc.auto", "1")
	if err := os.WriteFile(filepath.Join(root, "a.md"), []byte("seed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runOr(t, root, "git", "add", "a.md")
	runOr(t, root, "git", "commit", "-q", "-m", "seed")

	trace := filepath.Join(t.TempDir(), "trace.json")
	t.Setenv("GIT_TRACE2_EVENT", trace)
	if err := os.WriteFile(filepath.Join(root, "a.md"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, err := (Git{}).Commit(root, []string{"a.md"}, "change"); err != nil || !ok {
		t.Fatalf("commit = %v, %v", ok, err)
	}
	b, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"name":"maintenance"`) {
		t.Fatalf("git commit launched detached auto-maintenance:\n%s", b)
	}
}

func TestGitCommandUsesGHCredentialHelperWhenTokenAvailable(t *testing.T) {
	if _, err := exec.LookPath("gh"); err != nil {
		t.Skip("gh not installed")
	}
	t.Setenv("GH_TOKEN", "test-token")
	cmd := gitCommand(context.Background(), t.TempDir(), "push", "origin", "main")
	want := []string{
		"git",
		"-c", "credential.https://github.com.helper=",
		"-c", "credential.https://github.com.helper=!gh auth git-credential",
	}
	want = append(want, gitsafe.With("push", "origin", "main")...)
	if strings.Join(cmd.Args, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("args = %q, want %q", cmd.Args, want)
	}
}

// When the only token is GH_GLOBAL (neither GH_TOKEN nor GITHUB_TOKEN set), the
// gh helper cannot read it from the ambient env, so gitCommand must inject
// GH_TOKEN into the subprocess environment for gh auth git-credential to work.
func TestGitCommandInjectsGHTokenFromFallback(t *testing.T) {
	if _, err := exec.LookPath("gh"); err != nil {
		t.Skip("gh not installed")
	}
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_GLOBAL", "fallback-token")
	cmd := gitCommand(context.Background(), t.TempDir(), "push", "origin", "main")
	assertCommandEnv(t, cmd, "GH_TOKEN", "fallback-token")
}

// Without gh, the engine still authenticates from its env: the replacement
// helper answers `get` with the token, and neither the token nor the helper's
// answer lands in .git/config or the command line.
func TestGitCommandEnvHelperWithoutGH(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	old := haveGH
	haveGH = func() bool { return false }
	t.Cleanup(func() { haveGH = old })
	t.Setenv("GH_TOKEN", "env-only-token")
	root := t.TempDir()
	runOr(t, root, "git", "init", "-b", "main")

	cmd := gitCommand(context.Background(), root, "credential", "fill")
	cmd.Stdin = strings.NewReader("protocol=https\nhost=github.com\n\n")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("credential fill: %v", err)
	}
	if !strings.Contains(string(out), "username=x-access-token\n") || !strings.Contains(string(out), "password=env-only-token\n") {
		t.Fatalf("credential fill = %q", out)
	}
	if strings.Contains(strings.Join(cmd.Args, " "), "env-only-token") {
		t.Fatalf("token on the command line: %q", cmd.Args)
	}
	cfg, err := os.ReadFile(filepath.Join(root, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfg), "env-only-token") || strings.Contains(string(cfg), "credential") {
		t.Fatalf(".git/config gained a credential:\n%s", cfg)
	}
}

func assertCommandEnv(t *testing.T, cmd *exec.Cmd, key, want string) {
	t.Helper()
	prefix := key + "="
	got := ""
	for _, entry := range cmd.Env {
		if strings.HasPrefix(entry, prefix) {
			got = strings.TrimPrefix(entry, prefix)
		}
	}
	if got != want {
		t.Fatalf("%s = %q, want %q", key, got, want)
	}
}

func TestOriginRepo(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	runOr(t, root, "git", "init", "-b", "main")
	runOr(t, root, "git", "remote", "add", "origin", "git@github.com:aeonfun/aeon-next.git")
	if got := OriginRepo(root); got != "aeonfun/aeon-next" {
		t.Fatalf("got %q", got)
	}
}

func TestProposeRefusesUnrelatedDirty(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	runOr(t, root, "git", "init", "-b", "main")
	runOr(t, root, "git", "config", "user.email", "aeon@users.noreply.github.com")
	runOr(t, root, "git", "config", "user.name", "aeon")
	if err := os.WriteFile(filepath.Join(root, "seed.md"), []byte("s\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ok, err := Git{}.Commit(root, []string{"seed.md"}, "seed")
	if err != nil || !ok {
		t.Fatalf("seed %v %v", ok, err)
	}
	if err := os.MkdirAll(filepath.Join(root, "skills", "heartbeat"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "skills", "heartbeat", "SKILL.md"), []byte("propose me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("operator wip\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = Git{}.Propose(root, Proposal{
		Branch: "aeon/evolve-dirty",
		Title:  "aeon: dirty",
		Paths:  []string{"skills/heartbeat/SKILL.md"},
	})
	if err == nil || !strings.Contains(err.Error(), "README.md") {
		t.Fatalf("want dirty refuse, got %v", err)
	}
	branch, err := out(root, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil || branch != "main" {
		t.Fatalf("HEAD %s %v", branch, err)
	}
}

func runOr(t *testing.T, dir string, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %s", name, args, out)
	}
}
