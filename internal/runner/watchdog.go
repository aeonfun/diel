package runner

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// watchdogHardMax is the ceiling past which a still-held run lock means a wedged
// executor, not a slow one. The age counts from the holder's last lease renewal,
// and a run's omp deadline is clamped to MaxSkillTimeout (120m) with the lock
// released right after; a lock older than this can only be a process stuck past
// every internal timeout.
const watchdogHardMax = 150 * time.Minute

// WatchdogResult is what one watchdog pass did.
type WatchdogResult struct {
	Action string // "none" | "reclaimed-stale" | "reclaimed-foreign" | "killed-wedged"
	PID    int
	Detail string
	// Unverified is set when the holder is past its limits but was left alone
	// because its pid could not be verified as a run of this engine.
	Unverified bool
}

// Watchdog is the out-of-process reliability backstop (E11). It runs from a
// separate process (a second launchd job or a manual `diel watchdog`), NOT
// inside a run, precisely so it can act when a run process itself is wedged and
// the in-process reconcile loop cannot fire. It inspects the workspace run lock:
// if the lock has been held past the hard ceiling, it kills the wedged executor
// (so a stuck omp cannot burn tokens forever) and clears the lock so the next
// tick proceeds; if the holder is already gone, it just reclaims the stale lock.
//
// A wedged executor is the one thing that should force intervention; a bad input
// or a slow-but-live run is left alone (a lock under the ceiling is "none").
func Watchdog(workspace string, now time.Time, hardMax time.Duration) (WatchdogResult, error) {
	return watchdog(workspace, now, hardMax, killProcess, processAlive, verifyRunHolder)
}

