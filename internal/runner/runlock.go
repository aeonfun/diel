package runner

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"golang.org/x/sys/unix"
)

// runLockStale bounds how long a held run lock is trusted before it is treated
// as an abandoned crash and reclaimed. It ages from the holder's lease, which a
// live run renews every renewInterval however long it runs (a skill may run for
// up to MaxSkillTimeout). It is the backstop for a lock
// whose holder cannot be identified (no info file yet, or written by a process
// on another host); a dead holder on this host is reclaimed at once, see
// lockHolderDead.
const runLockStale = 60 * time.Minute

// renewInterval is how often a live run rewrites its lock lease heartbeat while
// it holds the workspace lock. It is far under runLockStale so the age backstop
// only fires on a holder that has actually stopped renewing (a crash, or a run
// on another host that died), never on one that is merely long-running.
const renewInterval = 2 * time.Minute

// lockDeadlineGrace is how long past its step deadline (the deadline= the
// runner writes into the lock before each omp call, see SetRunLockDeadline) a
// holder may keep the lock alive. It covers the work after omp returns: the
// scorer (2m a call), notify, the propose gate (10m) and a bounded publish. A
// holder past it is stuck, not slow: the renewer stops renewing its lease and
// the watchdog reaps it, however recently it renewed (issue #472).
const lockDeadlineGrace = 30 * time.Minute

// lockInfoMu serializes this process's read-modify-write of run.lock/info: the
// renewer goroutine and the runner's deadline writes would otherwise drop each
// other's fields.
var lockInfoMu sync.Mutex

// reclaimLockStale bounds the short-lived lock that serializes reclamation. The
// critical section it guards is two syscalls (RemoveAll + Mkdir); anything older
// is a process that died mid-reclaim, so it is safe to break. It also bounds
// clock skew: a guard stamped further ahead than this is broken too (#586).
const reclaimLockStale = 30 * time.Second

// releaseGuardWait bounds how long one release attempt waits for the reclaim
// guard. The guard is held for a few syscalls, so an attempt that cannot get it
// in this time is retried in the background (see releaseRetryEvery) instead of
// leaving the lock to the stale backstop.
var releaseGuardWait = 2 * time.Second

// A release that could not get the guard tries again every releaseRetryEvery
// for up to releaseRetryFor, far under runLockStale. A process that exits first
// frees the lock through lockHolderDead, so the retry matters for the TUI,
// where the process outlives the run.
var (
	releaseRetryEvery = time.Second
	releaseRetryFor   = 2 * time.Minute
)

// releaseRetries counts the background release retries still running, so a
// test can wait for them instead of sleeping.
var releaseRetries sync.WaitGroup

// errLockNotOwned is a renewal that found the run lock taken by another run
// (or a run.lock that is not the one it acquired): the renewer stops.
var errLockNotOwned = errors.New("run lock is no longer held by this run")

// errLockOverdue is a renewal skipped because the holder is past its step
// deadline plus lockDeadlineGrace (see renewLiveLock).
var errLockOverdue = errors.New("run lock holder is past its step deadline")

// AcquireRunLock takes an exclusive, workspace-scoped run lock so that two
// Aeon Next runs never execute against the same workspace at the same time.
//
// This matters because scope enforcement snapshots the WHOLE workspace
// (internal/scope.Take) before a run and reverts anything that changed outside
// the skill's allow-list afterward. Two overlapping runs share that global
// snapshot, so each would observe the other's legitimate output as an
// unpermitted change and revert it -- corrupting both. run-due is sequential
// within one process, but two run-due processes (a tick that runs longer than
// the scheduler interval) or a manual run launched during a tick would race
// without this guard.
//
// It is non-blocking: acquired is false when another live run already holds the
// lock, so the caller can skip (a doubled scheduler tick) or refuse (a manual
// run) rather than pile up. A lock is reclaimed when its recorded holder is a
// process on this host that is no longer alive, or, failing that, when it is
// older than runLockStale. Reclamation is serialized by a second short-lived
// lock, so two acquirers that both see the same stale lock can never both win.
func AcquireRunLock(workspace string, now time.Time) (release func(), acquired bool, err error) {
	_, release, acquired, err = AcquireRunLockToken(workspace, now)
	return release, acquired, err
}

