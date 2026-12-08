package runner

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A run can write anything under .aeon, including run.lock/info and
// run.lock itself, so what the engine reads back from there is untrusted.

func returnsWithin(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s blocked for more than %s", what, d)
	}
}

// returnsWithinFIFO is returnsWithin for a call that may block on the named
// pipe fifo. On a timeout it opens the pipe from the other side until the call
// returns, so a call stuck holding lockInfoMu cannot fail later tests too.
func returnsWithinFIFO(t *testing.T, d time.Duration, what, fifo string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		freeFIFO(fifo, done)
		t.Fatalf("%s blocked on a named pipe for more than %s", what, d)
	}
}

// freeFIFO unblocks whatever is stuck opening, reading or writing fifo: each
// pass opens it read-write (a reader and a writer at once), drains it and
// closes it, until done is closed or ten seconds pass.
func freeFIFO(fifo string, done <-chan struct{}) {
	stop := time.After(10 * time.Second)
	buf := make([]byte, 4096)
	for {
		select {
		case <-done:
			return
		case <-stop:
			return
		default:
		}
		if fd, err := syscall.Open(fifo, syscall.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
			time.Sleep(20 * time.Millisecond)
			for {
				if n, err := syscall.Read(fd, buf); n <= 0 || err != nil {
					break
				}
			}
			_ = syscall.Close(fd)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A named pipe at info blocks a plain read forever; every reader of the file
// (the holder before each step, the next tick, the watchdog) must get an answer.
func TestLockInfoThatIsNotARegularFileDoesNotBlockReaders(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"fifo", "dir", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			info := filepath.Join(t.TempDir(), "run.lock", "info")
			if err := os.MkdirAll(filepath.Dir(info), 0o700); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "fifo":
				if err := syscall.Mkfifo(info, 0o644); err != nil {
					t.Fatal(err)
				}
			case "dir":
				if err := os.Mkdir(info, 0o700); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				target := filepath.Join(t.TempDir(), "elsewhere")
				if err := os.WriteFile(target, []byte("pid=4242\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, info); err != nil {
					t.Fatal(err)
				}
			}
			returnsWithin(t, 3*time.Second, "readLockInfo", func() {
				if pid, _, _, _ := readLockInfo(info); pid != 0 {
					t.Errorf("readLockInfo(%s) returned pid %d, want none", kind, pid)
				}
			})
			returnsWithin(t, 3*time.Second, "readLockDeadline", func() {
				if d := readLockDeadline(info); !d.IsZero() {
					t.Errorf("readLockDeadline(%s) returned %s, want none", kind, d)
				}
			})
		})
	}
}

// The watchdog reads info on every pass; a named pipe there must not hang it.
func TestWatchdogDoesNotBlockOnAFIFOInfo(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, ".aeon", "run.lock")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	info := filepath.Join(dir, "info")
	if err := syscall.Mkfifo(info, 0o644); err != nil {
		t.Fatal(err)
	}
	var killed []int
	kill := func(p int) error { killed = append(killed, p); return nil }
	returnsWithinFIFO(t, 3*time.Second, "watchdog", info, func() {
		if _, err := watchdog(root, time.Now(), time.Hour, kill, aliveAlive, trustHolder); err != nil {
			t.Errorf("watchdog: %v", err)
		}
	})
	if len(killed) != 0 {
		t.Fatalf("a lock with no readable pid led to a kill: %v", killed)
	}
}

// The watchdog signals the process group (kill(-pid)); pid 1 would be kill(-1).
// A pid that cannot be a run of this engine is never passed to the kill.
func TestWatchdogNeverKillsAnImpossiblePid(t *testing.T) {
	t.Parallel()
	for _, pid := range []int{1, 0, -1, -4242} {
		root := t.TempDir()
		now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
		writeLock(t, root, pid, now.Add(-3*time.Hour))
		var killed []int
		kill := func(p int) error { killed = append(killed, p); return nil }
		if _, err := watchdog(root, now, time.Hour, kill, aliveAlive, trustHolder); err != nil {
			t.Fatalf("pid %d: %v", pid, err)
		}
		if len(killed) != 0 {
			t.Errorf("pid %d in the lock info was passed to the kill: %v", pid, killed)
		}
	}
}