func watchdog(workspace string, now time.Time, hardMax time.Duration, kill func(int) error, alive func(int) bool, verify func(pid int, started string) error) (WatchdogResult, error) {
	if hardMax <= 0 {
		hardMax = watchdogHardMax
	}
	lockPath := filepath.Join(workspace, ".diel", "run.lock")
	st, err := os.Lstat(lockPath)
	if err != nil {
		if os.IsNotExist(err) {
			return WatchdogResult{Action: "none", Detail: "no run lock held"}, nil
		}
		return WatchdogResult{}, err
	}
	if !st.IsDir() {
		// The engine only ever makes run.lock a directory. A link in its place
		// came from a run, and following it would read, and clear, whatever
		// directory it points at.
		return WatchdogResult{Action: "none", Detail: "run lock is not a directory (a link or file a run left); not acting on it"}, nil
	}
	// Every decision below reads one directory through one handle, owner token
	// first: the token is what the clear checks, so a lock that changes hands
	// mid-read is judged by the old lock's facts and then left alone, never
	// removed on them. The open handle also keeps the judged directory's
	// identity from being reused until the clear compares it.
	jd, err := openLockDir(lockPath)
	if err != nil {
		if os.IsNotExist(err) {
			return WatchdogResult{Action: "none", Detail: "no run lock held"}, nil
		}
		return WatchdogResult{Action: "none", Detail: "could not open the run lock (" + err.Error() + "); not acting on it"}, nil
	}
	defer jd.Close()
	jst, err := jd.Stat()
	if err != nil || !os.SameFile(st, jst) {
		return changedHands(WatchdogResult{}, nil)
	}
	judged := readLockOwnerAt(jd) // the lock these decisions are about
	var info lockInfo
	if raw, err := readLockFileAt(jd, "info"); err == nil {
		info = parseLockInfoBytes(raw)
	}
	// info sits in the workspace, where a run can write: its pid may name any
	// process, another workspace's run or the TUI included (#537). The pid the
	// watchdog may kill comes only from the engine's holder record for this
	// very lock (same owner token, same directory), kept where a run cannot
	// write. Without one, info's pid still serves the dead-holder check, which
	// only clears the lock.
	rec, trusted := trustedHolder(workspace, judged, jst)
	pid, host := info.pid, info.host
	if trusted {
		pid, host = rec.pid, rec.host
	}
	age := now.Sub(info.referenceTime(jst.ModTime()))
	res := WatchdogResult{PID: pid}
	// The lease alone cannot show a wedged holder: its renewer is a goroutine
	// in the same process, alive while the run is stuck. A holder past its own
	// step deadline plus the grace is stuck however fresh its lease (#472).
	deadline, overdue := info.deadline, !info.deadline.IsZero() && now.Sub(info.deadline) > lockDeadlineGrace
	if age <= hardMax && !overdue {
		res.Action = "none"
		res.Detail = fmt.Sprintf("run lock held %s, under the %s ceiling", age.Round(time.Second), hardMax)
		return res, nil
	}
	held := fmt.Sprintf("held %s", age.Round(time.Second))
	if overdue {
		held = fmt.Sprintf("%s past its step deadline", now.Sub(deadline).Round(time.Second))
	}
	// A lock recorded on another machine (carried in by a checkout, or held on a
	// shared filesystem) names a pid that means nothing here: a local process
	// that happens to have it is not the holder, so it is never killed. Past the
	// ceiling the lock is stale for this machine and is only cleared.
	if self, _ := os.Hostname(); host != "" && host != self {
		if cleared, err := clearJudgedLock(lockPath, judged, jst, nil); err != nil || !cleared {
			return changedHands(res, err)
		}
		res.Action = "reclaimed-foreign"
		res.Detail = fmt.Sprintf("lock recorded on host %s; cleared it without killing local pid %d", host, pid)
		return res, nil
	}
	if pid <= 0 || !alive(pid) {
		reaped := 0
		if trusted {
			reaped = len(reapRecordedTree(workspace, judged, jst))
		}
		if cleared, err := clearJudgedLock(lockPath, judged, jst, nil); err != nil || !cleared {
			return changedHands(res, err)
		}
		res.Action = "reclaimed-stale"
		res.Detail = "holder gone; reclaimed a stale lock" + endedGroups(reaped)
		return res, nil
	}
	if pid == 1 {
		// The pid may come from a file a run can write, and the kill below signals
		// the process group: for pid 1 that is kill(-1), every process the user
		// owns. No run of this engine is pid 1.
		res.Action = "none"
		res.Detail = fmt.Sprintf("run lock %s names pid 1, which cannot be a run of this engine; not signalling it", held)
		return res, nil
	}
	if pid == os.Getpid() {
		// The caller holds the lock itself (the TUI runs skills in-process):
		// killing the holder would kill the caller. Another process reaps it.
		res.Action = "none"
		res.Detail = fmt.Sprintf("run lock %s is held by this process; not killing itself", held)
		return res, nil
	}
	if !trusted {
		res.Action = "none"
		res.Unverified = true
		res.Detail = fmt.Sprintf("run lock %s names pid %d, but the engine has no record of that holder for this lock (kept outside the workspace); not signalling it", held, pid)
		return res, nil
	}
	// Before a kill the kernel must also confirm the recorded holder is still
	// the process that took the lock: started from this engine's binary, at
	// the start time recorded at acquire (a pid reused after the holder died
	// fails here). Anything unverified is left alone, lock included; the age
	// backstop still frees it.
	if err := verify(pid, rec.started); err != nil {
		res.Action = "none"
		res.Unverified = true
		res.Detail = fmt.Sprintf("run lock %s names pid %d, which is not a verified run of this engine (%v); not signalling it", held, pid, err)
		return res, nil
	}
	// A live process has held the lock past the ceiling: a wedged executor. Kill
	// it and clear the lock so the workspace is usable again, both under the
	// reclaim guard and only once the lock is confirmed to be the one judged: in
	// the TUI the same pid can hold a newer lock by now, and that run is not
	// wedged.
	killed := false
	reaped := 0
	var killErr error
	cleared, err := clearJudgedLock(lockPath, judged, jst, func() {
		killed, killErr = true, kill(pid)
		reaped = len(reapRecordedTree(workspace, judged, jst))
	})
	if !killed {
		return changedHands(res, err)
	}
	res.Action = "killed-wedged"
	res.Detail = fmt.Sprintf("killed wedged run pid %d %s", pid, held) + endedGroups(reaped)
	if killErr != nil {
		res.Detail += " (kill: " + killErr.Error() + ")"
	}
	if !cleared {
		why := "unknown error"
		if err != nil {
			why = err.Error()
		}
		res.Detail += "; could not clear the run lock (" + why + "), the next pass or acquire frees it"
	}
	return res, nil
}