// AcquireRunLockToken is AcquireRunLock that also returns the lock's owner
// token: a random value written to run.lock/owner at acquire. It names this
// acquisition, not the process, so a holder that a stale reclaim replaced can
// tell the new lock is not its own. Pass it to StartLockRenewal.
//
// release removes the lock only while it is still this acquisition's lock (its
// owner token, or the directory it created, see tryReleaseRunLock), under the
// reclaim guard, so a holder that slept past the stale backstop never deletes
// the lock of the run that reclaimed it (#538).
func AcquireRunLockToken(workspace string, now time.Time) (token string, release func(), acquired bool, err error) {
	dir := filepath.Join(workspace, ".aeon")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", nil, false, err
	}
	path := filepath.Join(dir, "run.lock")
	rpath := filepath.Join(dir, "reclaim.lock")

	// orphansLive: this acquire ended a dead holder's omp tree, which may have
	// written until now (recoverCrashedRuns).
	orphansLive := false
	// acquire attempts the atomic create-if-absent. ok=false with nil error means
	// the lock already exists.
	acquire := func() (string, func(), bool, error) {
		if mkErr := os.Mkdir(path, 0o700); mkErr == nil {
			// Without its owner token a lock could never be released or renewed,
			// so a failed write gives the lock back instead of holding it blind.
			// The handle stays open until the release: it is how the release
			// knows this directory is the one it made when a run has damaged
			// the owner file (#587).
			held, err := openLockDir(path)
			if err != nil {
				_ = os.RemoveAll(path)
				return "", nil, false, err
			}
			tok, err := writeLockOwner(held)
			if err != nil {
				_ = held.Close()
				_ = os.RemoveAll(path)
				return "", nil, false, err
			}
			host, _ := os.Hostname()
			_ = storeLockInfo(filepath.Join(path, "info"), lockInfo{
				pid: os.Getpid(), host: host, acquired: now, renewed: now, started: selfStartToken(),
			})
			// The copy the watchdog trusts (#537). Without it the watchdog
			// never kills this holder, so a failed write does not fail the run.
			_ = writeHolderRecord(workspace, held, holderRecord{
				token: tok, pid: os.Getpid(), host: host, started: selfStartToken(),
			})
			// omp and what it starts outlive this process if it is killed. The
			// tree is kept where a crash cannot erase it, so the next acquire or
			// the watchdog can end it.
			stopTree := func() {}
			if rec := newTreeRecorder(workspace, held, tok); rec != nil {
				stopTree = omp.SetTreeSink(rec.sink)
			}
			// Holding the lock, nothing else runs here: revert what a run
			// killed mid-flight wrote out of scope before anything adopts it
			// as a baseline, and sweep the scratch killed runs left.
			recoverCrashedRuns(workspace, orphansLive)
			sweepStaleScratch(workspace, time.Now())
			return tok, func() {
				stopTree()
				releaseRunLockRetrying(path, rpath, tok, held)
			}, true, nil
		} else if !os.IsExist(mkErr) {
			return "", nil, false, mkErr
		}
		return "", nil, false, nil
	}

	if tok, rel, ok, e := acquire(); ok || e != nil {
		return tok, rel, ok, e
	}
	if !lockReclaimable(path, now) {
		return "", nil, false, nil
	}

	// Serialize reclamation. Only the acquirer that creates .aeon/reclaim.lock
	// may remove the stale run.lock and recreate it; everyone else backs off and
	// retries on the next call. The guard is held for two syscalls, so a lingering
	// one older than reclaimLockStale is a mid-reclaim crash: break it and retry
	// the guard once.
	if !takeReclaimGuard(rpath) {
		return "", nil, false, nil
	}
	defer func() { _ = os.RemoveAll(rpath) }()

	// Re-check under the reclaim lock: the holder may have exited cleanly, or
	// another acquirer may have already taken over, while we waited.
	if tok, rel, ok, e := acquire(); ok || e != nil {
		return tok, rel, ok, e
	}
	if !lockReclaimable(path, now) {
		return "", nil, false, nil
	}
	// The reclaim used to be silent; say whose lock it was.
	if pid, host, acquired, _ := readLockInfo(filepath.Join(path, "info")); pid > 0 {
		fmt.Fprintf(os.Stderr, "aeon: reclaimed the run lock from a dead holder (pid %d on %s, held since %s)\n", pid, host, acquired.Local().Format("2006-01-02 15:04:05"))
	} else {
		fmt.Fprintln(os.Stderr, "aeon: reclaimed a stale run lock")
	}
	reaped := reapDeadHolderTree(workspace, path)
	orphansLive = reaped > 0
	if note := orphanReapNote(reaped); note != "" {
		fmt.Fprint(os.Stderr, note)
	}
	if err := os.RemoveAll(path); err != nil {
		return "", nil, false, err
	}
	return acquire()
}

