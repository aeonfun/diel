package runner

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func fastGuardRetry(t *testing.T) {
	t.Helper()
	w, e, f := releaseGuardWait, releaseRetryEvery, releaseRetryFor
	releaseGuardWait, releaseRetryEvery, releaseRetryFor = 30*time.Millisecond, 20*time.Millisecond, 3*time.Second
	t.Cleanup(func() { releaseGuardWait, releaseRetryEvery, releaseRetryFor = w, e, f })
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// A release that cannot get the reclaim guard keeps trying, so in the TUI (where
// the process stays alive) the lock is not left to the 60 minute backstop (#582).
func TestRunLockReleaseRetriesWhenTheGuardIsBusy(t *testing.T) {
	fastGuardRetry(t)
	ws := t.TempDir()
	release, ok, err := AcquireRunLock(ws, time.Now())
	if err != nil || !ok {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}
	guard := filepath.Join(ws, ".aeon", "reclaim.lock")
	lockPath := filepath.Join(ws, ".aeon", "run.lock")
	if err := os.Mkdir(guard, 0o700); err != nil {
		t.Fatal(err)
	}

	release()
	if _, err := os.Lstat(lockPath); err != nil {
		t.Fatalf("release removed the lock without the guard: %v", err)
	}

	if err := os.Remove(guard); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the background retry to release the lock", func() bool {
		_, err := os.Lstat(lockPath)
		return os.IsNotExist(err)
	})
}

// The retry stops at the first final outcome, so a lock another run took in the
// meantime is never removed by the old holder's retry.
func TestRunLockReleaseRetryLeavesAnotherRunsLock(t *testing.T) {
	fastGuardRetry(t)
	ws := t.TempDir()
	now := time.Now()
	_, release1, ok, err := AcquireRunLockToken(ws, now.Add(-2*time.Hour))
	if err != nil || !ok {
		t.Fatalf("run1 acquire: ok=%v err=%v", ok, err)
	}
	guard := filepath.Join(ws, ".aeon", "reclaim.lock")
	lockPath := filepath.Join(ws, ".aeon", "run.lock")
	if err := os.Mkdir(guard, 0o700); err != nil {
		t.Fatal(err)
	}
	release1() // guard busy: queues the retry

	if err := os.Remove(guard); err != nil {
		t.Fatal(err)
	}
	// run2 takes the lock, usually by reclaiming it before run1's retry gets the
	// guard. A retry holding the guard at that moment makes run2 try again.
	var token2 string
	var release2 func()
	waitFor(t, "run2 to take the lock", func() bool {
		tok, rel, ok, err := AcquireRunLockToken(ws, now)
		if err != nil {
			t.Fatalf("run2 acquire: %v", err)
		}
		token2, release2 = tok, rel
		return ok
	})
	defer release2()
	releaseRetries.Wait() // run1's retry has reached its final outcome
	dir, err := openLockDir(lockPath)
	if err != nil {
		t.Fatalf("run2's lock is gone: %v", err)
	}
	defer dir.Close()
	if !lockOwnedBy(dir, token2) {
		t.Fatal("run1's retry removed or replaced run2's lock")
	}
}

func lockWithOwner(t *testing.T, ws string) (lockPath, token string) {
	t.Helper()
	tok, _, ok, err := AcquireRunLockToken(ws, time.Now().Add(-3*time.Hour))
	if err != nil || !ok {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}
	return filepath.Join(ws, ".aeon", "run.lock"), tok
}

