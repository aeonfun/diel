package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/runner"
)

// laptopAndCloud is a workspace clone with the remote one commit ahead of it
// (pushed by another clone, as the daemon or Actions would), and that tip.
func laptopAndCloud(t *testing.T) (ws, remote, tip string) {
	t.Helper()
	t.Setenv("GITHUB_ACTIONS", "")
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	root := t.TempDir()
	remote = filepath.Join(root, "remote.git")
	git(root, "init", "-q", "--bare", "-b", "main", remote)
	ws = filepath.Join(root, "ws")
	git(root, "clone", "-q", remote, ws)
	git(ws, "checkout", "-q", "-b", "main")
	for rel, body := range map[string]string{
		"aeon.toml":               "version = 1\n[omp]\nbinary = \"omp\"\n[skills.watcher]\nenabled = true\n",
		"skills/watcher/SKILL.md": "# watcher\n",
		".gitignore":              ".aeon/\n",
	} {
		p := filepath.Join(ws, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(ws, "add", "-A")
	git(ws, "commit", "-qm", "init")
	git(ws, "push", "-q", "origin", "main")
	other := filepath.Join(root, "other")
	git(root, "clone", "-q", remote, other)
	if err := os.WriteFile(filepath.Join(other, "later.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(other, "add", "-A")
	git(other, "commit", "-qm", "later")
	git(other, "push", "-q", "origin", "main")
	return ws, remote, git(other, "rev-parse", "HEAD")
}

func headOf(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// aeon pull brings the workspace to the remote tip and pushes nothing.
func TestPullBringsWorkspaceUpToOrigin(t *testing.T) {
	ws, remote, tip := laptopAndCloud(t)
	chdir(t, ws)
	code, stdout := captureStdout(t, cmdPull)
	if code != 0 || !strings.Contains(stdout, "pulled") {
		t.Fatalf("exit %d, stdout %q", code, stdout)
	}
	if got := headOf(t, ws); got != tip {
		t.Fatalf("HEAD %s, want the remote tip %s", got, tip)
	}
	if got := headOf(t, remote); got != tip {
		t.Fatalf("pull moved the remote to %s", got)
	}
	code, stdout = captureStdout(t, cmdPull)
	if code != 0 || !strings.Contains(stdout, "already up to date") {
		t.Fatalf("second pull: exit %d, stdout %q", code, stdout)
	}
}

// aeon run pulls before it runs, so a hand run reads what the daemon and
// Actions published; --no-git skips the pull.
func TestRunPullsFirst(t *testing.T) {
	ws, _, tip := laptopAndCloud(t)
	chdir(t, ws)
	before := headOf(t, ws)
	var head string
	orig := runOne
	runOne = func(ctx context.Context, cfg *config.File, opts runner.Options, deps runner.Deps) (*ledger.Record, error) {
		head = headOf(t, ws)
		return nil, nil
	}
	t.Cleanup(func() { runOne = orig })

	if code := cmdRun([]string{"watcher", "--no-git"}); code != 0 {
		t.Fatalf("run --no-git exit %d", code)
	}
	if head != before {
		t.Fatalf("run --no-git pulled: ran on %s, want the local %s", head, before)
	}
	if code := cmdRun([]string{"watcher"}); code != 0 {
		t.Fatalf("run exit %d", code)
	}
	if head != tip {
		t.Fatalf("run ran on %s, want the pulled remote tip %s", head, tip)
	}
}
