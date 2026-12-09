package runner

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/omp"
)

// psLstart is a process's start time the way the omp tracker records it.
func psLstart(t *testing.T, pid int) string {
	t.Helper()
	cmd := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC")
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) == "" {
		t.Fatalf("ps lstart for %d: %v", pid, err)
	}
	return strings.Join(strings.Fields(string(out)), " ")
}

func processUp(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	return err == nil && !strings.HasPrefix(strings.TrimSpace(string(out)), "Z")
}

func goneWithin(pid int, d time.Duration) bool {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if !processUp(pid) {
			return true
		}
	}
	return !processUp(pid)
}

// startOrphanTree starts two processes, each leading a group of its own, the
// stand-ins for omp and one tool command a killed run left running. It returns
// the members a tracker would have recorded for them.
func startOrphanTree(t *testing.T) []omp.Member {
	t.Helper()
	var ms []omp.Member
	for _, secs := range []string{"7241", "7242"} {
		cmd := exec.Command("sleep", secs)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		pid := cmd.Process.Pid
		go func() { _ = cmd.Wait() }()
		t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
		ms = append(ms, omp.Member{PGID: pid, PID: pid, Start: psLstart(t, pid)})
	}
	return ms
}

// deadPid is the pid and start token of a process that has already exited.
func deadPid(t *testing.T) (int, string) {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	started, err := processStartToken(pid)
	if err != nil {
		t.Fatal(err)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	return pid, started
}

// lockWithTree makes ws's run.lock as a holder that has since died left it: a
// holder record naming holder, and a tree record for it naming members.
func lockWithTree(t *testing.T, ws string, holder int, started string, members []omp.Member) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(ws, ".aeon", "run.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	recordHolder(t, ws, holder, started)
	dir, err := openLockDir(filepath.Join(ws, ".aeon", "run.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	tok := readLockOwnerAt(dir)
	rec := newTreeRecorder(ws, dir, tok)
	if rec == nil {
		t.Fatal("no tree recorder")
	}
	rec.sink(members[0].PID, members)
	if _, ok := readTreeRecord(ws); !ok {
		t.Fatal("the tree record was not written")
	}
	return tok
}

func deadHolderInfo(t *testing.T, ws string, pid int, started string, now time.Time) {
	t.Helper()
	host, _ := os.Hostname()
	if err := storeLockInfo(filepath.Join(ws, ".aeon", "run.lock", "info"), lockInfo{
		pid: pid, host: host, acquired: now, renewed: now, started: started,
	}); err != nil {
		t.Fatal(err)
	}
}

// A run killed with SIGKILL leaves omp and its tool groups running, and the
// next acquire takes the lock at once because the holder is dead. It must end
// the old tree first, or the new run starts beside it and is blamed for its
// writes.
func TestReclaimOfADeadHoldersLockEndsItsTree(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	members := startOrphanTree(t)
	pid, started := deadPid(t)
	now := time.Now()
	lockWithTree(t, ws, pid, started, members)
	deadHolderInfo(t, ws, pid, started, now)

	_, release, ok, err := AcquireRunLockToken(ws, now)
	if err != nil || !ok {
		t.Fatalf("reclaim: ok=%v err=%v", ok, err)
	}
	defer release()
	for _, m := range members {
		if !goneWithin(m.PID, 3*time.Second) {
			t.Fatalf("pid %d of the dead holder's tree was left running", m.PID)
		}
	}
	if rec, ok := readTreeRecord(ws); ok {
		t.Fatalf("the old tree record outlived the reclaim: %+v", rec)
	}
}

// What a run can write under .aeon (the lock's info) can name a dead pid
// for a live holder. The engine's own holder record is what decides: a holder
// it shows alive keeps its tree.
func TestReclaimKeepsTheTreeOfALiveHolder(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	members := startOrphanTree(t)
	holder, started := startLockHolderHelper(t)
	now := time.Now()
	lockWithTree(t, ws, holder, started, members)
	dead, deadStarted := deadPid(t)
	deadHolderInfo(t, ws, dead, deadStarted, now)

	_, release, ok, err := AcquireRunLockToken(ws, now)
	if err != nil || !ok {
		t.Fatalf("reclaim: ok=%v err=%v", ok, err)
	}
	defer release()
	time.Sleep(200 * time.Millisecond)
	for _, m := range members {
		if !processUp(m.PID) {
			t.Fatalf("pid %d of a live holder's tree was killed", m.PID)
		}
	}
}

// A tree record belongs to one lock. One left by an earlier lock (another
// owner token) names nothing of the lock being taken over.
func TestReclaimIgnoresATreeRecordOfAnotherLock(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	members := startOrphanTree(t)
	pid, started := deadPid(t)
	now := time.Now()
	lockWithTree(t, ws, pid, started, members)
	deadHolderInfo(t, ws, pid, started, now)
	path, err := treeRecordPath(ws)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	forged := strings.Replace(string(raw), "token=", "token=0", 1)
	if err := os.WriteFile(path, []byte(forged), 0o600); err != nil {
		t.Fatal(err)
	}

	_, release, ok, err := AcquireRunLockToken(ws, now)
	if err != nil || !ok {
		t.Fatalf("reclaim: ok=%v err=%v", ok, err)
	}
	defer release()
	time.Sleep(200 * time.Millisecond)
	for _, m := range members {
		if !processUp(m.PID) {
			t.Fatalf("pid %d was killed on another lock's record", m.PID)
		}
	}
}

// With no holder record for the lock (the record is how the engine knows the
// holder is gone) nothing is reaped, even when a tree record exists.
func TestReclaimWithoutAHolderRecordReapsNothing(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	members := startOrphanTree(t)
	pid, started := deadPid(t)
	now := time.Now()
	lockWithTree(t, ws, pid, started, members)
	deadHolderInfo(t, ws, pid, started, now)
	hp, err := holderRecordPath(ws)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(hp); err != nil {
		t.Fatal(err)
	}

	_, release, ok, err := AcquireRunLockToken(ws, now)
	if err != nil || !ok {
		t.Fatalf("reclaim: ok=%v err=%v", ok, err)
	}
	defer release()
	time.Sleep(200 * time.Millisecond)
	for _, m := range members {
		if !processUp(m.PID) {
			t.Fatalf("pid %d was killed with no holder record", m.PID)
		}
	}
}

// The watchdog ends the tree of the holder it kills: killing the holder's own
// process group does not reach omp, which runs in a group of its own.
func TestWatchdogEndsTheTreeOfAWedgedHolder(t *testing.T) {
	t.Parallel()
	holder, started := startLockHolderHelper(t)
	ws := t.TempDir()
	now := time.Now()
	members := startOrphanTree(t)
	lockWithTree(t, ws, holder, started, members)
	overdueInfo(t, ws, holder, started, now)
	kill := func(int) error { return nil }
	res, err := watchdog(ws, now, time.Hour, kill, processAlive, verifyRunHolder)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "killed-wedged" {
		t.Fatalf("watchdog: %+v", res)
	}
	if !strings.Contains(res.Detail, "ended 2 orphaned omp group(s)") {
		t.Fatalf("watchdog detail %q does not say the orphaned tree was ended", res.Detail)
	}
	for _, m := range members {
		if !goneWithin(m.PID, 3*time.Second) {
			t.Fatalf("pid %d of the wedged holder's tree was left running", m.PID)
		}
	}
}

// A holder already gone when the watchdog looks leaves its tree the same way.
func TestWatchdogEndsTheTreeOfAHolderThatIsGone(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Now()
	members := startOrphanTree(t)
	pid, started := deadPid(t)
	lockWithTree(t, ws, pid, started, members)
	overdueInfo(t, ws, pid, started, now)
	res, err := watchdog(ws, now, time.Hour, func(int) error { return nil }, processAlive, verifyRunHolder)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "reclaimed-stale" {
		t.Fatalf("watchdog: %+v", res)
	}
	if !strings.Contains(res.Detail, "ended 2 orphaned omp group(s)") {
		t.Fatalf("watchdog detail %q does not say the orphaned tree was ended", res.Detail)
	}
	for _, m := range members {
		if !goneWithin(m.PID, 3*time.Second) {
			t.Fatalf("pid %d of the gone holder's tree was left running", m.PID)
		}
	}
}

// A clean release leaves no tree record behind.
func TestReleaseRemovesTheTreeRecord(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	tok, release, ok, err := AcquireRunLockToken(ws, time.Now())
	if err != nil || !ok {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}
	dir, err := openLockDir(filepath.Join(ws, ".aeon", "run.lock"))
	if err != nil {
		t.Fatal(err)
	}
	rec := newTreeRecorder(ws, dir, tok)
	_ = dir.Close()
	rec.sink(os.Getpid(), []omp.Member{{PGID: os.Getpid(), PID: os.Getpid(), Start: psLstart(t, os.Getpid())}})
	if _, ok := readTreeRecord(ws); !ok {
		t.Fatal("setup: no tree record")
	}
	release()
	if _, ok := readTreeRecord(ws); ok {
		t.Fatal("the release left its tree record")
	}
}

// The record is read from a file under EnvRoot, so one that names init's group
// or malformed rows yields nothing to signal.
func TestReadTreeRecordRejectsMalformedRows(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	path, err := treeRecordPath(ws)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	body := "token=abc\ndev=1\nino=2\nm=1 1 Thu Jan  1 00:00:00 1970\nm=x y z\nm=5 6\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if rec, ok := readTreeRecord(ws); ok {
		t.Fatalf("read %+v from a record with no valid row", rec)
	}
}

// A record past the row cap still yields its first rows: a partial reap beats
// none, and a long run must not lose all cover by growing past the cap.
func TestReadTreeRecordKeepsTheFirstRowsPastTheCap(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	path, err := treeRecordPath(ws)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("token=abc\ndev=1\nino=2\n")
	for i := 0; i < treeRecordRows+2; i++ {
		b.WriteString("m=" + strconv.Itoa(100+i) + " " + strconv.Itoa(100+i) + " 0 Thu Jan  1 00:00:00 1970\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	rec, ok := readTreeRecord(ws)
	if !ok || len(rec.members) != treeRecordRows {
		t.Fatalf("ok=%v rows=%d, want ok with %d rows", ok, len(rec.members), treeRecordRows)
	}
	if rec.members[0].PID != 100 {
		t.Fatalf("kept rows start at pid %d, want the first row", rec.members[0].PID)
	}
}

// The root flag and a start time with spaces both survive the record.
func TestTreeRecordRoundTripsTheRootFlag(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".aeon", "run.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := openLockDir(filepath.Join(ws, ".aeon", "run.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	rec := newTreeRecorder(ws, dir, "tok")
	if rec == nil {
		t.Fatal("no tree recorder")
	}
	start := "Thu Jan  1 00:00:00 1970"
	rec.sink(7, []omp.Member{
		{PGID: 7, PID: 7, Start: start, Root: true},
		{PGID: 9, PID: 9, Start: start},
	})
	got, ok := readTreeRecord(ws)
	if !ok || len(got.members) != 2 {
		t.Fatalf("read %+v ok=%v", got, ok)
	}
	for _, m := range got.members {
		if m.Start != start || m.Root != (m.PGID == 7) {
			t.Fatalf("member %+v did not round-trip", m)
		}
	}
}

func TestOrphanReapNote(t *testing.T) {
	t.Parallel()
	if got := orphanReapNote(0); got != "" {
		t.Fatalf("note for nothing ended = %q", got)
	}
	want := "aeon: ended 2 orphaned omp group(s) left by the previous run\n"
	if got := orphanReapNote(2); got != want {
		t.Fatalf("note = %q, want %q", got, want)
	}
}

// captureStderr returns what fn wrote to os.Stderr.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	fn()
	os.Stderr = old
	_ = w.Close()
	return <-done
}

// The acquire that reclaims a dead holder's lock says what it ended.
func TestReclaimReportsTheGroupsItEnded(t *testing.T) {
	ws := t.TempDir()
	members := startOrphanTree(t)
	pid, started := deadPid(t)
	now := time.Now()
	lockWithTree(t, ws, pid, started, members)
	deadHolderInfo(t, ws, pid, started, now)
	var release func()
	out := captureStderr(t, func() {
		var ok bool
		var err error
		_, release, ok, err = AcquireRunLockToken(ws, now)
		if err != nil || !ok {
			t.Errorf("reclaim: ok=%v err=%v", ok, err)
		}
	})
	if release != nil {
		defer release()
	}
	// The reclaim names the dead holder first, then the groups it ended.
	if want := "aeon: ended 2 orphaned omp group(s) left by the previous run\n"; !strings.HasPrefix(out, "aeon: reclaimed the run lock from a dead holder (pid ") || !strings.HasSuffix(out, want) {
		t.Fatalf("stderr = %q, want the reclaim line then %q", out, want)
	}
}