// The watchdog clears under the reclaim guard and only the lock it judged.
func TestClearJudgedLock(t *testing.T) {
	fastGuardRetry(t)
	t.Run("removes the lock it judged and releases the guard", func(t *testing.T) {
		ws := t.TempDir()
		lockPath, tok := lockWithOwner(t, ws)
		cleared, err := clearJudgedLock(lockPath, tok, lstat(t, lockPath), nil)
		if err != nil || !cleared {
			t.Fatalf("clearJudgedLock = %v, %v, want true, nil", cleared, err)
		}
		if _, err := os.Lstat(lockPath); !os.IsNotExist(err) {
			t.Error("the lock is still there")
		}
		if _, err := os.Lstat(filepath.Join(ws, ".aeon", "reclaim.lock")); !os.IsNotExist(err) {
			t.Error("the reclaim guard was left behind")
		}
	})
	t.Run("leaves a lock another run took", func(t *testing.T) {
		ws := t.TempDir()
		lockPath, tok := lockWithOwner(t, ws)
		// run2 reclaims between the watchdog's judgement and its clear
		token2, release2, ok, err := AcquireRunLockToken(ws, time.Now())
		if err != nil || !ok {
			t.Fatalf("run2 reclaim: ok=%v err=%v", ok, err)
		}
		defer release2()
		cleared, err := clearJudgedLock(lockPath, tok, lstat(t, lockPath), nil)
		if err != nil || cleared {
			t.Fatalf("clearJudgedLock = %v, %v, want false, nil", cleared, err)
		}
		dir, err := openLockDir(lockPath)
		if err != nil || !lockOwnedBy(dir, token2) {
			t.Fatalf("the new run's lock was removed (err=%v)", err)
		}
		dir.Close()
	})
	t.Run("does not remove without the guard", func(t *testing.T) {
		ws := t.TempDir()
		lockPath, tok := lockWithOwner(t, ws)
		if err := os.Mkdir(filepath.Join(ws, ".aeon", "reclaim.lock"), 0o700); err != nil {
			t.Fatal(err)
		}
		cleared, err := clearJudgedLock(lockPath, tok, lstat(t, lockPath), nil)
		if cleared || err == nil {
			t.Fatalf("clearJudgedLock = %v, %v, want false and an error", cleared, err)
		}
		if _, err := os.Lstat(lockPath); err != nil {
			t.Errorf("the lock was removed without the guard: %v", err)
		}
	})
}

