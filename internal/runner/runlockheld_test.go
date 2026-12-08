package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestRunLockHeld: the advisory check agrees with AcquireRunLock without taking
// the lock. No lock is free, a live holder is held, and a dead or stale holder
// counts as free (an acquire would reclaim it). The check never creates,
// removes, or reclaims the lock.
func TestRunLockHeld(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Now()
	if RunLockHeld(ws, now) {
		t.Fatal("no lock: must not report held")
	}
	if _, err := os.Stat(filepath.Join(ws, ".aeon")); !os.IsNotExist(err) {
		t.Fatalf("the check must not create .aeon: %v", err)
	}
	release, ok, err := AcquireRunLock(ws, now)
	if err != nil || !ok {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}
	defer release()
	if !RunLockHeld(ws, now) {
		t.Fatal("a live holder must report held")
	}
	if RunLockHeld(ws, now.Add(runLockStale+time.Minute)) {
		t.Fatal("a lock past the stale backstop is reclaimable, so not held")
	}
	self, _ := os.Hostname()
	writeLockInfo(t, ws, fmt.Sprintf("pid=%d\nhost=%s\nacquired=%s\n", deadPID(t), self, now.Format(time.RFC3339)))
	if RunLockHeld(ws, now) {
		t.Fatal("a dead holder on this host is reclaimable, so not held")
	}
	if _, err := os.Stat(filepath.Join(ws, ".aeon", "run.lock")); err != nil {
		t.Fatalf("the check must not remove the lock: %v", err)
	}
}
