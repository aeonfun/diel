package tui

import (
	"os/exec"
	"strings"
	"testing"
)

// TestSyncWithoutRemoteSaysSo: /sync in a workspace with no origin reported
// "synced" for a push that never happened.
func TestSyncWithoutRemoteSaysSo(t *testing.T) {
	m := newReactModel(t)
	if out, err := exec.Command("git", "-C", m.cfg.WorkspaceDir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	a, ok := syncCmd(m.cfg)().(actionMsg)
	if !ok || a.isErr || a.status == "synced" || !strings.Contains(a.status, "no git remote") {
		t.Fatalf("sync = %+v", a)
	}
}
