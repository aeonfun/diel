package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/runner"
)

// behindWorkspace is a workspace checkout whose origin has a commit it has not
// pulled, and that commit's id.
func behindWorkspace(t *testing.T) (ws, tip string, git func(dir string, args ...string) string) {
	t.Helper()
	t.Setenv("GITHUB_ACTIONS", "")
	git = func(dir string, args ...string) string {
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
	remote := filepath.Join(root, "remote.git")
	git(root, "init", "-q", "--bare", "-b", "main", remote)
	ws = filepath.Join(root, "ws")
	git(root, "clone", "-q", remote, ws)
	git(ws, "checkout", "-q", "-b", "main")
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(ws, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("aeon.toml", "version = 1\n[omp]\nbinary = \"omp\"\n[skills.watcher]\nenabled = true\n")
	write("skills/watcher/SKILL.md", "# watcher\n")
	write("skills/watcher/skill.toml", "name = \"watcher\"\non = [\"issues\"]\n")
	git(ws, "add", "-A")
	git(ws, "commit", "-qm", "init")
	git(ws, "push", "-q", "origin", "main")

	// Another job pushes state this checkout has not seen.
	other := filepath.Join(root, "other")
	git(root, "clone", "-q", remote, other)
	if err := os.WriteFile(filepath.Join(other, "later.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(other, "add", "-A")
	git(other, "commit", "-qm", "later")
	git(other, "push", "-q", "origin", "main")
	return ws, git(other, "rev-parse", "HEAD"), git
}

// TestRunEventPullsBeforeDispatch: run-event pulls under the run lock before it
// dedupes and runs, as run-due does. Without it a re-run on Actions read the
// dedupe and cron state of its own stale checkout, ran the skill again, and
// then hit a rebase conflict on push. --no-git leaves the checkout alone.
func TestRunEventPullsBeforeDispatch(t *testing.T) {
	for _, noGit := range []bool{false, true} {
		ws, tip, git := behindWorkspace(t)
		before := git(ws, "rev-parse", "HEAD")
		chdir(t, ws)
		t.Setenv("GITHUB_EVENT_NAME", "issues")
		t.Setenv("GITHUB_EVENT_PATH", "")
		t.Setenv("GITHUB_REPOSITORY", "")
		var head string
		orig := runEventDispatch
		runEventDispatch = func(cfg *config.File, names []string, event, action, summary string, eventInput *ledger.RunEvent, opts runner.Options, deps runner.Deps) int {
			head = git(ws, "rev-parse", "HEAD")
			return 0
		}
		t.Cleanup(func() { runEventDispatch = orig })

		var args []string
		want := tip
		if noGit {
			args, want = []string{"--no-git"}, before
		}
		if code := cmdRunEvent(args); code != 0 {
			t.Fatalf("run-event %v exit %d", args, code)
		}
		if head != want {
			t.Fatalf("run-event %v dispatched on %s, want %s (remote tip %s)", args, head, want, tip)
		}
	}
}

// TestRunDueNoGitDoesNotPull: run-due --no-git, like run --no-git, runs on the
// local checkout without pulling.
func TestRunDueNoGitDoesNotPull(t *testing.T) {
	ws, _, git := behindWorkspace(t)
	t.Setenv("AEON_UPDATE_CHECK", "off")
	before := git(ws, "rev-parse", "HEAD")
	chdir(t, ws)
	if code := cmdRunDue([]string{"--no-git"}); code != 0 {
		t.Fatalf("run-due --no-git exit %d", code)
	}
	if head := git(ws, "rev-parse", "HEAD"); head != before {
		t.Fatalf("run-due --no-git pulled: HEAD %s, was %s", head, before)
	}
}
