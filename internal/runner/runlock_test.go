package runner

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// deadPID returns a pid that is guaranteed not to be a live process: a child is
// started and reaped, so its pid is free.
func deadPID(t *testing.T) int {
	t.Helper()
	c := exec.Command("true")
	if err := c.Start(); err != nil {
		c = exec.Command("cmd", "/c", "exit")
		if err := c.Start(); err != nil {
			t.Skipf("cannot spawn a probe process: %v", err)
		}
	}
	pid := c.Process.Pid
	_ = c.Wait()
	return pid
}

func writeLockInfo(t *testing.T, ws, body string) {
	t.Helper()
	p := filepath.Join(ws, ".aeon", "run.lock", "info")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestRunLockExclusive pins the core guarantee: while one run holds the
// workspace lock, a second acquire fails (acquired=false) rather than running
// concurrently and racing the global scope snapshot. Releasing frees it.
func TestRunLockExclusive(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

	release, ok, err := AcquireRunLock(ws, now)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("first acquire should succeed on a fresh workspace")
	}

	if _, ok2, err := AcquireRunLock(ws, now); err != nil {
		t.Fatal(err)
	} else if ok2 {
		t.Fatal("second acquire must fail while the lock is held")
	}

	release()

	release3, ok3, err := AcquireRunLock(ws, now)
	if err != nil {
		t.Fatal(err)
	}
	if !ok3 {
		t.Fatal("acquire after release should succeed")
	}
	release3()
}

// TestRunLockReclaimsStale: a lock left by a crashed process (older than the
// stale window) is reclaimed, so a dead run can never wedge the scheduler
// forever.
func TestRunLockReclaimsStale(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

	release, ok, err := AcquireRunLock(ws, now)
	if err != nil || !ok {
		t.Fatalf("seed acquire: ok=%v err=%v", ok, err)
	}
	_ = release // deliberately do NOT release: simulate a crash.

	// Fresh: still held, second acquire must fail.
	if _, ok2, _ := AcquireRunLock(ws, now); ok2 {
		t.Fatal("a fresh held lock must not be reclaimed")
	}

	// Backdate the lock past the stale window; it is now reclaimable.
	lockPath := filepath.Join(ws, ".aeon", "run.lock")
	old := now.Add(-(runLockStale + time.Minute))
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatal(err)
	}
	release2, ok3, err := AcquireRunLock(ws, now)
	if err != nil {
		t.Fatal(err)
	}
	if !ok3 {
		t.Fatal("a stale lock should be reclaimed")
	}
	release2()
}

// TestRunLockReclaimsDeadHolder: a lock whose recorded holder is a process on
// this host that has exited is reclaimed immediately - not after the 60m stale
// window - so a crashed run does not wedge the workspace for an hour.
func TestRunLockReclaimsDeadHolder(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

	release, ok, err := AcquireRunLock(ws, now)
	if err != nil || !ok {
		t.Fatalf("seed acquire: ok=%v err=%v", ok, err)
	}
	_ = release // simulate a crash: never released.

	self, _ := os.Hostname()
	writeLockInfo(t, ws, fmt.Sprintf("pid=%d\nhost=%s\nacquired=%s\n", deadPID(t), self, now.Format(time.RFC3339)))

	// Same instant - not stale - but the holder is gone, so it is reclaimable.
	release2, ok2, err := AcquireRunLock(ws, now)
	if err != nil {
		t.Fatal(err)
	}
	if !ok2 {
		t.Fatal("a lock held by a dead process on this host must be reclaimed at once")
	}
	release2()
}