// killProcess refuses a pid at or below 1 before any signal is sent. It is
// tested through killGroup with a recording signal, so a regression shows up as
// a failure here instead of a kill(-1) of every process the user owns.
func TestKillProcessRefusesPidsAtOrBelowOne(t *testing.T) {
	t.Parallel()
	for _, pid := range []int{1, 0, -1} {
		var sent []int
		signal := func(p int, _ syscall.Signal) error { sent = append(sent, p); return nil }
		if err := killGroup(pid, signal); err == nil {
			t.Errorf("killGroup(%d) returned nil, want an error", pid)
		}
		if len(sent) != 0 {
			t.Errorf("killGroup(%d) sent signals to %v", pid, sent)
		}
	}
	var sent []int
	signal := func(p int, _ syscall.Signal) error { sent = append(sent, p); return nil }
	if err := killGroup(4242, signal); err != nil || !reflect.DeepEqual(sent, []int{-4242}) {
		t.Fatalf("killGroup(4242): err %v, signals %v, want the group -4242", err, sent)
	}
}

// The holder renews and rewrites info every couple of minutes. With a named
// pipe there the open blocks.
func TestRenewingALockWithAFIFOInfoDoesNotBlock(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, ".aeon", "run.lock")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeLockOwnerFile(t, dir, "tok")
	info := filepath.Join(dir, "info")
	if err := syscall.Mkfifo(info, 0o644); err != nil {
		t.Fatal(err)
	}
	returnsWithinFIFO(t, 3*time.Second, "RenewRunLock", info, func() { _ = RenewRunLock(root, "tok", time.Now()) })
}

// With a symlink at info a plain write goes through to the target, which the
// engine, unlike a sandboxed run, may write.
func TestRenewingALockWithASymlinkInfoDoesNotWriteThrough(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, ".aeon", "run.lock")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "precious")
	if err := os.WriteFile(target, []byte("do not touch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "info")); err != nil {
		t.Fatal(err)
	}
	writeLockOwnerFile(t, dir, "tok")
	returnsWithin(t, 3*time.Second, "RenewRunLock", func() { _ = RenewRunLock(root, "tok", time.Now()) })
	if b, _ := os.ReadFile(target); string(b) != "do not touch\n" {
		t.Fatalf("renewing the lock wrote through the symlink: %q", b)
	}
}

