package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
)

func lockInfoPath(ws string) string {
	return filepath.Join(ws, ".aeon", "run.lock", "info")
}

// The step deadline the runner records survives the renewer rewriting the
// lease, and clearing it removes it.
func TestRunLockDeadlineSurvivesRenewal(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	token, release, ok, err := AcquireRunLockToken(ws, now)
	if err != nil || !ok {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}
	defer release()
	dl := now.Add(10 * time.Minute)
	if err := SetRunLockDeadline(ws, dl); err != nil {
		t.Fatal(err)
	}
	if err := RenewRunLock(ws, token, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := readLockDeadline(lockInfoPath(ws)); !got.Equal(dl) {
		t.Fatalf("deadline after renewal = %v, want %v", got, dl)
	}
	if _, _, acq, ren := readLockInfo(lockInfoPath(ws)); !acq.Equal(now) || !ren.Equal(now.Add(2*time.Minute)) {
		t.Fatalf("acquired=%v renewed=%v", acq, ren)
	}
	if err := SetRunLockDeadline(ws, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got := readLockDeadline(lockInfoPath(ws)); !got.IsZero() {
		t.Fatalf("cleared deadline = %v", got)
	}
}

// Only the process holding the lock records a deadline in it: a delegated
// child running under its parent's lock must not move the parent's.
func TestRunLockDeadlineOnlyForItsHolder(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	writeLock(t, ws, os.Getpid()+1, now)
	if err := SetRunLockDeadline(ws, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := readLockDeadline(lockInfoPath(ws)); !got.IsZero() {
		t.Fatalf("another holder's lock got a deadline: %v", got)
	}
	// No lock at all is a no-op too.
	if err := SetRunLockDeadline(t.TempDir(), now); err != nil {
		t.Fatal(err)
	}
}

// The renewer keeps a lease alive while the step is inside its deadline plus
// the grace, and stops once it is past it, so a wedged run stops looking alive
// (#472).
func TestRenewerStopsPastTheStepDeadline(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	token, release, ok, err := AcquireRunLockToken(ws, now)
	if err != nil || !ok {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}
	defer release()
	dl := now.Add(10 * time.Minute)
	if err := SetRunLockDeadline(ws, dl); err != nil {
		t.Fatal(err)
	}
	inGrace := dl.Add(lockDeadlineGrace - time.Minute)
	if err := renewLiveLock(ws, token, inGrace); err != nil {
		t.Fatalf("a step inside its grace must be renewed: %v", err)
	}
	if _, _, _, ren := readLockInfo(lockInfoPath(ws)); !ren.Equal(inGrace) {
		t.Fatalf("renewed = %v, want %v", ren, inGrace)
	}
	if err := renewLiveLock(ws, token, dl.Add(lockDeadlineGrace+time.Minute)); !errors.Is(err, errLockOverdue) {
		t.Fatalf("a step past its deadline plus grace must not be renewed: %v", err)
	}
	if _, _, _, ren := readLockInfo(lockInfoPath(ws)); !ren.Equal(inGrace) {
		t.Fatalf("lease moved past the deadline: renewed = %v", ren)
	}
	// Between steps (no deadline) the lease is renewed as before.
	_ = SetRunLockDeadline(ws, time.Time{})
	if err := renewLiveLock(ws, token, dl.Add(2*lockDeadlineGrace)); err != nil {
		t.Fatalf("a holder between steps must be renewed: %v", err)
	}
}

// writeRenewingLock is a lock held by pid whose lease was just renewed, with a
// step deadline.
func writeRenewingLock(t *testing.T, root string, pid int, now, deadline time.Time) {
	t.Helper()
	dir := filepath.Join(root, ".aeon", "run.lock")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	host, _ := os.Hostname()
	if err := storeLockInfo(filepath.Join(dir, "info"), lockInfo{
		pid: pid, host: host, acquired: now.Add(-2 * time.Hour), renewed: now.Add(-time.Minute), deadline: deadline,
	}); err != nil {
		t.Fatal(err)
	}
}

// The watchdog reaps a live holder past its step deadline plus the grace even
// though its lease is fresh: the renewer is a goroutine of the stuck process,
// so the lease alone never ages (#472). Inside the grace it is left alone.
func TestWatchdogReapsARenewingLockPastItsDeadline(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)

	root := t.TempDir()
	writeRenewingLock(t, root, 4242, now, now.Add(-lockDeadlineGrace+time.Minute))
	res, err := watchdog(root, now, 0, failKill, aliveAlive, trustHolder)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "none" {
		t.Fatalf("inside the grace: res = %+v, want none", res)
	}

	root = t.TempDir()
	writeRenewingLock(t, root, 4242, now, now.Add(-lockDeadlineGrace-5*time.Minute))
	recordHolder(t, root, 4242, "")
	killed := 0
	res, err = watchdog(root, now, 0, func(int) error { killed++; return nil }, aliveAlive, trustHolder)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "killed-wedged" || killed != 1 {
		t.Fatalf("past the deadline: res = %+v killed=%d, want killed-wedged", res, killed)
	}
	if !strings.Contains(res.Detail, "past its step deadline") {
		t.Fatalf("detail = %q", res.Detail)
	}
	if _, err := os.Stat(filepath.Join(root, ".aeon", "run.lock")); !os.IsNotExist(err) {
		t.Fatal("the wedged holder's lock must be cleared")
	}
}

// run-due ticks that skip behind a held lock are counted; the streak alerts
// once at scheduler.lock_skip_alert_ticks, and a tick that gets the lock
// starts the count again.
func TestLockSkipStreakAlertsOnce(t *testing.T) {
	cfg := tickCfg(t, 0, true)
	cfg.Scheduler.LockSkipAlertTicks = 3
	writeRenewingLock(t, cfg.WorkspaceDir, 4242, tickT0, tickT0.Add(10*time.Minute))
	n := &tickNotifier{}
	at := tickT0
	for i := 1; i <= 5; i++ {
		if got := NoteLockSkip(context.Background(), cfg, Deps{Notify: n}, WatchdogResult{}, at); got != i {
			t.Fatalf("skip %d counted as %d", i, got)
		}
		at = at.Add(5 * time.Minute)
	}
	if len(n.sent) != 1 {
		t.Fatalf("alerts = %d after 5 skips at a limit of 3, want 1", len(n.sent))
	}
	m := n.sent[0]
	if m.Severity != channels.Error {
		t.Fatalf("severity = %q, want error", m.Severity)
	}
	if !strings.Contains(m.Body, "skipped 3 ticks in a row") || !strings.Contains(m.Body, "pid 4242") || !strings.Contains(m.Body, "step deadline") {
		t.Fatalf("body = %q", m.Body)
	}

	ResetLockSkips(cfg.WorkspaceDir)
	for i := 0; i < 3; i++ {
		NoteLockSkip(context.Background(), cfg, Deps{Notify: n}, WatchdogResult{}, at)
		at = at.Add(5 * time.Minute)
	}
	if len(n.sent) != 2 {
		t.Fatalf("alerts = %d after a new streak, want 2", len(n.sent))
	}
}

// A negative scheduler.lock_skip_alert_ticks turns the alert off.
func TestLockSkipAlertOff(t *testing.T) {
	cfg := tickCfg(t, 0, true)
	cfg.Scheduler.LockSkipAlertTicks = -1
	n := &tickNotifier{}
	for i := 0; i < defaultLockSkipAlertTicks+2; i++ {
		NoteLockSkip(context.Background(), cfg, Deps{Notify: n}, WatchdogResult{}, tickT0.Add(time.Duration(i)*5*time.Minute))
	}
	if len(n.sent) != 0 {
		t.Fatalf("alerts = %d with the alert off", len(n.sent))
	}
	if lockSkipLimit(&config.File{}) != defaultLockSkipAlertTicks {
		t.Fatal("unset limit must be the default")
	}
}

// When the watchdog left the holder alone because its pid could not be
// verified as a run of this engine, the alert says so, says when the lock
// frees, and does not tell anyone to stop a pid that may not be a run at all.
func TestLockSkipAlertNamesAnUnverifiedHolder(t *testing.T) {
	cfg := tickCfg(t, 0, true)
	cfg.Scheduler.LockSkipAlertTicks = 1
	writeRenewingLock(t, cfg.WorkspaceDir, 4242, tickT0, tickT0.Add(-2*lockDeadlineGrace))
	n := &tickNotifier{}
	NoteLockSkip(context.Background(), cfg, Deps{Notify: n}, WatchdogResult{Action: "none", PID: 4242, Unverified: true}, tickT0)
	if len(n.sent) != 1 {
		t.Fatalf("alerts = %d, want 1", len(n.sent))
	}
	body := n.sent[0].Body
	for _, want := range []string{"pid 4242 could not be verified as a run of this engine", "frees at the 60 minute backstop"} {
		if !strings.Contains(body, want) {
			t.Errorf("body %q does not say %q", body, want)
		}
	}
	for _, bad := range []string{"inside its time limits", "stop pid"} {
		if strings.Contains(body, bad) {
			t.Errorf("body %q still says %q", body, bad)
		}
	}

	// A holder inside its limits keeps the original wording.
	cfg2 := tickCfg(t, 0, true)
	cfg2.Scheduler.LockSkipAlertTicks = 1
	writeRenewingLock(t, cfg2.WorkspaceDir, 4242, tickT0, tickT0.Add(10*time.Minute))
	n2 := &tickNotifier{}
	NoteLockSkip(context.Background(), cfg2, Deps{Notify: n2}, WatchdogResult{Action: "none", PID: 4242}, tickT0)
	if len(n2.sent) != 1 || !strings.Contains(n2.sent[0].Body, "inside its time limits") {
		t.Fatalf("alerts = %+v, want the inside-its-limits wording", n2.sent)
	}
}

// The watchdog marks a holder it left alone because the pid did not verify,
// so run-due can tell the alert why.
func TestWatchdogMarksAnUnverifiedHolder(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	root := t.TempDir()
	writeRenewingLock(t, root, 4242, now, now.Add(-lockDeadlineGrace-5*time.Minute))
	var killed []int
	kill := func(p int) error { killed = append(killed, p); return nil }
	res, err := watchdog(root, now, 0, kill, aliveAlive, func(int, string) error { return errors.New("not ours") })
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "none" || !res.Unverified || len(killed) != 0 {
		t.Fatalf("res = %+v killed %v, want none, Unverified and no kill", res, killed)
	}
	root = t.TempDir()
	writeRenewingLock(t, root, 4242, now, now.Add(10*time.Minute))
	if res, _ := watchdog(root, now, 0, failKill, aliveAlive, trustHolder); res.Unverified {
		t.Fatalf("a holder inside its limits marked unverified: %+v", res)
	}
}