// readLockOwnerAt is the owner token in the run.lock directory open at dir, or
// "" when there is none (a lock from before owner tokens, one a run damaged,
// or one whose acquire has not written it yet).
func readLockOwnerAt(dir *os.File) string {
	raw, err := readLockFileAt(dir, "owner")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// judgedLockGrace is how old a run.lock with no owner token and no info must be
// before the watchdog clears it: an acquire makes the directory, then writes
// its token, then info, so a younger one may be a fresh acquire caught in
// between. A lock with info but no token is past that point (an old or damaged
// lock), and a checkout resets its mtime, so it gets no grace.
const judgedLockGrace = 10 * time.Second

// clearJudgedLock removes run.lock under the reclaim guard, and only while it is
// still the lock the watchdog judged: the same directory (judgedDir, the
// identity it read the lock through) with the same owner token. Release and
// acquire work the same way, so a watchdog clear and a fresh acquire cannot
// interleave with a release's owner check (#582). act, when set, runs once
// that is confirmed, just before the remove (the kill of a wedged holder). The
// judged lock's holder record goes with it (removeHolderRecord). It
// reports false when the lock changed hands or was already gone, and an error
// when the guard stayed busy or the remove failed.
func clearJudgedLock(lockPath, judged string, judgedDir os.FileInfo, act func()) (bool, error) {
	rpath := filepath.Join(filepath.Dir(lockPath), "reclaim.lock")
	deadline := time.Now().Add(releaseGuardWait)
	for !takeReclaimGuard(rpath) {
		if time.Now().After(deadline) {
			return false, errors.New("the reclaim guard is busy")
		}
		time.Sleep(20 * time.Millisecond)
	}
	defer func() { _ = os.RemoveAll(rpath) }()
	dir, err := openLockDir(lockPath)
	if err != nil {
		return false, nil // gone, or no longer a directory
	}
	defer dir.Close()
	cur, err := dir.Stat()
	if err != nil || !os.SameFile(judgedDir, cur) {
		return false, nil
	}
	if readLockOwnerAt(dir) != judged {
		return false, nil
	}
	if _, infoErr := readLockFileAt(dir, "info"); judged == "" && infoErr != nil {
		// Without a token the identity check is all there is; a directory this
		// young may be a fresh acquire that has not written its token yet.
		age := time.Since(cur.ModTime())
		if age < 0 {
			age = -age
		}
		if age < judgedLockGrace {
			return false, nil
		}
	}
	if act != nil {
		act()
	}
	removeHolderRecord(filepath.Dir(filepath.Dir(lockPath)), judged)
	if err := os.RemoveAll(lockPath); err != nil {
		return false, err
	}
	return true, nil
}

// changedHands is the result for a watchdog pass whose clear found another run's
// lock (or none) where it had judged the old one: nothing is removed.
func changedHands(res WatchdogResult, err error) (WatchdogResult, error) {
	res.Action = "none"
	if err != nil {
		res.Detail = "could not clear the run lock: " + err.Error() + "; the next pass retries"
		return res, nil
	}
	res.Detail = "the run lock changed hands while the watchdog was deciding; left alone"
	return res, nil
}

// lockInfoMax bounds what is read from a lock info file; the engine writes a
// few short lines.
const lockInfoMax = 4096

// openLockDir opens a run lock directory without following a link. A run can
// replace run.lock with a link to any directory; reading or writing through it
// would act on that directory instead.
func openLockDir(lockPath string) (*os.File, error) {
	fd, err := unix.Open(lockPath, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return nil, fmt.Errorf("run lock %s is not a directory", lockPath)
		}
		return nil, &os.PathError{Op: "open", Path: lockPath, Err: err}
	}
	return os.NewFile(uintptr(fd), lockPath), nil
}

// readLockFile reads a lock info file. A run can write anywhere under
// .diel, so the file is untrusted: a named pipe there would block a plain
// read forever (the holder before each step, the next tick and the watchdog
// all read it), and a symlink would be followed. Only a regular file in a real
// run.lock directory, opened without blocking or following links and read up
// to lockInfoMax, is accepted.
func readLockFile(path string) ([]byte, error) {
	dir, err := openLockDir(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return readLockFileAt(dir, filepath.Base(path))
}

// readLockFileAt is readLockFile for the file name in a run.lock directory
// already opened with openLockDir, so a check and a later write act on the
// same directory even if run.lock is replaced in between.
func readLockFileAt(dir *os.File, name string) ([]byte, error) {
	path := filepath.Join(dir.Name(), name)
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("lock info %s is not a regular file", path)
	}
	return io.ReadAll(io.LimitReader(f, lockInfoMax))
}

// lockInfo is what run.lock/info records about the holder.
type lockInfo struct {
	pid      int
	host     string
	acquired time.Time
	renewed  time.Time // the lease heartbeat (RenewRunLock); zero if never renewed
	deadline time.Time // the current step's deadline (SetRunLockDeadline); zero between steps
	started  string    // the holder's start time as processStartToken reads it
}

// parseLockInfo reads run.lock/info. Missing or malformed values are zero, so
// the caller falls back to the lock directory's mtime for age.
func parseLockInfo(infoPath string) lockInfo {
	raw, err := readLockFile(infoPath)
	if err != nil {
		return lockInfo{}
	}
	return parseLockInfoBytes(raw)
}

