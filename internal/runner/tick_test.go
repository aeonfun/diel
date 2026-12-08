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
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/tickwatch"
)

type tickNotifier struct {
	sent   []channels.Message
	status string
}

func (n *tickNotifier) Send(_ context.Context, m channels.Message) channels.Result {
	n.sent = append(n.sent, m)
	if n.status == ledger.NotifyFailed {
		return channels.Result{Status: ledger.NotifyFailed, Errors: map[string]string{"telegram": "boom"}}
	}
	return channels.Result{Status: ledger.NotifyDelivered}
}

func tickCfg(t *testing.T, silenceMinutes int, notify bool) *config.File {
	t.Helper()
	t.Setenv("GITHUB_ACTIONS", "")
	cfg := &config.File{WorkspaceDir: t.TempDir()}
	cfg.Scheduler.TickSilenceMinutes = silenceMinutes
	if notify {
		cfg.Channels.Telegram.Enabled = true
		cfg.Grants = map[string]config.Grant{"all": {Capabilities: []string{"sends_notifications"}, Runtime: "any"}}
	}
	return cfg
}

var tickT0 = time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

// warm records enough ticks at the given spacing for the instance's cadence to
// be known (no alert is raised before that), and returns the time of the last.
func warm(t *testing.T, cfg *config.File, n *tickNotifier, spacing time.Duration, event string) time.Time {
	t.Helper()
	at := tickT0
	for i := 0; i < 12; i++ {
		RecordTick(context.Background(), cfg, Deps{Notify: n}, at, event)
		at = at.Add(spacing)
	}
	if len(n.sent) != 0 {
		t.Fatalf("ordinary %v spacing alerted while warming up: %d", spacing, len(n.sent))
	}
	return at.Add(-spacing)
}

func TestRecordTickAlertsOnceAfterALongGap(t *testing.T) {
	cfg := tickCfg(t, 0, true)
	n := &tickNotifier{}
	deps := Deps{Notify: n}
	last := warm(t, cfg, n, 15*time.Minute, "")
	RecordTick(context.Background(), cfg, deps, last.Add(7*time.Hour), "")
	if len(n.sent) != 1 {
		t.Fatalf("a 7h gap sent %d alerts, want 1", len(n.sent))
	}
	m := n.sent[0]
	for _, want := range []string{"7h0m", "via local"} {
		if !strings.Contains(m.Body, want) {
			t.Errorf("alert body %q is missing %q", m.Body, want)
		}
	}
	if strings.Contains(m.Body, "resumed") {
		t.Errorf("alert body claims the silent source resumed: %q", m.Body)
	}
	if !m.Telegram || m.Severity != channels.Warn || m.ThreadKey != "tick-silence" {
		t.Fatalf("message = %+v", m)
	}
	if q, _ := channels.ListOutbox(cfg.WorkspaceDir); len(q) != 0 {
		t.Fatalf("a delivered alert stayed in the outbox: %+v", q)
	}
	RecordTick(context.Background(), cfg, deps, last.Add(7*time.Hour+15*time.Minute), "")
	if len(n.sent) != 1 {
		t.Fatal("the same gap alerted twice")
	}
}

// A pinger outage while cron trickles in irregularly is one outage: it alerts
// once, not on every late tick that ends another long gap.
func TestRecordTickAlertsOncePerOutage(t *testing.T) {
	cfg := tickCfg(t, 0, true)
	n := &tickNotifier{}
	last := warm(t, cfg, n, 15*time.Minute, "")
	for _, off := range []time.Duration{3 * time.Hour, 6 * time.Hour, 6*time.Hour + 20*time.Minute, 9 * time.Hour, 13 * time.Hour} {
		RecordTick(context.Background(), cfg, Deps{Notify: n}, last.Add(off), "")
	}
	if len(n.sent) != 1 {
		t.Fatalf("one outage sent %d alerts, want 1", len(n.sent))
	}
}

// The alert goes through the durable outbox: a failed send stays queued for
// DrainOutbox and is not queued a second time for the same outage.
func TestRecordTickQueuesAFailedAlertInTheOutbox(t *testing.T) {
	cfg := tickCfg(t, 0, true)
	n := &tickNotifier{}
	last := warm(t, cfg, n, 15*time.Minute, "")
	n.status = ledger.NotifyFailed
	RecordTick(context.Background(), cfg, Deps{Notify: n}, last.Add(7*time.Hour), "")
	q, _ := channels.ListOutbox(cfg.WorkspaceDir)
	if len(q) != 1 || q[0].Attempts != 1 || !strings.HasPrefix(q[0].RunID, "tick-silence-") || q[0].LastErr == "" {
		t.Fatalf("outbox = %+v", q)
	}
	n.status = ""
	if delivered, err := DrainOutbox(context.Background(), cfg, ledger.New(cfg.WorkspaceDir), Deps{Notify: n}); err != nil || delivered != 1 {
		t.Fatalf("drain delivered %d err %v", delivered, err)
	}
	if q, _ := channels.ListOutbox(cfg.WorkspaceDir); len(q) != 0 {
		t.Fatalf("drained alert still queued: %+v", q)
	}
}