// A watchdog pass that cannot clear says so and leaves the lock for the next pass.
func TestWatchdogLeavesTheLockWhenTheGuardIsBusy(t *testing.T) {
	fastGuardRetry(t)
	ws := t.TempDir()
	lockPath, _ := lockWithOwner(t, ws)
	if err := os.Mkdir(filepath.Join(ws, ".aeon", "reclaim.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	dead := func(int) bool { return false }
	res, err := watchdog(ws, time.Now(), time.Minute, func(int) error { return nil }, dead, func(int, string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "none" || !strings.Contains(res.Detail, "retries") {
		t.Fatalf("result = %+v, want none with a retry note", res)
	}
	if _, err := os.Lstat(lockPath); err != nil {
		t.Errorf("the lock was removed: %v", err)
	}
}

func lstat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	st, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// A reclaim guard stamped far in the future would never age, so a release
// could never get it and every later tick would skip (#586). It is broken like
// an old one, by the size of its age either way.
func TestReclaimGuardWithAFutureMtimeIsBroken(t *testing.T) {
	fastGuardRetry(t)
	future := time.Now().AddDate(100, 0, 0)

	t.Run("release", func(t *testing.T) {
		ws := t.TempDir()
		release, ok, err := AcquireRunLock(ws, time.Now())
		if err != nil || !ok {
			t.Fatalf("acquire: ok=%v err=%v", ok, err)
		}
		guard := filepath.Join(ws, ".aeon", "reclaim.lock")
		if err := os.Mkdir(guard, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(guard, future, future); err != nil {
			t.Fatal(err)
		}
		release()
		releaseRetries.Wait()
		if RunLockHeld(ws, time.Now()) {
			t.Fatal("the release left the lock behind a guard dated 100 years ahead")
		}
	})

	t.Run("reclaim", func(t *testing.T) {
		ws := t.TempDir()
		now := time.Now()
		if _, _, ok, err := AcquireRunLockToken(ws, now); err != nil || !ok {
			t.Fatalf("acquire: ok=%v err=%v", ok, err)
		}
		self, _ := os.Hostname()
		writeLockInfo(t, ws, "pid="+strconv.Itoa(deadPID(t))+"\nhost="+self+"\nacquired="+now.Format(time.RFC3339)+"\n")
		guard := filepath.Join(ws, ".aeon", "reclaim.lock")
		if err := os.Mkdir(guard, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(guard, future, future); err != nil {
			t.Fatal(err)
		}
		release, ok, err := AcquireRunLock(ws, now.Add(time.Minute))
		if err != nil || !ok {
			t.Fatalf("workspace wedged by a future guard: ok=%v err=%v", ok, err)
		}
		release()
	})

	t.Run("slight skew is still a live guard", func(t *testing.T) {
		guard := filepath.Join(t.TempDir(), "reclaim.lock")
		if err := os.Mkdir(guard, 0o700); err != nil {
			t.Fatal(err)
		}
		ahead := time.Now().Add(5 * time.Second)
		if err := os.Chtimes(guard, ahead, ahead); err != nil {
			t.Fatal(err)
		}
		if takeReclaimGuard(guard) {
			t.Fatal("a guard a few seconds ahead was broken")
		}
	})
}

// Something at the guard path that is not a directory was not made by the
// engine: it is broken at once, and a link is removed itself, never followed.
func TestReclaimGuardThatIsNotADirectoryIsBroken(t *testing.T) {
	t.Parallel()
	t.Run("file", func(t *testing.T) {
		guard := filepath.Join(t.TempDir(), "reclaim.lock")
		if err := os.WriteFile(guard, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if !takeReclaimGuard(guard) {
			t.Fatal("a file at the guard path blocked the guard")
		}
	})
	t.Run("symlink", func(t *testing.T) {
		target := t.TempDir()
		keep := filepath.Join(target, "keep")
		if err := os.WriteFile(keep, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-time.Hour)
		if err := os.Chtimes(target, old, old); err != nil {
			t.Fatal(err)
		}
		guard := filepath.Join(t.TempDir(), "reclaim.lock")
		if err := os.Symlink(target, guard); err != nil {
			t.Fatal(err)
		}
		if !takeReclaimGuard(guard) {
			t.Fatal("a symlink at the guard path blocked the guard")
		}
		if st, err := os.Lstat(guard); err != nil || !st.IsDir() {
			t.Fatalf("the guard is not a fresh directory: %v", err)
		}
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("breaking the link touched its target: %v", err)
		}
	})
}

// clearJudgedLock compares the directory too, and a lock with no owner token
// and no info (a fresh acquire may be mid-way) is only cleared once it is past
// judgedLockGrace.
func TestClearJudgedLockChecksTheDirectory(t *testing.T) {
	fastGuardRetry(t)
	t.Run("same token in another directory", func(t *testing.T) {
		ws := t.TempDir()
		lockPath := filepath.Join(ws, ".aeon", "run.lock")
		if err := os.MkdirAll(lockPath, 0o700); err != nil {
			t.Fatal(err)
		}
		writeLockOwnerFile(t, lockPath, "tok")
		judged := lstat(t, lockPath)
		if err := os.Rename(lockPath, lockPath+".old"); err != nil { // keeps its inode in use
			t.Fatal(err)
		}
		if err := os.Mkdir(lockPath, 0o700); err != nil {
			t.Fatal(err)
		}
		writeLockOwnerFile(t, lockPath, "tok")
		settleLockDir(t, lockPath)
		if cleared, err := clearJudgedLock(lockPath, "tok", judged, nil); err != nil || cleared {
			t.Fatalf("clearJudgedLock = %v, %v, want false, nil", cleared, err)
		}
		if _, err := os.Lstat(lockPath); err != nil {
			t.Fatalf("a lock in another directory was removed: %v", err)
		}
	})
	t.Run("no token, no info and young", func(t *testing.T) {
		ws := t.TempDir()
		lockPath := filepath.Join(ws, ".aeon", "run.lock")
		if err := os.MkdirAll(lockPath, 0o700); err != nil {
			t.Fatal(err)
		}
		if cleared, err := clearJudgedLock(lockPath, "", lstat(t, lockPath), nil); err != nil || cleared {
			t.Fatalf("young: clearJudgedLock = %v, %v, want false, nil", cleared, err)
		}
		settleLockDir(t, lockPath)
		if cleared, err := clearJudgedLock(lockPath, "", lstat(t, lockPath), nil); err != nil || !cleared {
			t.Fatalf("settled: clearJudgedLock = %v, %v, want true, nil", cleared, err)
		}
	})
}

// overdueLock is a lock acquired three hours ago whose info names pid on this
// host, past any ceiling a test passes.
func overdueLock(t *testing.T, ws string, pid int) (lockPath string) {
	t.Helper()
	lockPath, _ = lockWithOwner(t, ws)
	host, _ := os.Hostname()
	then := time.Now().Add(-3 * time.Hour)
	if err := storeLockInfo(filepath.Join(lockPath, "info"), lockInfo{pid: pid, host: host, acquired: then, renewed: then}); err != nil {
		t.Fatal(err)
	}
	recordHolder(t, ws, pid, "")
	return lockPath
}

// takeOver stands in for a release plus a fresh acquire by another run landing
// while the watchdog is deciding.
func takeOver(t *testing.T, ws, lockPath string) string {
	t.Helper()
	if err := os.RemoveAll(lockPath); err != nil {
		t.Fatal(err)
	}
	tok, _, ok, err := AcquireRunLockToken(ws, time.Now())
	if err != nil || !ok {
		t.Fatalf("takeover acquire: ok=%v err=%v", ok, err)
	}
	return tok
}

func ownedBy(t *testing.T, lockPath, token string) bool {
	t.Helper()
	dir, err := openLockDir(lockPath)
	if err != nil {
		return false
	}
	defer dir.Close()
	return lockOwnedBy(dir, token)
}

// A lock that changes hands while the watchdog decides is left alone, and a
// wedged holder is never killed for a lock it no longer holds.
func TestWatchdogLeavesALockThatChangedHands(t *testing.T) {
	fastGuardRetry(t)
	t.Run("dead holder", func(t *testing.T) {
		ws := t.TempDir()
		lockPath := overdueLock(t, ws, 4242)
		var token2 string
		dead := func(int) bool { token2 = takeOver(t, ws, lockPath); return false }
		res, err := watchdog(ws, time.Now(), time.Minute, failKill, dead, trustHolder)
		if err != nil {
			t.Fatal(err)
		}
		if res.Action != "none" || !strings.Contains(res.Detail, "changed hands") {
			t.Fatalf("res = %+v, want none, changed hands", res)
		}
		if !ownedBy(t, lockPath, token2) {
			t.Fatal("the new run's lock was removed")
		}
	})
	t.Run("wedged holder", func(t *testing.T) {
		ws := t.TempDir()
		lockPath := overdueLock(t, ws, 4242)
		var token2 string
		verify := func(int, string) error { token2 = takeOver(t, ws, lockPath); return nil }
		killed := 0
		res, err := watchdog(ws, time.Now(), time.Minute, func(int) error { killed++; return nil }, aliveAlive, verify)
		if err != nil {
			t.Fatal(err)
		}
		if killed != 0 {
			t.Fatalf("killed the holder of a lock that changed hands (res %+v)", res)
		}
		if res.Action != "none" || !strings.Contains(res.Detail, "changed hands") {
			t.Fatalf("res = %+v, want none, changed hands", res)
		}
		if !ownedBy(t, lockPath, token2) {
			t.Fatal("the new run's lock was removed")
		}
	})
}

// A kill is reported even when the clear after it fails, and the remove error
// is not lost.
func TestWatchdogReportsAKillWhoseClearFailed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes a read-only directory's entries")
	}
	fastGuardRetry(t)
	ws := t.TempDir()
	lockPath := overdueLock(t, ws, 4242)
	t.Cleanup(func() { _ = os.Chmod(lockPath, 0o700) })
	killed := 0
	kill := func(int) error {
		killed++
		return os.Chmod(lockPath, 0o500) // its entries can no longer be removed
	}
	res, err := watchdog(ws, time.Now(), time.Minute, kill, aliveAlive, trustHolder)
	if err != nil {
		t.Fatal(err)
	}
	if killed != 1 || res.Action != "killed-wedged" {
		t.Fatalf("killed=%d res=%+v, want killed-wedged", killed, res)
	}
	if !strings.Contains(res.Detail, "killed wedged run pid 4242") || !strings.Contains(res.Detail, "could not clear the run lock") {
		t.Fatalf("detail = %q, want the kill and the failed clear", res.Detail)
	}
	if _, err := os.Lstat(filepath.Join(ws, ".aeon", "reclaim.lock")); !os.IsNotExist(err) {
		t.Error("the reclaim guard was left behind")
	}
}

// settleLockDir backdates a hand-made lock directory past judgedLockGrace.
func settleLockDir(t *testing.T, dir string) {
	t.Helper()
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
}
