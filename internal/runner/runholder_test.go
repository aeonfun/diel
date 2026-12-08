package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/daemon"
	"github.com/aeonfun/aeon-next/internal/sandbox"
)

// recordHolder writes the engine's holder record for the run.lock in ws,
// naming pid, the way an acquire by that process would. A hand-made lock
// without an owner token gets one.
func recordHolder(t *testing.T, ws string, pid int, started string) {
	t.Helper()
	dir, err := openLockDir(filepath.Join(ws, ".aeon", "run.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	tok := readLockOwnerAt(dir)
	if tok == "" {
		if tok, err = writeLockOwner(dir); err != nil {
			t.Fatal(err)
		}
	}
	host, _ := os.Hostname()
	if err := writeHolderRecord(ws, dir, holderRecord{token: tok, pid: pid, host: host, started: started}); err != nil {
		t.Fatal(err)
	}
}

// startLockHolderHelper starts a live process from this test binary, the
// stand-in for another aeon process (another workspace's run, the TUI):
// it passes verifyRunHolder when named with its real start time.
func startLockHolderHelper(t *testing.T) (pid int, started string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestLockHolderHelperProcess$")
	cmd.Env = append(os.Environ(), "AEON_LOCK_HOLDER_HELPER=1", "AEON_OMP_PATH="+filepath.Join(t.TempDir(), "no-omp"))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Wait() })
	pid = cmd.Process.Pid
	if started, err = processStartToken(pid); err != nil {
		t.Fatalf("processStartToken(%d): %v", pid, err)
	}
	if err := verifyRunHolder(pid, started); err != nil {
		t.Fatalf("the helper does not verify as a run of this binary: %v", err)
	}
	return pid, started
}

// overdueInfo makes the info in ws's run.lock name pid, with its real start
// time, two hours past its step deadline: what a run can write there.
func overdueInfo(t *testing.T, ws string, pid int, started string, now time.Time) {
	t.Helper()
	host, _ := os.Hostname()
	if err := storeLockInfo(filepath.Join(ws, ".aeon", "run.lock", "info"), lockInfo{
		pid: pid, host: host, acquired: now.Add(-3 * time.Hour), renewed: now.Add(-3 * time.Hour),
		deadline: now.Add(-2 * time.Hour), started: started,
	}); err != nil {
		t.Fatal(err)
	}
}

func readOwner(t *testing.T, ws string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(ws, ".aeon", "run.lock", "owner"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(raw))
}