// An outage longer than the record's retention prunes the old ticks when the
// first tick after it is written. The threshold must come from the record as it
// stood before that tick, or the longest outage is the one that goes unreported.
func TestRecordTickReportsAnOutageLongerThanTheRetention(t *testing.T) {
	cfg := tickCfg(t, 0, true)
	n := &tickNotifier{}
	last := warm(t, cfg, n, 15*time.Minute, "")
	RecordTick(context.Background(), cfg, Deps{Notify: n}, last.Add(5*24*time.Hour), "")
	if len(n.sent) != 1 || !strings.Contains(n.sent[0].Body, "120h") {
		t.Fatalf("a 5 day outage sent %d alerts: %v", len(n.sent), n.sent)
	}
}

// Before the cadence is known there is nothing to compare a gap against, so a
// new instance stays quiet instead of alerting on its first slow ticks.
func TestRecordTickIsQuietUntilTheCadenceIsKnown(t *testing.T) {
	cfg := tickCfg(t, 0, true)
	n := &tickNotifier{}
	RecordTick(context.Background(), cfg, Deps{Notify: n}, tickT0, "")
	RecordTick(context.Background(), cfg, Deps{Notify: n}, tickT0.Add(30*time.Hour), "")
	if len(n.sent) != 0 {
		t.Fatalf("alerted with two ticks on record: %d", len(n.sent))
	}
}

func TestRecordTickRespectsTheThresholdAndTheOffSwitch(t *testing.T) {
	cfg := tickCfg(t, 30, true)
	n := &tickNotifier{}
	last := warm(t, cfg, n, 5*time.Minute, "")
	RecordTick(context.Background(), cfg, Deps{Notify: n}, last.Add(45*time.Minute), "")
	if len(n.sent) != 1 {
		t.Fatalf("a 30m threshold must alert on 45m, sent %d", len(n.sent))
	}
	off := tickCfg(t, -1, true)
	n2 := &tickNotifier{}
	for i := 0; i < 12; i++ {
		RecordTick(context.Background(), off, Deps{Notify: n2}, tickT0.Add(time.Duration(i)*5*time.Minute), "")
	}
	RecordTick(context.Background(), off, Deps{Notify: n2}, tickT0.Add(48*time.Hour), "")
	if len(n2.sent) != 0 {
		t.Fatal("tick_silence_minutes < 0 must turn the alert off")
	}
	if ticks, _ := tickwatch.LoadLocal(off.WorkspaceDir); len(ticks) != 0 {
		t.Fatal("with the check off nothing is recorded")
	}
}

func TestRecordTickSendsNothingWithoutAChannelOrGrant(t *testing.T) {
	cfg := tickCfg(t, 0, false)
	n := &tickNotifier{}
	last := warm(t, cfg, n, 15*time.Minute, "")
	RecordTick(context.Background(), cfg, Deps{Notify: n}, last.Add(10*time.Hour), "")
	if len(n.sent) != 0 {
		t.Fatalf("sent %d messages with no channel enabled", len(n.sent))
	}
	if q, _ := channels.ListOutbox(cfg.WorkspaceDir); len(q) != 0 {
		t.Fatalf("queued an alert with no channel: %+v", q)
	}
}

// A cron-only instance ticks a few times a day; ordinary spacing there must not
// alert, while a gap well beyond its own cadence still does.
func TestRecordTickScalesToACronOnlyCadence(t *testing.T) {
	cfg := tickCfg(t, 0, true)
	n := &tickNotifier{}
	at := warm(t, cfg, n, 4*time.Hour, "")
	for i := 0; i < 8; i++ {
		at = at.Add(4 * time.Hour)
		RecordTick(context.Background(), cfg, Deps{Notify: n}, at, "")
	}
	if len(n.sent) != 0 {
		t.Fatalf("4h spacing on a cron-only instance alerted %d times", len(n.sent))
	}
	RecordTick(context.Background(), cfg, Deps{Notify: n}, at.Add(30*time.Hour), "")
	if len(n.sent) != 1 {
		t.Fatalf("a 30h gap on a 4h cadence sent %d alerts, want 1", len(n.sent))
	}
}