// takeReclaimGuard makes one attempt at the reclaim guard
// (.aeon/reclaim.lock). A guard older than reclaimLockStale was left by a
// process that died holding it, so it is broken and the guard tried once more.
//
// A run can write under .aeon, so the age counts both ways: a guard stamped
// more than reclaimLockStale in the future would otherwise never age, and every
// release, reclaim and watchdog clear would wait on it forever (#586). Anything
// at the path that is not a directory (a file, or a link) is not a guard the
// engine made, so it is broken at once; a link is removed itself, never
// followed. The age is read on the real clock, the one that stamps the mtime.
func takeReclaimGuard(rpath string) bool {
	for i := 0; i < 2; i++ {
		mkErr := os.Mkdir(rpath, 0o700)
		if mkErr == nil {
			return true
		}
		if !os.IsExist(mkErr) {
			return false
		}
		st, sErr := os.Lstat(rpath)
		if sErr != nil {
			if os.IsNotExist(sErr) {
				continue // freed in between
			}
			return false
		}
		if !st.IsDir() {
			_ = os.Remove(rpath)
			continue
		}
		age := time.Since(st.ModTime())
		if age < 0 {
			age = -age
		}
		if age <= reclaimLockStale {
			return false
		}
		_ = os.RemoveAll(rpath)
	}
	return false
}

// releaseRunLockRetrying is the release AcquireRunLockToken hands back. It
// removes run.lock only while it is still this acquisition's lock: after a
// stale reclaim the lock there belongs to another run, and removing it would
// let a third run in beside that one (#538). The check and the remove happen
// under the reclaim guard, so a reclaim cannot swap the lock in between.
type releaseOutcome int

const (
	releaseDone      releaseOutcome = iota // removed, or no longer ours or already gone
	releaseGuardBusy                       // the reclaim guard stayed busy; try again
)

