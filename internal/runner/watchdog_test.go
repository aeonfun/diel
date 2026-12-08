package runner

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func writeLock(t *testing.T, root string, pid int, acquired time.Time) {
	t.Helper()
	dir := filepath.Join(root, ".aeon", "run.lock")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	info := "pid=" + strconv.Itoa(pid) + "\nacquired=" + acquired.UTC().Format(time.RFC3339) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "info"), []byte(info), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestWatchdogNoLock: with no run lock held there is nothing to do.
func TestWatchdogNoLock(t *testing.T) {
	t.Parallel()
	res, err := watchdog(t.TempDir(), time.Now(), time.Hour, failKill, deadAlive, trustHolder)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "none" {
		t.Fatalf("action = %q, want none", res.Action)
	}
}

// TestWatchdogUnderCeiling: a lock younger than the ceiling is a slow-but-live
// run and is left alone.
func TestWatchdogUnderCeiling(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	writeLock(t, root, 4242, now.Add(-10*time.Minute))
	res, err := watchdog(root, now, time.Hour, failKill, aliveAlive, trustHolder)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "none" {
		t.Fatalf("action = %q, want none", res.Action)
	}
	if _, err := os.Stat(filepath.Join(root, ".aeon", "run.lock")); err != nil {
		t.Fatal("a live under-ceiling lock must not be removed")
	}
}

// TestWatchdogKillsWedged: a lock held past the ceiling by a live process is a
// wedged executor: it is killed and the lock cleared.
func TestWatchdogKillsWedged(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	writeLock(t, root, 4242, now.Add(-2*time.Hour))
	recordHolder(t, root, 4242, "")
	killed := 0
	kill := func(pid int) error { killed++; return nil }
	res, err := watchdog(root, now, time.Hour, kill, aliveAlive, trustHolder)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "killed-wedged" || res.PID != 4242 {
		t.Fatalf("res = %+v, want killed-wedged pid 4242", res)
	}
	if killed != 1 {
		t.Fatalf("kill called %d times, want 1", killed)
	}
	if _, err := os.Stat(filepath.Join(root, ".aeon", "run.lock")); !os.IsNotExist(err) {
		t.Fatal("lock must be cleared after killing the wedged run")
	}
}

// TestWatchdogReclaimsStale: a lock held past the ceiling by a process that is
// already gone is just reclaimed, not "killed".
func TestWatchdogReclaimsStale(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	writeLock(t, root, 4242, now.Add(-2*time.Hour))
	res, err := watchdog(root, now, time.Hour, failKill, deadAlive, trustHolder)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "reclaimed-stale" {
		t.Fatalf("action = %q, want reclaimed-stale", res.Action)
	}
	if _, err := os.Stat(filepath.Join(root, ".aeon", "run.lock")); !os.IsNotExist(err) {
		t.Fatal("stale lock must be reclaimed")
	}
}

func failKill(int) error  { return nil }
func aliveAlive(int) bool { return true }
func deadAlive(int) bool  { return false }

// trustHolder accepts any pid as the verified lock holder, for tests about
// what the watchdog does once a holder is verified.
func trustHolder(int, string) error { return nil }

// TestWatchdogNeverKillsForAnotherHost: a lock recorded on another machine names
// a pid that is not the holder here. Past the ceiling it is cleared, and the
// local process with that pid is left alone (#397).
func TestWatchdogNeverKillsForAnotherHost(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	writeLock(t, root, os.Getpid(), now.Add(-2*time.Hour))
	info := filepath.Join(root, ".aeon", "run.lock", "info")
	raw, err := os.ReadFile(info)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(info, append(raw, []byte("host=some-other-runner\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	killed := 0
	res, err := watchdog(root, now, time.Hour, func(int) error { killed++; return nil }, aliveAlive, trustHolder)
	if err != nil {
		t.Fatal(err)
	}
	if killed != 0 || res.Action != "reclaimed-foreign" {
		t.Fatalf("killed=%d res=%+v", killed, res)
	}
	if _, err := os.Stat(filepath.Join(root, ".aeon", "run.lock")); !os.IsNotExist(err) {
		t.Fatal("a foreign lock past the ceiling must be cleared")
	}
}
