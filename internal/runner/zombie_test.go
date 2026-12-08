package runner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// startZombie starts a child, kills it, and does not wait on it, so it stays a
// zombie until the returned reap runs.
func startZombie(t *testing.T) (pid int, reap func()) {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot spawn a probe process: %v", err)
	}
	reaped := false
	reap = func() {
		if !reaped {
			reaped = true
			_ = cmd.Wait()
		}
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); reap() })
	pid = cmd.Process.Pid
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !processIsZombie(pid) {
		if time.Now().After(deadline) {
			t.Skip("process state of a killed child cannot be read on this platform")
		}
		time.Sleep(5 * time.Millisecond)
	}
	return pid, reap
}

func TestProcessAliveTreatsAZombieAsGone(t *testing.T) {
	t.Parallel()
	live := exec.Command("sleep", "60")
	if err := live.Start(); err != nil {
		t.Skipf("cannot spawn a probe process: %v", err)
	}
	t.Cleanup(func() { _ = live.Process.Kill(); _ = live.Wait() })
	if !processAlive(live.Process.Pid) {
		t.Error("a running child is not alive")
	}

	zpid, reap := startZombie(t)
	if processAlive(zpid) {
		t.Error("a killed child its parent has not waited on is alive")
	}
	reap()
	if processAlive(zpid) {
		t.Error("a reaped pid is alive")
	}
}

func TestRunLockReclaimsAZombieHolder(t *testing.T) {
	t.Parallel()
	zpid, _ := startZombie(t)
	ws := t.TempDir()
	now := time.Now()
	if err := os.MkdirAll(filepath.Join(ws, ".aeon", "run.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	self, _ := os.Hostname()
	writeLockInfo(t, ws, fmt.Sprintf("pid=%d\nhost=%s\nacquired=%s\n", zpid, self, now.UTC().Format(time.RFC3339)))

	_, release, ok, err := AcquireRunLockToken(ws, now)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("a lock whose holder is an unreaped zombie was not reclaimed")
	}
	release()
}

func TestWatchdogReclaimsAZombieHolderWithoutKilling(t *testing.T) {
	t.Parallel()
	zpid, _ := startZombie(t)
	ws := t.TempDir()
	now := time.Now()
	writeLock(t, ws, zpid, now.Add(-3*time.Hour))
	res, err := watchdog(ws, now, time.Hour, failKill, processAlive, trustHolder)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "reclaimed-stale" {
		t.Fatalf("res %+v; want reclaimed-stale", res)
	}
}