// TestRunLockConcurrentReclaimSingleWinner: many acquirers that all see the same
// dead-holder lock must not all reclaim it. Exactly one gets acquired=true; the
// rest back off. A non-atomic reclaim (RemoveAll then Mkdir) would let several
// through and corrupt the shared scope snapshot both runs share.
func TestRunLockConcurrentReclaimSingleWinner(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

	release, ok, err := AcquireRunLock(ws, now)
	if err != nil || !ok {
		t.Fatalf("seed acquire: ok=%v err=%v", ok, err)
	}
	_ = release
	self, _ := os.Hostname()
	writeLockInfo(t, ws, fmt.Sprintf("pid=%d\nhost=%s\nacquired=%s\n", deadPID(t), self, now.Format(time.RFC3339)))

	const racers = 16
	var wg sync.WaitGroup
	var won int64
	rels := make([]func(), racers)
	wg.Add(racers)
	for i := 0; i < racers; i++ {
		go func(i int) {
			defer wg.Done()
			rel, got, e := AcquireRunLock(ws, now)
			if e != nil {
				t.Errorf("racer %d: %v", i, e)
				return
			}
			if got {
				atomic.AddInt64(&won, 1)
				rels[i] = rel
			}
		}(i)
	}
	wg.Wait()

	if won != 1 {
		t.Fatalf("concurrent reclaim of a dead-holder lock: %d winners, want exactly 1", won)
	}
	for _, rel := range rels {
		if rel != nil {
			rel()
		}
	}
}

// TestRunLockStaleReclaimGuardIsBroken: an orphaned reclaim.lock (a process that
// died mid-reclaim) must not block reclamation forever - once it is older than
// reclaimLockStale it is broken and the dead run lock is taken over.
func TestRunLockStaleReclaimGuardIsBroken(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

	release, ok, err := AcquireRunLock(ws, now)
	if err != nil || !ok {
		t.Fatalf("seed acquire: ok=%v err=%v", ok, err)
	}
	_ = release
	self, _ := os.Hostname()
	writeLockInfo(t, ws, fmt.Sprintf("pid=%d\nhost=%s\nacquired=%s\n", deadPID(t), self, now.Format(time.RFC3339)))

	// A leftover reclaim guard blocks the take-over while it is fresh.
	rpath := filepath.Join(ws, ".aeon", "reclaim.lock")
	if err := os.Mkdir(rpath, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, ok2, _ := AcquireRunLock(ws, now); ok2 {
		t.Fatal("a fresh reclaim guard must block reclamation")
	}

	// Backdate it past the stale window; reclamation proceeds.
	old := now.Add(-(reclaimLockStale + time.Second))
	if err := os.Chtimes(rpath, old, old); err != nil {
		t.Fatal(err)
	}
	release2, ok3, err := AcquireRunLock(ws, now)
	if err != nil {
		t.Fatal(err)
	}
	if !ok3 {
		t.Fatal("a stale reclaim guard should be broken and the dead lock reclaimed")
	}
	release2()
}

// TestRunLockKeepsLiveHolder: a lock whose recorded pid is a live process is
// never stolen, even with the dead-holder check in play.
func TestRunLockKeepsLiveHolder(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

	release, ok, err := AcquireRunLock(ws, now)
	if err != nil || !ok {
		t.Fatalf("seed acquire: ok=%v err=%v", ok, err)
	}
	defer release()

	self, _ := os.Hostname()
	writeLockInfo(t, ws, fmt.Sprintf("pid=%d\nhost=%s\nacquired=%s\n", os.Getpid(), self, now.Format(time.RFC3339)))

	if _, ok2, _ := AcquireRunLock(ws, now); ok2 {
		t.Fatal("a lock held by a live process must not be reclaimed")
	}
}

// TestRunLockDeadHolderOtherHostNotReclaimed: on a shared-filesystem workspace,
// a lock written by a process on another host is not reclaimed on pid grounds -
// that pid means nothing here - so only the age backstop applies.
func TestRunLockDeadHolderOtherHostNotReclaimed(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

	release, ok, err := AcquireRunLock(ws, now)
	if err != nil || !ok {
		t.Fatalf("seed acquire: ok=%v err=%v", ok, err)
	}
	_ = release

	writeLockInfo(t, ws, fmt.Sprintf("pid=%d\nhost=some-other-host\nacquired=%s\n", deadPID(t), now.Format(time.RFC3339)))

	if _, ok2, _ := AcquireRunLock(ws, now); ok2 {
		t.Fatal("a lock from another host must not be reclaimed by a local pid check")
	}

	// The age backstop still frees it.
	lockPath := filepath.Join(ws, ".aeon", "run.lock")
	old := now.Add(-(runLockStale + time.Minute))
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatal(err)
	}
	release2, ok3, err := AcquireRunLock(ws, now)
	if err != nil {
		t.Fatal(err)
	}
	if !ok3 {
		t.Fatal("age backstop should still reclaim a cross-host lock")
	}
	release2()
}

