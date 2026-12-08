package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// lockSkipFile is the workspace-relative record of run-due ticks skipped in a
// row because another run held the workspace lock. It sits in the gitignored
// state dir: it only ever describes ticks on this machine.
const lockSkipFile = ".aeon/lock-skips.json"

// defaultLockSkipAlertTicks is the streak that alerts when
// scheduler.lock_skip_alert_ticks is unset: two and a half hours at the default
// 5-minute tick, longer than any one skill may run (MaxSkillTimeout) plus its
// grace.
const defaultLockSkipAlertTicks = 30

type lockSkips struct {
	Count int       `json:"count"`
	Since time.Time `json:"since"`
}

// lockSkipLimit is scheduler.lock_skip_alert_ticks: 0 when the alert is off.
func lockSkipLimit(cfg *config.File) int {
	switch n := cfg.Scheduler.LockSkipAlertTicks; {
	case n < 0:
		return 0
	case n == 0:
		return defaultLockSkipAlertTicks
	default:
		return n
	}
}

// NoteLockSkip records a run-due tick that skipped because another run holds
// the workspace lock, and returns how many ticks in a row have now skipped.
// When the streak reaches scheduler.lock_skip_alert_ticks it queues one Error
// alert naming the holder: a tick that skips exits 0, so without it a wedged
// holder leaves every tick green while nothing runs (issue #472). The caller
// runs the watchdog first, so a holder past its step deadline is reaped rather
// than reported; wd is what that pass did, so the alert can say why the holder
// was left alone. It is best-effort: a failed read or write is not a failed
// tick.
func NoteLockSkip(ctx context.Context, cfg *config.File, deps Deps, wd WatchdogResult, now time.Time) int {
	deps = deps.withDefaults().withChannels(cfg)
	path := filepath.Join(cfg.WorkspaceDir, lockSkipFile)
	var st lockSkips
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &st)
	}
	if st.Count == 0 || st.Since.IsZero() {
		st = lockSkips{Since: now.UTC()}
	}
	st.Count++
	if raw, err := json.Marshal(st); err == nil {
		if err := ledger.WriteFileAtomic(path, append(raw, '\n'), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "lock skips: %v\n", err)
		}
	}
	limit := lockSkipLimit(cfg)
	if limit == 0 || st.Count != limit {
		return st.Count
	}
	infoPath := filepath.Join(cfg.WorkspaceDir, ".aeon", "run.lock", "info")
	pid, host, acquired, renewed := readLockInfo(infoPath)
	holder := fmt.Sprintf("pid %d", pid)
	if host != "" {
		holder += " on " + host
	}
	if !acquired.IsZero() {
		holder += ", acquired " + acquired.UTC().Format(time.RFC3339)
	}
	if !renewed.IsZero() {
		holder += ", lease renewed " + renewed.UTC().Format(time.RFC3339)
	}
	if d := readLockDeadline(infoPath); !d.IsZero() {
		holder += ", step deadline " + d.UTC().Format(time.RFC3339)
	}
	why := "The watchdog left it alone because it is inside its time limits.\n\nIf that run is stuck: aeon watchdog, or stop pid %d."
	if wd.Unverified {
		// The pid comes from a file a run can write: it may not be a run at all,
		// so the alert does not tell anyone to stop it.
		why = "The watchdog did not stop it because pid %d could not be verified as a run of this engine. The lock frees at the " +
			strconv.Itoa(int(runLockStale.Minutes())) + " minute backstop, once its lease has not been renewed for that long."
	}
	body := fmt.Sprintf("run-due has skipped %d ticks in a row since %s: another run holds the workspace lock (.aeon/run.lock: %s), so no skill has run. "+why,
		st.Count, st.Since.Format(time.RFC3339), holder, pid)
	fmt.Fprintln(os.Stderr, "lock skips: "+body)
	want := cfg.FindGrant(config.GrantWant{Cap: "sends_notifications", Runtime: Executor()}, now)
	tg := cfg.Channels.Telegram.Enabled && want != ""
	sl := cfg.Channels.Slack.Enabled && want != ""
	if !tg && !sl {
		return st.Count
	}
	queueTickAlert(ctx, cfg, deps, channels.OutboxItem{
		RunID:     "lock-skips-" + st.Since.UTC().Format("20060102T150405Z"),
		Skill:     "scheduler",
		Title:     withInstance(cfg, fmt.Sprintf("scheduler: %d ticks skipped behind a held run lock", st.Count)),
		Body:      body,
		Telegram:  tg,
		Slack:     sl,
		Severity:  channels.Error,
		ThreadKey: "run-lock",
	}, want, now)
	return st.Count
}

// ResetLockSkips ends a lock-skip streak: run-due calls it once it holds the
// workspace lock, so the next streak is counted (and alerted) afresh.
func ResetLockSkips(workspace string) {
	if err := os.Remove(filepath.Join(workspace, lockSkipFile)); err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(os.Stderr, "lock skips: %v\n", err)
	}
}
