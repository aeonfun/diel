package cli

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/channels"
)

// A dead letter Actions queued is requeued on the laptop, but only an Actions
// tick sends it: retry says so instead of promising a local reconcile.
func TestOutboxRetryHintNamesTheDrainer(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	if got := outboxDrainer(channels.OutboxItem{Executor: "actions"}, "local"); got != "actions" {
		t.Fatalf("stamped item drainer = %q", got)
	}
	if got := outboxDrainer(channels.OutboxItem{}, "actions"); got != "actions" {
		t.Fatalf("unstamped item drainer = %q, want the owner", got)
	}
	if h := outboxRetryHint("actions"); !strings.Contains(h, "next Actions tick") || !strings.Contains(h, "pushes it") {
		t.Fatalf("actions hint = %q", h)
	}
	if h := outboxRetryHint("local"); !strings.Contains(h, "reconcile here") {
		t.Fatalf("local hint = %q", h)
	}
}

// A dead letter Actions queued and the laptop requeued reaches Actions only
// through origin: retry commits the move and pushes it.
func TestOutboxRetryPushesTheRequeue(t *testing.T) {
	ws, remote, _ := laptopAndCloud(t)
	for _, kv := range [][2]string{{"GIT_AUTHOR_NAME", "t"}, {"GIT_AUTHOR_EMAIL", "t@example.com"}, {"GIT_COMMITTER_NAME", "t"}, {"GIT_COMMITTER_EMAIL", "t@example.com"}} {
		t.Setenv(kv[0], kv[1])
	}
	const id = "run_20261009T120000Z_watcher_aaaaaa"
	if err := channels.DeadLetter(ws, channels.OutboxItem{RunID: id, Skill: "watcher", Title: "t", Telegram: true, Executor: "actions", Attempts: channels.MaxOutboxAttempts}); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", ws, "add", "memory").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if out, err := exec.Command("git", "-C", ws, "commit", "-qm", "dead letter from actions").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	chdir(t, ws)
	code, stdout := captureStdout(t, func() int { return cmdOutbox([]string{"retry", id}) })
	if code != 0 || !strings.Contains(stdout, "next Actions tick") || !strings.Contains(stdout, "pushed") {
		t.Fatalf("exit %d, stdout %q", code, stdout)
	}
	out, err := exec.Command("git", "-C", remote, "ls-tree", "-r", "--name-only", "HEAD", "memory/outbox").CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if !strings.Contains(string(out), "memory/outbox/"+id+".json") || strings.Contains(string(out), "dead/") {
		t.Fatalf("origin outbox after retry:\n%s", out)
	}
	if st, _ := exec.Command("git", "-C", ws, "status", "--porcelain", "memory/outbox").Output(); len(st) != 0 {
		t.Fatalf("requeue left uncommitted:\n%s", st)
	}
}