// TestRunLockNoInfoNotReclaimed: the brief window after Mkdir and before the
// info file is written must not let a second acquirer steal the lock.
func TestRunLockNoInfoNotReclaimed(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

	release, ok, err := AcquireRunLock(ws, now)
	if err != nil || !ok {
		t.Fatalf("seed acquire: ok=%v err=%v", ok, err)
	}
	_ = release
	if err := os.Remove(filepath.Join(ws, ".aeon", "run.lock", "info")); err != nil {
		t.Fatal(err)
	}

	if _, ok2, _ := AcquireRunLock(ws, now); ok2 {
		t.Fatal("a lock with no readable holder info must not be reclaimed while fresh")
	}
}

// TestRunLockRenewalExtendsLease: a held lock that the live holder keeps renewing
// is never reclaimed, however long it runs. Backdate the lock past the stale
// backstop, then renew: the second acquire must fail because the heartbeat moved
// the lease clock (the directory mtime) forward again.
func TestRunLockRenewalExtendsLease(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

	token, release, ok, err := AcquireRunLockToken(ws, now)
	if err != nil || !ok {
		t.Fatalf("seed acquire: ok=%v err=%v", ok, err)
	}
	_ = release

	// Age the lock well past the backstop, as if the holder had run a long time.
	lockPath := filepath.Join(ws, ".aeon", "run.lock")
	old := now.Add(-(runLockStale + time.Minute))
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatal(err)
	}
	// A live holder renews: the lease is fresh again.
	if err := RenewRunLock(ws, token, now); err != nil {
		t.Fatalf("renew: %v", err)
	}
	if _, ok2, _ := AcquireRunLock(ws, now); ok2 {
		t.Fatal("a renewed lock must not be reclaimed as stale")
	}

	// Without a further renewal it ages out again and is reclaimable.
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatal(err)
	}
	release2, ok3, err := AcquireRunLock(ws, now)
	if err != nil {
		t.Fatal(err)
	}
	if !ok3 {
		t.Fatal("a lock that stopped renewing should reclaim after the backstop")
	}
	release2()
}

// TestRenewRunLockNoLock: renewing when no lock is held is a harmless no-op, so a
// heartbeat goroutine that outlives release never errors or recreates the lock.
func TestRenewRunLockNoLock(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	if err := RenewRunLock(ws, "", time.Now()); err != nil {
		t.Fatalf("renew with no lock should be nil, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, ".aeon", "run.lock")); !os.IsNotExist(err) {
		t.Fatal("renew must not create a lock that was not held")
	}
}

// A workspace that commits .aeon/ carries its run.lock into every fresh
// clone, and a checkout stamps the lock directory's mtime with the checkout
// time. Observed on a real instance: a runner died on 2026-09-27 leaving a lock
// behind, it was committed, and from then on every Actions run failed with
// "another run holds this workspace; retry - a crashed holder is reclaimed on
// the next attempt". It never was: the recorded holder is on another host so
// lockHolderDead declines to judge it, and the mtime backstop restarted at zero
// on each checkout, so the 60m window could never elapse.
func TestRunLockReclaimsLeaseStaleLockWithFreshMtime(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	lockPath := filepath.Join(ws, ".aeon", "run.lock")
	if err := os.MkdirAll(lockPath, 0o700); err != nil {
		t.Fatal(err)
	}
	// A lease three days old, recorded by a process on a host that is not this
	// one - so lockHolderDead cannot rule on it and the age backstop must.
	dead := now.Add(-72 * time.Hour).UTC().Format(time.RFC3339)
	info := "pid=5507\nhost=some-other-runner\nacquired=" + dead + "\nrenewed=" + dead + "\n"
	if err := os.WriteFile(filepath.Join(lockPath, "info"), []byte(info), 0o644); err != nil {
		t.Fatal(err)
	}
	// What a fresh checkout does: the directory looks brand new.
	if err := os.Chtimes(lockPath, now, now); err != nil {
		t.Fatal(err)
	}

	if !lockReclaimable(lockPath, now) {
		t.Fatal("a lock whose recorded lease is 72h old must be reclaimable however fresh its mtime is")
	}
	release, ok, err := AcquireRunLock(ws, now)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("AcquireRunLock refused a lock abandoned three days ago; every run on this workspace would fail forever")
	}
	release()
}