// tryReleaseRunLock makes one release attempt, waiting up to wait for the guard.
// Anything but a busy guard is final.
//
// The lock is ours when run.lock/owner still holds token, or, when a run has
// overwritten or deleted that file, when run.lock is still the very directory
// this process created (held, open since the acquire, see sameLockDir). A lock
// another run has taken since is a different directory with another token, so
// it is left alone. The holder record (writeHolderRecord) is removed when it
// is still this acquisition's. A run.lock that is not a directory came from a run (the
// engine only makes directories), so the entry itself is removed, never what a
// link points at; otherwise it would wait for the stale backstop (#587).
func tryReleaseRunLock(lockPath, rpath, token string, held *os.File, wait time.Duration) releaseOutcome {
	deadline := time.Now().Add(wait)
	for !takeReclaimGuard(rpath) {
		if time.Now().After(deadline) {
			return releaseGuardBusy
		}
		time.Sleep(20 * time.Millisecond)
	}
	defer func() { _ = os.RemoveAll(rpath) }()
	// This acquisition's holder record goes first, whatever became of
	// run.lock: once the release is over it names nothing.
	removeHolderRecord(filepath.Dir(filepath.Dir(lockPath)), token)
	removeTreeRecord(filepath.Dir(filepath.Dir(lockPath)), token)
	st, err := os.Lstat(lockPath)
	if err != nil {
		return releaseDone
	}
	if !st.IsDir() {
		_ = os.Remove(lockPath)
		return releaseDone
	}
	dir, err := openLockDir(lockPath)
	if err != nil {
		return releaseDone
	}
	owned := lockOwnedBy(dir, token) || sameLockDir(dir, held)
	_ = dir.Close()
	if owned {
		_ = os.RemoveAll(lockPath)
	}
	return releaseDone
}

// sameLockDir reports whether dir is the run.lock directory held has been open
// on since the acquire. The open handle keeps that directory's inode allocated
// even after it is removed, so a run.lock made later can never share its
// identity.
func sameLockDir(dir, held *os.File) bool {
	if held == nil {
		return false
	}
	a, err := dir.Stat()
	if err != nil {
		return false
	}
	b, err := held.Stat()
	return err == nil && os.SameFile(a, b)
}

// releaseRunLockRetrying releases the lock, and when the guard is busy keeps
// trying in the background (#582) rather than leaving the lock to the 60 minute
// backstop. The retry stops at the first final outcome, so it never touches a
// lock another run has since taken. held is closed once the release is over.
func releaseRunLockRetrying(lockPath, rpath, token string, held *os.File) {
	wait, every, limit := releaseGuardWait, releaseRetryEvery, releaseRetryFor
	done := func() {
		if held != nil {
			_ = held.Close()
		}
	}
	if tryReleaseRunLock(lockPath, rpath, token, held, wait) == releaseDone {
		done()
		return
	}
	releaseRetries.Add(1)
	go func() {
		defer releaseRetries.Done()
		defer done()
		stop := time.Now().Add(limit)
		for time.Now().Before(stop) {
			time.Sleep(every)
			if tryReleaseRunLock(lockPath, rpath, token, held, wait) == releaseDone {
				return
			}
		}
	}()
}

// newLockToken is a random owner token for one acquisition of the run lock.
func newLockToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// writeLockOwner writes a fresh owner token to run.lock/owner in the run.lock
// directory open at dir, the same way storeLockInfo writes info, and returns it.
func writeLockOwner(dir *os.File) (string, error) {
	tok, err := newLockToken()
	if err != nil {
		return "", err
	}
	if err := writeLockFileAt(dir, "owner", tok+"\n"); err != nil {
		return "", err
	}
	return tok, nil
}

// lockOwnedBy reports whether the run.lock directory open at dir is the one
// acquired with token. An empty token, or an owner file that is missing,
// unreadable or anything but a regular file, is never a match.
func lockOwnedBy(dir *os.File, token string) bool {
	if token == "" {
		return false
	}
	raw, err := readLockFileAt(dir, "owner")
	return err == nil && strings.TrimSpace(string(raw)) == token
}

// RunLockHeld reports whether a live holder has the workspace run lock right
// now, deciding it the way AcquireRunLock does (a lock whose holder died on this
// host, or that aged past the stale backstop, counts as free) without taking or
// reclaiming it. It is advisory, for a caller that wants to refuse an action up
// front instead of after a confirm: the lock can change hands right after it
// returns, so the action must still acquire the lock itself.
func RunLockHeld(workspace string, now time.Time) bool {
	path := filepath.Join(workspace, ".aeon", "run.lock")
	if _, err := os.Lstat(path); err != nil {
		return false
	}
	return !lockReclaimable(path, now)
}