// linkRunLock replaces run.lock with a link to a victim directory holding info
// and returns the victim. Its mtime is set in the past so a touch through the
// link shows.
func linkRunLock(t *testing.T, root string, info string) string {
	t.Helper()
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.Mkdir(victim, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(victim, "info"), []byte(info), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(victim, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".aeon"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(root, ".aeon", "run.lock")); err != nil {
		t.Fatal(err)
	}
	return victim
}

func assertVictimUntouched(t *testing.T, victim, info string) {
	t.Helper()
	entries, err := os.ReadDir(victim)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "info" {
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("the engine created files in the linked directory: %v", names)
	}
	if b, _ := os.ReadFile(filepath.Join(victim, "info")); string(b) != info {
		t.Errorf("the engine rewrote info in the linked directory: %q", b)
	}
	if st, err := os.Stat(victim); err == nil && !st.ModTime().Equal(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("the engine touched the linked directory: mtime %s", st.ModTime())
	}
}

// A run can replace run.lock itself with a link to any directory. The lease
// renewal and the deadline write must refuse it, not write <that dir>/info or
// touch the directory (#558). The victim's info names this process, so the
// deadline write would accept it if it followed the link.
func TestALinkedRunLockIsNeverWrittenThrough(t *testing.T) {
	t.Parallel()
	info := "pid=" + strconv.Itoa(os.Getpid()) + "\nhost=victim\n"
	root := t.TempDir()
	victim := linkRunLock(t, root, info)
	now := time.Now()
	if err := RenewRunLock(root, "tok", now); err == nil {
		t.Error("RenewRunLock through a linked run.lock returned nil, want an error")
	}
	_ = SetRunLockDeadline(root, now.Add(time.Hour))
	assertVictimUntouched(t, victim, info)
	if pid, _, _, _ := readLockInfo(filepath.Join(root, ".aeon", "run.lock", "info")); pid != 0 {
		t.Errorf("readLockInfo read pid %d through a linked run.lock", pid)
	}
}

// The watchdog must not follow a linked run.lock either: it would read the
// other directory's info, kill the pid named there and clear the link.
func TestWatchdogIgnoresALinkedRunLock(t *testing.T) {
	t.Parallel()
	host, _ := os.Hostname()
	info := "pid=4242\nhost=" + host + "\nacquired=" + time.Now().Add(-3*time.Hour).UTC().Format(time.RFC3339) + "\n"
	root := t.TempDir()
	victim := linkRunLock(t, root, info)
	var killed []int
	kill := func(p int) error { killed = append(killed, p); return nil }
	res, err := watchdog(root, time.Now(), time.Hour, kill, aliveAlive, trustHolder)
	if err != nil {
		t.Fatal(err)
	}
	if len(killed) != 0 || res.Action != "none" {
		t.Fatalf("killed %v, res %+v; want no kill and action none", killed, res)
	}
	if _, err := os.Lstat(filepath.Join(root, ".aeon", "run.lock")); err != nil {
		t.Errorf("the watchdog removed the linked run.lock: %v", err)
	}
	assertVictimUntouched(t, victim, info)
}

// A renew that lands just after the holder released (or anything else removed
// run.lock) must not bring the lock back: that would leave a lock no run holds.
func TestWritingLockInfoNeverRecreatesARemovedLock(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".aeon"), 0o755); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(root, ".aeon", "run.lock")
	now := time.Now()
	err := storeLockInfo(filepath.Join(lockPath, "info"), lockInfo{pid: os.Getpid(), acquired: now, renewed: now})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("storeLockInfo with run.lock gone: err %v, want not-exist", err)
	}
	if err := RenewRunLock(root, "tok", now); err != nil {
		t.Errorf("RenewRunLock with no lock held: %v, want nil", err)
	}
	if _, err := os.Lstat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("writing the lease recreated run.lock (lstat err %v)", err)
	}
}

