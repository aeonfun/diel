package cli

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// TestSyncWithoutRemoteSaysSo: with no origin there is nothing to push, and
// sync printed "synced" anyway.
func TestSyncWithoutRemoteSaysSo(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.Init(dir, true); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	chdir(t, dir)
	code, stdout := captureStdout(t, cmdSync)
	if code != 0 || strings.Contains(stdout, "synced") || !strings.Contains(stdout, "no git remote") {
		t.Fatalf("exit %d, stdout %q", code, stdout)
	}
}

// status shows, in one line each, what otherwise reaches only a channel:
// dead-lettered notifications (and failed unpublished ingests).
func TestStatusShowsDeadLetters(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.Init(dir, true); err != nil {
		t.Fatal(err)
	}
	if err := channels.DeadLetter(dir, channels.OutboxItem{RunID: "run_x", Skill: "heartbeat", Attempts: 12, LastErr: "telegram: 401"}); err != nil {
		t.Fatal(err)
	}
	chdir(t, dir)
	code, stdout := captureStdout(t, func() int { return cmdStatus(nil) })
	if code != 0 || !strings.Contains(stdout, "warning: 1 notification(s) dead-lettered") {
		t.Fatalf("exit %d, stdout %q", code, stdout)
	}
}