// lockReclaimable reports whether a held run lock may be taken over: its holder
// is a dead process on this host, or it is older than the stale backstop.
func lockReclaimable(lockPath string, now time.Time) bool {
	if lockHolderDead(lockPath) {
		return true
	}
	// A holder is live only while ALL of its liveness evidence is fresh, so the
	// lock ages from whichever clock is older. RenewRunLock advances both
	// together every renewInterval, so a real holder keeps both current and is
	// never reclaimed; a divergence means one of them stopped being updated.
	//
	// Both are needed. The directory's mtime alone does not survive being carried
	// between checkouts: an instance that commits .aeon/ gets every mtime
	// reset to checkout time on each fresh clone, so an abandoned lock looks
	// brand new on every attempt and is never reclaimed - the run then fails
	// forever with a message promising it would be reclaimed on the next one.
	// The recorded lease alone is not enough either: a lock is created before its
	// first info write, so a crash in that window leaves no lease to age.
	st, err := os.Lstat(lockPath)
	if err != nil {
		return false
	}
	oldest := st.ModTime()
	if lease := lockReferenceTime(lockPath, oldest); lease.Before(oldest) {
		oldest = lease
	}
	return now.Sub(oldest) > runLockStale
}

// RenewRunLock rewrites the current run lock's lease heartbeat, extending it so
// neither the watchdog nor a reclaim treats the still-live holder as abandoned.
// It preserves pid/host/acquired/started and updates only renewed. It is a
// no-op (nil) when no lock is held, so a caller can renew unconditionally
// without racing the release: it never recreates a run.lock that is gone. It
// writes only the lock acquired with token (AcquireRunLockToken): a run.lock
// another run has taken since is left untouched and errLockNotOwned returned.
// The owner check and the writes go through one handle on the directory, so a
// lock swapped in between is never written.
func RenewRunLock(workspace, token string, now time.Time) error {
	lockInfoMu.Lock()
	defer lockInfoMu.Unlock()
	lockPath := filepath.Join(workspace, ".aeon", "run.lock")
	dir, err := openLockDir(lockPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // no lock held
		}
		return err
	}
	defer dir.Close()
	if !lockOwnedBy(dir, token) {
		return errLockNotOwned
	}
	var l lockInfo
	if raw, err := readLockFileAt(dir, "info"); err == nil {
		l = parseLockInfoBytes(raw)
	}
	if l.host == "" {
		l.host, _ = os.Hostname()
	}
	if l.pid == 0 {
		l.pid = os.Getpid()
	}
	if l.pid == os.Getpid() && l.started == "" {
		l.started = selfStartToken()
	}
	if l.acquired.IsZero() {
		l.acquired = now
	}
	l.renewed = now
	if err := writeLockFileAt(dir, "info", lockInfoBody(l)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // released or removed under us
		}
		return err
	}
	// Bump the lock directory's mtime too: it is the clock lockReclaimable reads,
	// so the heartbeat must move it forward, not only the info file's renewed field
	// (which the watchdog reads). Both age sources then track the same live lease.
	tv := unix.NsecToTimeval(now.UnixNano())
	return unix.Futimes(int(dir.Fd()), []unix.Timeval{tv, tv})
}

// storeLockInfo writes run.lock/info. A zero deadline is left out: the holder
// is between steps, or predates step deadlines.
//
// A run can write anywhere under .aeon, so nothing there is trusted: a
// symlink or named pipe at info would be written through or block, and a link
// at run.lock itself would put info in another directory. The file is written
// to a temp file and renamed over info, both relative to a run.lock opened
// without following links, so whatever sits at info is replaced and a
// run.lock that is a link, or gone, is refused rather than followed or
// recreated.
func storeLockInfo(infoPath string, l lockInfo) error {
	dir, err := openLockDir(filepath.Dir(infoPath))
	if err != nil {
		return err
	}
	defer dir.Close()
	return writeLockFileAt(dir, filepath.Base(infoPath), lockInfoBody(l))
}

