package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// A read-only memory/ used to print a "planned" record for a run never saved,
// then a raw permission error; the check names the folder in one line.
func TestWorkspaceWritableNamesTheFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	ws := t.TempDir()
	if err := WorkspaceWritable(ws); err != nil {
		t.Fatalf("fresh workspace: %v", err)
	}
	events := filepath.Join(ws, "memory", "events")
	if err := os.Chmod(events, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(events, 0o755) })
	err := WorkspaceWritable(ws)
	if err == nil || err.Error() != "cannot write memory/events (permission denied): check the folder's permissions" {
		t.Fatalf("err = %v", err)
	}
	if left, _ := os.ReadDir(filepath.Join(ws, "memory")); len(left) != 1 {
		t.Fatalf("the check left files behind: %v", left)
	}
}

// The lock refusal names the holder: pid, host, since when, and the run.
func TestLockHolderNamesTheRun(t *testing.T) {
	ws := t.TempDir()
	if h := LockHolder(ws); h != "" {
		t.Fatalf("no lock: %q", h)
	}
	_, release, ok, err := AcquireRunLockToken(ws, time.Now())
	if err != nil || !ok {
		t.Fatalf("acquire: %v %v", ok, err)
	}
	defer release()
	if err := ledger.New(ws).Save(&ledger.Record{ID: "run_20261209T000000Z_alpha_abcdef", Skill: "alpha", Status: ledger.StatusRunning, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	h := LockHolder(ws)
	if !strings.Contains(h, "pid ") || !strings.Contains(h, "run run_20261209T000000Z_alpha_abcdef (alpha)") {
		t.Fatalf("holder = %q", h)
	}
}