// #537: a run can write run.lock/info (and owner, and run.lock itself) to name
// another live aeon process, which passes the kernel check. The watchdog
// takes the pid to kill only from the engine's holder record for this very
// lock, so that process is never signalled.
func TestWatchdogNeverKillsAnotherEngineProcessARunNames(t *testing.T) {
	t.Parallel()
	victim, started := startLockHolderHelper(t)
	now := time.Now()
	check := func(t *testing.T, ws string) WatchdogResult {
		t.Helper()
		var killed []int
		kill := func(p int) error { killed = append(killed, p); return nil }
		res, err := watchdog(ws, now, time.Hour, kill, processAlive, verifyRunHolder)
		if err != nil {
			t.Fatal(err)
		}
		if len(killed) != 0 || res.Action != "none" {
			t.Fatalf("killed %v, res %+v; want pid %d left alone", killed, res, victim)
		}
		if _, err := os.Lstat(filepath.Join(ws, ".aeon", "run.lock")); err != nil {
			t.Fatalf("the lock was cleared: %v", err)
		}
		return res
	}

	t.Run("info rewritten under a genuine lock", func(t *testing.T) {
		ws := t.TempDir()
		_, release, ok, err := AcquireRunLockToken(ws, now.Add(-3*time.Hour))
		if err != nil || !ok {
			t.Fatalf("acquire: ok=%v err=%v", ok, err)
		}
		defer release()
		overdueInfo(t, ws, victim, started, now)
		// The record names the real holder (this process), whatever info says.
		if res := check(t, ws); res.PID != os.Getpid() {
			t.Fatalf("res %+v; want the recorded holder %d, not info's pid", res, os.Getpid())
		}
	})

	t.Run("a lock a run made, with no record", func(t *testing.T) {
		ws := t.TempDir()
		if err := os.MkdirAll(filepath.Join(ws, ".aeon", "run.lock"), 0o700); err != nil {
			t.Fatal(err)
		}
		writeLockOwnerFile(t, filepath.Join(ws, ".aeon", "run.lock"), "0123456789abcdef0123456789abcdef")
		overdueInfo(t, ws, victim, started, now)
		if res := check(t, ws); !res.Unverified || !strings.Contains(res.Detail, "no record") {
			t.Fatalf("res %+v; want unverified, no record", res)
		}
	})

	t.Run("another workspace's genuine record and token", func(t *testing.T) {
		// The victim really holds workspace other's lock; a run in ws copies
		// that lock's owner token and names the victim.
		other := t.TempDir()
		if err := os.MkdirAll(filepath.Join(other, ".aeon", "run.lock"), 0o700); err != nil {
			t.Fatal(err)
		}
		recordHolder(t, other, victim, started)
		ws := t.TempDir()
		if err := os.MkdirAll(filepath.Join(ws, ".aeon", "run.lock"), 0o700); err != nil {
			t.Fatal(err)
		}
		writeLockOwnerFile(t, filepath.Join(ws, ".aeon", "run.lock"), readOwner(t, other))
		overdueInfo(t, ws, victim, started, now)
		check(t, ws)
	})

	t.Run("run.lock replaced, owner token copied", func(t *testing.T) {
		// The record is this workspace's and its token matches, but it is for
		// the directory the engine made, not the one a run put in its place.
		ws := t.TempDir()
		lockPath := filepath.Join(ws, ".aeon", "run.lock")
		if err := os.MkdirAll(lockPath, 0o700); err != nil {
			t.Fatal(err)
		}
		recordHolder(t, ws, victim, started)
		keep, err := os.Open(lockPath) // keeps the old inode from being reused
		if err != nil {
			t.Fatal(err)
		}
		defer keep.Close()
		tok := readOwner(t, ws)
		if err := os.RemoveAll(lockPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(lockPath, 0o700); err != nil {
			t.Fatal(err)
		}
		writeLockOwnerFile(t, lockPath, tok)
		overdueInfo(t, ws, victim, started, now)
		check(t, ws)
	})
}

// A genuinely wedged holder is still killed: the record the engine wrote names
// it, for this lock, and the kernel verifies it. The lock and the record are
// cleared after.
func TestWatchdogKillsAWedgedHolderItsRecordNames(t *testing.T) {
	t.Parallel()
	holder, started := startLockHolderHelper(t)
	ws := t.TempDir()
	now := time.Now()
	if err := os.MkdirAll(filepath.Join(ws, ".aeon", "run.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	recordHolder(t, ws, holder, started)
	overdueInfo(t, ws, holder, started, now)
	var killed []int
	kill := func(p int) error { killed = append(killed, p); return nil }
	res, err := watchdog(ws, now, time.Hour, kill, processAlive, verifyRunHolder)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "killed-wedged" || !reflect.DeepEqual(killed, []int{holder}) {
		t.Fatalf("killed %v, res %+v; want killed-wedged pid %d", killed, res, holder)
	}
	if _, err := os.Lstat(filepath.Join(ws, ".aeon", "run.lock")); !os.IsNotExist(err) {
		t.Error("the wedged holder's lock was not cleared")
	}
	if _, ok := readHolderRecord(ws); ok {
		t.Error("the cleared lock's holder record was left behind")
	}
}

// A record left from an older lock (a release that never ran its cleanup)
// names nothing for the lock there now: another owner token means no kill.
func TestWatchdogIgnoresAStaleHolderRecord(t *testing.T) {
	t.Parallel()
	victim, started := startLockHolderHelper(t)
	ws := t.TempDir()
	now := time.Now()
	lockPath := filepath.Join(ws, ".aeon", "run.lock")
	if err := os.MkdirAll(lockPath, 0o700); err != nil {
		t.Fatal(err)
	}
	recordHolder(t, ws, victim, started)
	path, err := holderRecordPath(ws)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(lockPath); err != nil {
		t.Fatal(err)
	}
	_, release, ok, err := AcquireRunLockToken(ws, now.Add(-3*time.Hour))
	if err != nil || !ok {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}
	defer release()
	if err := os.WriteFile(path, stale, 0o600); err != nil {
		t.Fatal(err)
	}
	overdueInfo(t, ws, victim, started, now)
	var killed []int
	kill := func(p int) error { killed = append(killed, p); return nil }
	res, err := watchdog(ws, now, time.Hour, kill, processAlive, verifyRunHolder)
	if err != nil {
		t.Fatal(err)
	}
	if len(killed) != 0 || res.Action != "none" || !res.Unverified {
		t.Fatalf("killed %v, res %+v; want left alone, unverified", killed, res)
	}
}

// An acquire writes the record for its own lock, and its release removes it.
// A release whose lock another run reclaimed leaves that run's record alone.
func TestRunLockHolderRecordFollowsTheLock(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	tok, release, ok, err := AcquireRunLockToken(ws, time.Now())
	if err != nil || !ok {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}
	st, err := os.Lstat(filepath.Join(ws, ".aeon", "run.lock"))
	if err != nil {
		t.Fatal(err)
	}
	r, ok := trustedHolder(ws, tok, st)
	if !ok || r.pid != os.Getpid() || r.started != selfStartToken() {
		t.Fatalf("record %+v ok=%v; want this process with its start time", r, ok)
	}
	release()
	if _, ok := readHolderRecord(ws); ok {
		t.Fatal("the release left its holder record")
	}

	// The #538 sequence: run 1's lease goes stale, run 2 reclaims, then run
	// 1 releases.
	now := time.Now()
	_, release1, ok, err := AcquireRunLockToken(ws, now.Add(-2*time.Hour))
	if err != nil || !ok {
		t.Fatalf("run 1 acquire: ok=%v err=%v", ok, err)
	}
	tok2, release2, ok, err := AcquireRunLockToken(ws, now)
	if err != nil || !ok {
		t.Fatalf("run 2 reclaim: ok=%v err=%v", ok, err)
	}
	defer release2()
	release1()
	if r, ok := readHolderRecord(ws); !ok || r.token != tok2 {
		t.Fatalf("record %+v ok=%v after run 1's release; want run 2's (%s)", r, ok, tok2)
	}
}

// The record lives where a sandboxed run can neither read nor write it. Run
// for real under sandbox-exec with the profile a run gets.
func TestSandboxDeniesTheHolderRecord(t *testing.T) {
	home := sandboxedHome(t)
	t.Setenv("HOME", home)
	ws := filepath.Join(home, "ws")
	if err := os.MkdirAll(filepath.Join(ws, ".aeon", "run.lock"), 0o755); err != nil {
		t.Fatal(err)
	}
	path, err := daemon.RunHolderPath(ws)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(path, home+string(filepath.Separator)) {
		t.Fatalf("record %s is not under the fake home %s", path, home)
	}
	recordHolder(t, ws, os.Getpid(), selfStartToken())
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	prof, cleanup, err := sandbox.WriteProfile(sandbox.MacOSProfile(sandboxOptions(home, ws, []string{"PATH=/usr/bin:/bin"})))
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	sh := func(script string, args ...string) error {
		return exec.Command(sandbox.ExecPath, append([]string{"-f", prof, "/bin/sh", "-c", script, "sh"}, args...)...).Run()
	}
	if err := sh(`printf x > "$1"`, filepath.Join(ws, "out.md")); err != nil {
		t.Fatalf("a sandboxed write inside the workspace was refused: %v", err)
	}
	if err := sh(`cat "$1" > /dev/null`, path); err == nil {
		t.Error("a sandboxed run read the holder record")
	}
	if err := sh(`printf 'pid=4242\n' > "$1"`, path); err == nil {
		t.Error("a sandboxed run wrote the holder record")
	}
	if err := sh(`printf x > "$1"`, filepath.Join(filepath.Dir(path), "other")); err == nil {
		t.Error("a sandboxed run made a file beside the holder record")
	}
	if err := sh(`rm -f "$1"`, path); err == nil {
		if _, serr := os.Stat(path); serr != nil {
			t.Error("a sandboxed run removed the holder record")
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Errorf("the holder record changed under the sandbox: %q -> %q (%v)", before, after, err)
	}
}