// parseLockInfoBytes parses the contents of a run.lock/info file.
func parseLockInfoBytes(raw []byte) lockInfo {
	var l lockInfo
	for _, line := range strings.Split(string(raw), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch k {
		case "pid":
			l.pid, _ = strconv.Atoi(v)
		case "host":
			l.host = v
		case "acquired", "renewed", "deadline":
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				continue
			}
			switch k {
			case "acquired":
				l.acquired = t
			case "renewed":
				l.renewed = t
			default:
				l.deadline = t
			}
		case "started":
			if validStartToken(v) {
				l.started = v
			}
		}
	}
	return l
}

// validStartToken accepts what processStartToken produces (digits, hex, '.',
// '-' and '/'), so a run cannot put control characters into watchdog output.
func validStartToken(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r == '.' || r == '-' || r == '/') {
			return false
		}
	}
	return true
}

// readLockInfo parses pid, host, and the acquired and renewed timestamps from a
// run.lock/info file (see parseLockInfo).
func readLockInfo(infoPath string) (pid int, host string, acquired, renewed time.Time) {
	l := parseLockInfo(infoPath)
	return l.pid, l.host, l.acquired, l.renewed
}

// readLockDeadline is the step deadline in a run.lock/info file (see
// SetRunLockDeadline), zero when none is set or the file is unreadable.
func readLockDeadline(infoPath string) time.Time {
	return parseLockInfo(infoPath).deadline
}

// lockReferenceTime is the timestamp a lock's age is measured from: the most
// recent lease heartbeat (renewed) if the holder is still refreshing it, else
// the acquire time, else the lock directory's mtime. A live run that renews its
// lease keeps this moving forward so neither the watchdog nor a reclaim ever
// treats it as abandoned, matching a renewable-lease model.
func lockReferenceTime(lockPath string, dirModTime time.Time) time.Time {
	return parseLockInfo(filepath.Join(lockPath, "info")).referenceTime(dirModTime)
}

// referenceTime is lockReferenceTime for an info file already parsed.
func (l lockInfo) referenceTime(dirModTime time.Time) time.Time {
	acquired, renewed := l.acquired, l.renewed
	// A renewed heartbeat wins; else the acquire time. The directory mtime is only
	// a fallback for a lock whose info file has neither (predates the lease
	// mechanism or is unreadable) - it is not maxed in, since a freshly created
	// lock directory would otherwise mask an old acquire/renew and hide staleness.
	if !renewed.IsZero() {
		return renewed
	}
	if !acquired.IsZero() {
		return acquired
	}
	return dirModTime
}

// processAlive reports whether a pid is a live process. Signal 0 checks
// existence without delivering a signal: nil means alive and ours; EPERM means
// alive but owned by another user (still a running process, so not abandoned);
// ESRCH or anything else means gone. A killed process its parent has not yet
// reaped still answers signal 0, but it can never run again and holds nothing,
// so a zombie is not alive.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	return !processIsZombie(pid)
}

// killProcess SIGKILLs a wedged run. It targets the process group first (the run
// launches omp with its own group so the whole subprocess tree dies), falling
// back to the pid alone.
func killProcess(pid int) error {
	return killGroup(pid, syscall.Kill)
}

// killGroup is killProcess with the signal call passed in. A pid at or below 1
// is refused before any signal: kill(-1) reaches every process the user owns
// and kill(0) the caller's own group.
func killGroup(pid int, signal func(int, syscall.Signal) error) error {
	if pid <= 1 {
		return fmt.Errorf("invalid pid %d", pid)
	}
	if err := signal(-pid, syscall.SIGKILL); err == nil {
		return nil
	}
	return signal(pid, syscall.SIGKILL)
}

// verifyRunHolder checks with the kernel that pid is the process that took the
// run lock: it runs the same binary as this process (every caller of the
// watchdog is the engine itself), and it started when the holder recorded at
// acquire. The recorded start time only rules out a reused pid; the binary
// check is what keeps a pid a run wrote from reaching an unrelated process.
func verifyRunHolder(pid int, started string) error {
	if started == "" {
		return errors.New("the lock does not record its holder's start time")
	}
	got, err := processStartToken(pid)
	if err != nil {
		return fmt.Errorf("start time: %w", err)
	}
	if got != started {
		return fmt.Errorf("it started at %s, not when the holder did (%s)", got, started)
	}
	exe, err := processExecutable(pid)
	if err != nil {
		return fmt.Errorf("executable: %w", err)
	}
	self, err := processExecutable(os.Getpid())
	if err != nil {
		return fmt.Errorf("own executable: %w", err)
	}
	if exe != self {
		return fmt.Errorf("it runs %s, not %s", exe, self)
	}
	return nil
}

// endedGroups is the watchdog detail suffix for the omp groups a reap ended.
func endedGroups(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("; ended %d orphaned omp group(s)", n)
}