// The lock records when its holder started, and the lease and deadline writes
// keep it, so the watchdog can check the pid against the kernel.
func TestRunLockRecordsTheHolderStartTime(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Now()
	token, release, ok, err := AcquireRunLockToken(ws, now)
	if err != nil || !ok {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}
	defer release()
	want, err := processStartToken(os.Getpid())
	if err != nil || want == "" {
		t.Fatalf("processStartToken(self) = %q, %v", want, err)
	}
	infoPath := filepath.Join(ws, ".aeon", "run.lock", "info")
	if got := parseLockInfo(infoPath).started; got != want {
		t.Fatalf("started after acquire = %q, want %q", got, want)
	}
	if err := SetRunLockDeadline(ws, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := RenewRunLock(ws, token, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	l := parseLockInfo(infoPath)
	if l.started != want || l.deadline.IsZero() {
		t.Fatalf("after deadline and renew: %+v, want started %q and a deadline", l, want)
	}
	if err := verifyRunHolder(os.Getpid(), l.started); err != nil {
		t.Fatalf("this process does not verify as its own lock's holder: %v", err)
	}
}

// writeHolderLock is an overdue lock naming pid, with started as its recorded
// start time.
func writeHolderLock(t *testing.T, root string, pid int, started string, now time.Time) {
	t.Helper()
	dir := filepath.Join(root, ".aeon", "run.lock")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	host, _ := os.Hostname()
	if err := storeLockInfo(filepath.Join(dir, "info"), lockInfo{
		pid: pid, host: host, acquired: now.Add(-3 * time.Hour), renewed: now.Add(-3 * time.Hour),
		deadline: now.Add(-2 * time.Hour), started: started,
	}); err != nil {
		t.Fatal(err)
	}
}

// The pid in info goes to a group kill, and a run can write any pid there
// (#537). A live process that is not a run of this engine is never signalled,
// even when the lock copies its real start time, and neither is one named by a
// lock with no recorded start time. The lock is left for the age backstop.
func TestWatchdogDoesNotKillAPidItCannotVerify(t *testing.T) {
	t.Parallel()
	victim := os.Getppid() // the go tool or shell that started this test binary
	if victim <= 1 || !processAlive(victim) {
		t.Skipf("no live parent process to name (ppid %d)", victim)
	}
	started, err := processStartToken(victim)
	if err != nil {
		t.Fatalf("processStartToken(%d): %v", victim, err)
	}
	for _, tc := range []struct{ name, started string }{
		{"copied start time", started},
		{"no start time", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			now := time.Now()
			writeHolderLock(t, root, victim, tc.started, now)
			// Even with the engine's own record naming it, the kernel check
			// stops the kill.
			recordHolder(t, root, victim, tc.started)
			var killed []int
			kill := func(p int) error { killed = append(killed, p); return nil }
			res, err := watchdog(root, now, time.Hour, kill, processAlive, verifyRunHolder)
			if err != nil {
				t.Fatal(err)
			}
			if len(killed) != 0 || res.Action != "none" {
				t.Fatalf("killed %v, res %+v; want pid %d left alone", killed, res, victim)
			}
			if !strings.Contains(res.Detail, "not a verified run") {
				t.Errorf("detail = %q", res.Detail)
			}
			if _, err := os.Lstat(filepath.Join(root, ".aeon", "run.lock")); err != nil {
				t.Errorf("an unverified lock was cleared: %v", err)
			}
		})
	}
}

// TestLockHolderHelperProcess is not a test: it is the stand-in lock holder the
// next test starts from this same binary. It waits for stdin to close.
func TestLockHolderHelperProcess(t *testing.T) {
	if os.Getenv("AEON_LOCK_HOLDER_HELPER") != "1" {
		t.Skip("helper process only")
	}
	done := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, os.Stdin); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Minute):
	}
}

// A live process started from this engine's binary at the recorded start time
// is the holder, and a wedged one is killed. The same process named with
// another start time (a reused pid) is not.
func TestWatchdogKillsOnlyAVerifiedHolder(t *testing.T) {
	t.Parallel()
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
	holder := cmd.Process.Pid
	started, err := processStartToken(holder)
	if err != nil {
		t.Fatalf("processStartToken(%d): %v", holder, err)
	}

	root := t.TempDir()
	now := time.Now()
	writeHolderLock(t, root, holder, "1.000000", now)
	recordHolder(t, root, holder, "1.000000")
	var killed []int
	kill := func(p int) error { killed = append(killed, p); return nil }
	res, err := watchdog(root, now, time.Hour, kill, processAlive, verifyRunHolder)
	if err != nil {
		t.Fatal(err)
	}
	if len(killed) != 0 || res.Action != "none" {
		t.Fatalf("another start time: killed %v, res %+v; want left alone", killed, res)
	}

	root = t.TempDir()
	writeHolderLock(t, root, holder, started, now)
	recordHolder(t, root, holder, started)
	res, err = watchdog(root, now, time.Hour, kill, processAlive, verifyRunHolder)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "killed-wedged" || !reflect.DeepEqual(killed, []int{holder}) {
		t.Fatalf("verified holder: killed %v, res %+v; want killed-wedged pid %d", killed, res, holder)
	}
}