// lockInfoBody is the run.lock/info text for l.
func lockInfoBody(l lockInfo) string {
	body := fmt.Sprintf("pid=%d\nhost=%s\nacquired=%s\nrenewed=%s\n", l.pid, l.host,
		l.acquired.UTC().Format(time.RFC3339), l.renewed.UTC().Format(time.RFC3339))
	if !l.deadline.IsZero() {
		body += "deadline=" + l.deadline.UTC().Format(time.RFC3339) + "\n"
	}
	if l.started != "" {
		body += "started=" + l.started + "\n"
	}
	return body
}

// writeLockFileAt replaces the file name in a run.lock directory opened with
// openLockDir: body goes to a temp file created without following links, which
// is then renamed over name (see storeLockInfo).
func writeLockFileAt(dir *os.File, name, body string) error {
	dfd := int(dir.Fd())
	tmp := "." + name + "-" + strconv.Itoa(os.Getpid()) + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	fd, err := unix.Openat(dfd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return &os.PathError{Op: "create", Path: filepath.Join(dir.Name(), tmp), Err: err}
	}
	f := os.NewFile(uintptr(fd), tmp)
	_, err = f.WriteString(body)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = unix.Renameat(dfd, tmp, dfd, name)
	}
	if err != nil {
		_ = unix.Unlinkat(dfd, tmp, 0)
	}
	return err
}

// selfStartToken is this process's start time (processStartToken), recorded in
// the lock so the watchdog can tell this process from a later one that reuses
// its pid. Empty where it cannot be read; the watchdog then never kills it.
var selfStartToken = sync.OnceValue(func() string {
	t, _ := processStartToken(os.Getpid())
	return t
})

// SetRunLockDeadline records when the step the lock holder is running must be
// done (an omp call's own time budget), or clears it with a zero time. It
// writes only a lock this process holds, so a delegated child running under its
// parent's lock never moves the parent's deadline, and it is a no-op when no
// lock is held (a run outside run-due, run or the TUI). Past the deadline plus
// lockDeadlineGrace the lease stops being renewed and the watchdog reaps the
// holder.
func SetRunLockDeadline(workspace string, deadline time.Time) error {
	lockInfoMu.Lock()
	defer lockInfoMu.Unlock()
	infoPath := filepath.Join(workspace, ".aeon", "run.lock", "info")
	l := parseLockInfo(infoPath)
	if l.pid != os.Getpid() {
		return nil
	}
	l.deadline = deadline
	return storeLockInfo(infoPath, l)
}

// lockOverdue reports whether a lock's holder is past its step deadline plus
// lockDeadlineGrace, and the deadline it missed.
func lockOverdue(infoPath string, now time.Time) (time.Time, bool) {
	d := readLockDeadline(infoPath)
	return d, !d.IsZero() && now.Sub(d) > lockDeadlineGrace
}