// The mirror case must keep working: a fresh lease does not excuse a stale
// directory, so neither clock alone can keep an abandoned lock alive.
func TestRunLockReclaimsMtimeStaleLockWithFreshLease(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	lockPath := filepath.Join(ws, ".aeon", "run.lock")
	if err := os.MkdirAll(lockPath, 0o700); err != nil {
		t.Fatal(err)
	}
	fresh := now.UTC().Format(time.RFC3339)
	info := "pid=5507\nhost=some-other-runner\nacquired=" + fresh + "\nrenewed=" + fresh + "\n"
	if err := os.WriteFile(filepath.Join(lockPath, "info"), []byte(info), 0o644); err != nil {
		t.Fatal(err)
	}
	old := now.Add(-(runLockStale + time.Minute))
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatal(err)
	}
	if !lockReclaimable(lockPath, now) {
		t.Fatal("a stale directory must still reclaim even when the lease looks fresh")
	}
}

// A live holder keeps both clocks current and is never reclaimed.
func TestRunLockKeepsHolderWithBothClocksFresh(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	lockPath := filepath.Join(ws, ".aeon", "run.lock")
	if err := os.MkdirAll(lockPath, 0o700); err != nil {
		t.Fatal(err)
	}
	recent := now.Add(-renewInterval).UTC().Format(time.RFC3339)
	info := "pid=5507\nhost=some-other-runner\nacquired=" + now.Add(-30*time.Minute).UTC().Format(time.RFC3339) + "\nrenewed=" + recent + "\n"
	if err := os.WriteFile(filepath.Join(lockPath, "info"), []byte(info), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(lockPath, now.Add(-renewInterval), now.Add(-renewInterval)); err != nil {
		t.Fatal(err)
	}
	if lockReclaimable(lockPath, now) {
		t.Fatal("a holder renewing normally must not be reclaimed")
	}
}

// writeLockOwnerFile puts an owner token in a run.lock directory, as a
// reclaim by another run (or a run rewriting it) would leave it.
func writeLockOwnerFile(t *testing.T, lockDir, token string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(lockDir, "owner"), []byte(token+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The sequence from #538. run1's lease goes stale (a laptop asleep past the
// backstop) and run2 reclaims the lock. When run1 wakes and releases, it must
// not delete run2's lock: a fourth acquire would then run beside run2.
func TestRunLockReleaseAfterStaleReclaimKeepsTheNewLock(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Now()
	lockPath := filepath.Join(ws, ".aeon", "run.lock")

	release1, ok, err := AcquireRunLock(ws, now.Add(-2*time.Hour))
	if err != nil || !ok {
		t.Fatalf("run1 acquire: ok=%v err=%v", ok, err)
	}
	release2, ok, err := AcquireRunLock(ws, now)
	if err != nil || !ok {
		t.Fatalf("run2 should reclaim a lease two hours old: ok=%v err=%v", ok, err)
	}
	owner2, err := os.ReadFile(filepath.Join(lockPath, "owner"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := AcquireRunLock(ws, now); ok {
		t.Fatal("run3 acquired while run2 holds the lock")
	}

	release1()

	if _, ok, _ := AcquireRunLock(ws, now); ok {
		t.Fatal("run4 acquired after run1's release: run1 removed run2's lock")
	}
	if got, err := os.ReadFile(filepath.Join(lockPath, "owner")); err != nil || string(got) != string(owner2) {
		t.Fatalf("run2's owner file after run1's release = %q, %v; want %q", got, err, owner2)
	}

	release2()
	release5, ok, err := AcquireRunLock(ws, now)
	if err != nil || !ok {
		t.Fatalf("run2's own release must free the lock: ok=%v err=%v", ok, err)
	}
	release5()
}

// A run can overwrite or delete run.lock/owner. The release still removes the
// lock when run.lock is the directory this acquisition created, so a live
// process (the TUI) does not wait for the 60 minute backstop (#587).
func TestRunLockReleaseRemovesItsOwnLockWithADamagedOwner(t *testing.T) {
	t.Parallel()
	for name, damage := range map[string]func(t *testing.T, lockPath string){
		"overwritten": func(t *testing.T, lockPath string) { writeLockOwnerFile(t, lockPath, "x") },
		"deleted": func(t *testing.T, lockPath string) {
			if err := os.Remove(filepath.Join(lockPath, "owner")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			ws := t.TempDir()
			now := time.Now()
			release, ok, err := AcquireRunLock(ws, now)
			if err != nil || !ok {
				t.Fatalf("acquire: ok=%v err=%v", ok, err)
			}
			lockPath := filepath.Join(ws, ".aeon", "run.lock")
			damage(t, lockPath)

			release()

			if RunLockHeld(ws, now) {
				t.Fatal("lock still held by this live process after its own release")
			}
			if _, err := os.Lstat(lockPath); !os.IsNotExist(err) {
				t.Fatalf("run.lock left after release (lstat err %v)", err)
			}
		})
	}
}

// A run can replace run.lock with a symlink. The release removes the link
// itself, never what it points at (#587).
func TestRunLockReleaseRemovesASymlinkAtTheLock(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	release, ok, err := AcquireRunLock(ws, time.Now())
	if err != nil || !ok {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}
	lockPath := filepath.Join(ws, ".aeon", "run.lock")
	target := t.TempDir()
	keep := filepath.Join(target, "keep")
	if err := os.WriteFile(keep, []byte("do not touch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(lockPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, lockPath); err != nil {
		t.Fatal(err)
	}

	release()

	if _, err := os.Lstat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("symlink left at run.lock after release (lstat err %v)", err)
	}
	if b, err := os.ReadFile(keep); err != nil || string(b) != "do not touch\n" {
		t.Fatalf("the release touched the link's target: %q, %v", b, err)
	}
}

// A lock another run took is a different directory, so a damaged owner file
// there does not make it look like the old holder's: run1's late release
// leaves run2's lock.
func TestRunLockReleaseLeavesAnotherRunsLockWithADamagedOwner(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Now()
	release1, ok, err := AcquireRunLock(ws, now.Add(-2*time.Hour))
	if err != nil || !ok {
		t.Fatalf("run1 acquire: ok=%v err=%v", ok, err)
	}
	release2, ok, err := AcquireRunLock(ws, now)
	if err != nil || !ok {
		t.Fatalf("run2 should reclaim a lease two hours old: ok=%v err=%v", ok, err)
	}
	defer release2()
	lockPath := filepath.Join(ws, ".aeon", "run.lock")
	writeLockOwnerFile(t, lockPath, "x")

	release1()

	if _, err := os.Lstat(lockPath); err != nil {
		t.Fatalf("run1's release removed run2's lock: %v", err)
	}
	if _, ok, _ := AcquireRunLock(ws, now); ok {
		t.Fatal("run3 acquired beside run2 after run1's release")
	}
}

// The release checks ownership under the reclaim guard. While it cannot get
// the guard it never removes the lock unchecked: it retries in the background
// (#582), and once the retry window passes with the guard still busy it gives
// up and leaves the lock to lockHolderDead or the stale backstop.
func TestRunLockReleaseWithoutTheGuardRetriesThenLeavesTheLock(t *testing.T) {
	fastGuardRetry(t)
	releaseRetryFor = 200 * time.Millisecond
	ws := t.TempDir()
	release, ok, err := AcquireRunLock(ws, time.Now())
	if err != nil || !ok {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}
	guard := filepath.Join(ws, ".aeon", "reclaim.lock")
	if err := os.Mkdir(guard, 0o700); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(ws, ".aeon", "run.lock")

	release()
	if _, err := os.Lstat(lockPath); err != nil {
		t.Fatalf("release removed the lock without the reclaim guard: %v", err)
	}
	releaseRetries.Wait() // the retry ends with the guard still busy

	if _, err := os.Lstat(lockPath); err != nil {
		t.Fatalf("the retry removed the lock without the reclaim guard: %v", err)
	}
	if _, err := os.Lstat(guard); err != nil {
		t.Fatalf("the retry broke a live guard: %v", err)
	}
	if err := os.Remove(guard); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if _, err := os.Lstat(lockPath); err != nil {
		t.Fatalf("a release retry was still running after its window: %v", err)
	}
}

// A renewal for a lock that another run has since taken writes nothing and
// reports errLockNotOwned, even when that run is in this same process (the
// TUI), where a pid check alone passes; the renewer then stops.
func TestRunLockRenewWithAForeignOwnerDoesNotWrite(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Now()
	lockPath := filepath.Join(ws, ".aeon", "run.lock")
	infoPath := filepath.Join(lockPath, "info")

	token1, _, ok, err := AcquireRunLockToken(ws, now.Add(-2*time.Hour))
	if err != nil || !ok {
		t.Fatalf("run1 acquire: ok=%v err=%v", ok, err)
	}
	token2, release2, ok, err := AcquireRunLockToken(ws, now)
	if err != nil || !ok {
		t.Fatalf("run2 reclaim: ok=%v err=%v", ok, err)
	}
	defer release2()
	if token1 == token2 || token1 == "" {
		t.Fatalf("tokens %q and %q, want two distinct ones", token1, token2)
	}
	before, err := os.ReadFile(infoPath)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Lstat(lockPath)
	if err != nil {
		t.Fatal(err)
	}

	later := now.Add(10 * time.Minute)
	if err := RenewRunLock(ws, token1, later); !errors.Is(err, errLockNotOwned) {
		t.Fatalf("RenewRunLock with run1's token = %v, want errLockNotOwned", err)
	}
	if err := renewLiveLock(ws, token1, later); !errors.Is(err, errLockNotOwned) {
		t.Fatalf("renewLiveLock with run1's token = %v, want errLockNotOwned", err)
	}
	if after, _ := os.ReadFile(infoPath); string(after) != string(before) {
		t.Fatalf("run1's renewal rewrote run2's info:\n%s\nwas\n%s", after, before)
	}
	if st2, err := os.Lstat(lockPath); err != nil || !st2.ModTime().Equal(st.ModTime()) {
		t.Fatalf("run1's renewal touched run2's lock directory: %v", err)
	}

	// The renewer ends on its first tick against the foreign lock.
	ticks := make(chan time.Time, 1)
	ticks <- later
	exited := make(chan struct{})
	go func() { renewLoop(ws, token1, ticks, make(chan struct{})); close(exited) }()
	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		t.Fatal("the renewer kept running against another run's lock")
	}

	// run2 still renews its own lock.
	if err := RenewRunLock(ws, token2, later); err != nil {
		t.Fatalf("run2 renewing its own lock: %v", err)
	}
	if _, _, _, ren := readLockInfo(infoPath); !ren.Equal(later.Truncate(time.Second)) {
		t.Fatalf("run2's lease renewed = %v, want %v", ren, later.Truncate(time.Second))
	}
}

// The renewer of the lock's real owner keeps going after a tick.
func TestRenewLoopKeepsRenewingItsOwnLock(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	token, release, ok, err := AcquireRunLockToken(ws, time.Now())
	if err != nil || !ok {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}
	defer release()
	ticks := make(chan time.Time, 1)
	ticks <- time.Now()
	done, exited := make(chan struct{}), make(chan struct{})
	go func() { renewLoop(ws, token, ticks, done); close(exited) }()
	select {
	case <-exited:
		t.Fatal("the renewer stopped on its own lock")
	case <-time.After(200 * time.Millisecond):
	}
	close(done)
	<-exited
}