// Nothing tick-related is written under memory/ (the published tree) and the
// reconcile commit names no tick file: ticks never produce a commit.
func TestRecordTickWritesNothingThatIsCommitted(t *testing.T) {
	cfg := tickCfg(t, 0, false)
	n := &tickNotifier{}
	last := warm(t, cfg, n, 15*time.Minute, "")
	RecordTick(context.Background(), cfg, Deps{Notify: n}, last.Add(10*time.Hour), "")
	if _, err := os.Stat(filepath.Join(cfg.WorkspaceDir, "memory")); !os.IsNotExist(err) {
		t.Fatalf("a tick wrote under memory/: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.WorkspaceDir, filepath.FromSlash(tickwatch.LocalFile))); err != nil {
		t.Fatalf("the local record is missing: %v", err)
	}
	g := &pathCaptureGit{}
	if _, _, _, _, err := Maintain(context.Background(), cfg, Options{}, Deps{Git: g, Notify: n}); err != nil {
		t.Fatal(err)
	}
	for _, p := range g.paths {
		if strings.Contains(p, "tick") || strings.HasPrefix(p, ".aeon") {
			t.Fatalf("reconcile commits %q", p)
		}
	}
}

// actionsRunsGit is a Git whose run list is canned: the Actions path never
// touches the network in tests.
type actionsRunsGit struct {
	noopGit
	runs  []gitpub.WorkflowRun
	err   error
	calls int
}

func (g *actionsRunsGit) WorkflowRunsPage(_ context.Context, _, _ string, page, perPage int) ([]gitpub.WorkflowRun, error) {
	g.calls++
	if g.err != nil {
		return nil, g.err
	}
	lo := (page - 1) * perPage
	if lo >= len(g.runs) {
		return nil, nil
	}
	hi := min(lo+perPage, len(g.runs))
	return g.runs[lo:hi], nil
}

func actionsEnv(t *testing.T, runID string) {
	t.Helper()
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_REPOSITORY", "o/r")
	t.Setenv("GITHUB_WORKFLOW_REF", "o/r/.github/workflows/aeon.yml@refs/heads/main")
	t.Setenv("GITHUB_RUN_ID", runID)
}

// On Actions the history is the workflow's run list: this run ends a 7h gap
// after a steady pinger, so it alerts, and nothing is recorded on disk.
func TestRecordTickOnActionsReadsTheRunList(t *testing.T) {
	cfg := tickCfg(t, 0, true)
	actionsEnv(t, "500")
	now := tickT0.Add(10 * time.Hour)
	runs := []gitpub.WorkflowRun{{ID: 500, Event: "schedule", Status: "in_progress", CreatedAt: now.Add(-2 * time.Minute)}}
	pingerEnd := now.Add(-7 * time.Hour)
	for i := 0; i < 20; i++ {
		runs = append(runs, gitpub.WorkflowRun{ID: int64(499 - i), Event: "repository_dispatch", Conclusion: "success", CreatedAt: pingerEnd.Add(-time.Duration(i) * 15 * time.Minute)})
	}
	g := &actionsRunsGit{runs: runs}
	n := &tickNotifier{}
	RecordTick(context.Background(), cfg, Deps{Git: g, Notify: n}, now, "schedule")
	if len(n.sent) != 1 {
		t.Fatalf("sent %d alerts, want 1", len(n.sent))
	}
	if body := n.sent[0].Body; !strings.Contains(body, "6h58m") || !strings.Contains(body, "via dispatch") || !strings.Contains(body, "this tick, via schedule") {
		t.Fatalf("body = %q", body)
	}
	if _, err := os.Stat(filepath.Join(cfg.WorkspaceDir, filepath.FromSlash(tickwatch.LocalFile))); !os.IsNotExist(err) {
		t.Fatalf("an Actions tick wrote a local record: %v", err)
	}
	// The next run sees the run that ended the gap just before it: no repeat,
	// even though the earlier alert's publish never happened.
	runs = append([]gitpub.WorkflowRun{{ID: 501, Event: "repository_dispatch", Status: "in_progress", CreatedAt: now.Add(13 * time.Minute)}}, runs...)
	runs[1].Status, runs[1].Conclusion = "completed", "success"
	g.runs = runs
	actionsEnv(t, "501")
	RecordTick(context.Background(), cfg, Deps{Git: g, Notify: n}, now.Add(15*time.Minute), "repository_dispatch")
	if len(n.sent) != 1 {
		t.Fatalf("the next run re-alerted: %d", len(n.sent))
	}
}

// An API failure means no gap check this tick: no alert, no panic, no record.
func TestRecordTickOnActionsToleratesAnAPIFailure(t *testing.T) {
	cfg := tickCfg(t, 0, true)
	actionsEnv(t, "500")
	g := &actionsRunsGit{err: errors.New("http 502: bad gateway")}
	n := &tickNotifier{}
	RecordTick(context.Background(), cfg, Deps{Git: g, Notify: n}, tickT0, "schedule")
	if g.calls != 1 || len(n.sent) != 0 {
		t.Fatalf("calls %d, sent %d", g.calls, len(n.sent))
	}
	if q, _ := channels.ListOutbox(cfg.WorkspaceDir); len(q) != 0 {
		t.Fatalf("queued an alert on an API failure: %+v", q)
	}
}