// renewLiveLock is one renewer tick: it renews the lease of the lock acquired
// with token, unless the holder is overdue (lockOverdue, errLockOverdue). A run
// stuck past its step deadline then stops looking alive, so the watchdog and a
// reclaim can act on it. A lock another run has since taken (a different owner
// token, even from this same process) is left alone and errLockNotOwned
// returned. nil means it renewed, or there was no lock to renew.
func renewLiveLock(workspace, token string, now time.Time) error {
	lockPath := filepath.Join(workspace, ".aeon", "run.lock")
	dir, err := openLockDir(lockPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	owned := lockOwnedBy(dir, token)
	_ = dir.Close()
	if !owned {
		return errLockNotOwned
	}
	if d, overdue := lockOverdue(filepath.Join(lockPath, "info"), now); overdue {
		fmt.Fprintf(os.Stderr, "run lock: step deadline %s passed more than %s ago; no longer renewing the lease\n",
			d.Format(time.RFC3339), lockDeadlineGrace)
		return errLockOverdue
	}
	return RenewRunLock(workspace, token, now)
}

// StartLockRenewal spawns a background heartbeat that renews the workspace run
// lock acquired with token (AcquireRunLockToken) every renewInterval until the
// returned stop is called. The caller starts it right after acquiring and
// defers stop alongside release, so a run that outlives a single renewInterval
// keeps its lease fresh, as long as it is inside its step deadline (see
// renewLiveLock). Once the lock belongs to another run the heartbeat ends: that
// lock is never this one's again. stop is idempotent.
func StartLockRenewal(workspace, token string) (stop func()) {
	done := make(chan struct{})
	var once sync.Once
	go func() {
		t := time.NewTicker(renewInterval)
		defer t.Stop()
		renewLoop(workspace, token, t.C, done)
	}()
	return func() { once.Do(func() { close(done) }) }
}

// renewLoop is the StartLockRenewal heartbeat: one renewLiveLock per tick until
// done is closed or the lock is found to belong to another run.
func renewLoop(workspace, token string, ticks <-chan time.Time, done <-chan struct{}) {
	for {
		select {
		case <-done:
			return
		case now := <-ticks:
			if errors.Is(renewLiveLock(workspace, token, now), errLockNotOwned) {
				return
			}
		}
	}
}

// lockHolderDead reports whether the run lock's recorded holder is a process on
// this host that is no longer running - a crashed run that never released. It is
// deliberately conservative: a lock with no readable pid, or one written on a
// different host (a shared-filesystem workspace), returns false so only the age
// backstop applies and a live holder elsewhere is never stolen.
func lockHolderDead(lockPath string) bool {
	pid, host, _, _ := readLockInfo(filepath.Join(lockPath, "info"))
	if pid <= 0 {
		return false
	}
	if self, _ := os.Hostname(); host != "" && host != self {
		return false
	}
	return !processAlive(pid)
}

// LockHolder describes who holds the workspace run lock, for a refusal
// message: the pid, host and when it took the lock (.aeon/run.lock/info),
// and the run still marked running in the ledger, if any. It returns "" when
// nothing is known. "another run holds this workspace" alone left the
// operator to guess which run, skill or process to wait for.
func LockHolder(workspace string) string {
	pid, host, acquired, _ := readLockInfo(filepath.Join(workspace, ".aeon", "run.lock", "info"))
	var parts []string
	if pid > 0 {
		p := fmt.Sprintf("pid %d", pid)
		if host != "" {
			p += " on " + host
		}
		if !acquired.IsZero() {
			p += ", since " + acquired.Local().Format("2006-01-02 15:04:05")
		}
		parts = append(parts, p)
	}
	if list, err := ledger.New(workspace).List(); err == nil {
		for _, r := range list {
			if r.Status == ledger.StatusRunning {
				parts = append(parts, "run "+r.ID+" ("+r.Skill+")")
				break
			}
		}
	}
	return strings.Join(parts, ", ")
}

// writableDirs are the workspace folders every run writes: the lock and run
// scratch (.aeon), its record (memory/events) and memory around it.
var writableDirs = []string{".aeon", "memory", "memory/events"}

// WorkspaceWritable checks that a run can write the folders it needs, by
// creating and removing a file in each. A read-only memory/ used to get as
// far as printing a "planned" record for a run that was never saved, then a
// raw "open .../memory/events/.tmp-...: permission denied". The error is one
// plain line naming the folder.
func WorkspaceWritable(workspace string) error {
	for _, rel := range writableDirs {
		dir := filepath.Join(workspace, filepath.FromSlash(rel))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("cannot write %s (%s): check the folder's permissions", rel, plainErr(err))
		}
		f, err := os.CreateTemp(dir, ".aeon-write-check-")
		if err != nil {
			return fmt.Errorf("cannot write %s (%s): check the folder's permissions", rel, plainErr(err))
		}
		name := f.Name()
		_ = f.Close()
		_ = os.Remove(name)
	}
	return nil
}

// plainErr is the bare reason of a path error ("permission denied"), without
// the operation and temp path around it.
func plainErr(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}
