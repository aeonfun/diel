package heartbeat

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// fakeRun returns a TickDeps.Run that writes body as the heartbeat run's result
// file and hands back a matching record.
func fakeRun(t *testing.T, ws, body string) func(context.Context) (*ledger.Record, error) {
	t.Helper()
	return func(context.Context) (*ledger.Record, error) {
		dir := filepath.Join(ws, "output", "heartbeat")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		p := filepath.Join(dir, "run_hb.md")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			return nil, err
		}
		return &ledger.Record{ID: "run_hb", Skill: "heartbeat", Status: ledger.StatusCompleted, SkillSuccess: ledger.Bool(true), ResultPath: p}, nil
	}
}

func at(t time.Time) func() time.Time { return func() time.Time { return t } }

var t0 = time.Date(2026, 9, 9, 12, 0, 0, 0, time.UTC)

func TestTickNotDue(t *testing.T) {
	ws := t.TempDir()
	if _, err := Schedule(ws, t0.Add(time.Hour), t0, WakeFloor, "test"); err != nil {
		t.Fatal(err)
	}
	ran := false
	out, err := Tick(context.Background(), ws, TickConfig{}, TickDeps{
		Now: at(t0),
		Run: func(context.Context) (*ledger.Record, error) { ran = true; return nil, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Ran || ran {
		t.Fatalf("a not-due tick must not run the skill: Ran=%v ran=%v", out.Ran, ran)
	}
}

func TestTickIdle(t *testing.T) {
	ws := t.TempDir()
	out, err := Tick(context.Background(), ws, TickConfig{}, TickDeps{
		Now: at(t0),
		Run: fakeRun(t, ws, `{"function":"idle","why":"quiet","next_wake_minutes":45}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Ran || out.Decision.Function != Idle || out.ParseErr != nil {
		t.Fatalf("want ran idle, got ran=%v fn=%q err=%v", out.Ran, out.Decision.Function, out.ParseErr)
	}
	if out.Action != "idle" {
		t.Fatalf("action = %q", out.Action)
	}
	if !out.NextWake.Equal(t0.Add(45 * time.Minute)) {
		t.Fatalf("next wake = %s, want %s", out.NextWake, t0.Add(45*time.Minute))
	}
	// Idle is scored honest and the judgment is persisted to the ticks ledger.
	if !out.Score.Honest || out.Score.Kind != "idle" {
		t.Fatalf("idle should score honest: %+v", out.Score)
	}
	b, err := os.ReadFile(TicksPath(ws))
	if err != nil || !strings.Contains(string(b), `"kind":"idle"`) || !strings.Contains(string(b), `"honest":true`) {
		t.Fatalf("ticks log not written: %q %v", b, err)
	}
	// The wake is now persisted, so the immediate next tick is not due.
	due, _ := Due(ws, t0)
	if due {
		t.Fatal("wake was not persisted; loop would busy-spin")
	}
}

// TestTickFlagsBusyworkAgainstStream: a think that restates the last stream entry
// is judged busywork and recorded as dishonest in the ticks ledger (§17).
func TestTickFlagsBusyworkAgainstStream(t *testing.T) {
	ws := t.TempDir()
	prev := "The competitor shipped usage-based pricing so adoption is worth tracking closely."
	if err := appendStream(ws, "think", prev, t0.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	restate := `{"function":"think","text":"Adoption is worth tracking closely because the competitor shipped usage-based pricing.","why":"note"}`
	out, err := Tick(context.Background(), ws, TickConfig{}, TickDeps{
		Now: at(t0),
		Run: fakeRun(t, ws, restate),
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Score.Honest || out.Score.Kind != "busywork" {
		t.Fatalf("restated think should be busywork: %+v", out.Score)
	}
	b, _ := os.ReadFile(TicksPath(ws))
	if !strings.Contains(string(b), `"kind":"busywork"`) {
		t.Fatalf("busywork not recorded in ticks log: %q", b)
	}
}

func TestTickActDelegates(t *testing.T) {
	ws := t.TempDir()
	var gotParent, gotChild, gotVar string
	var gotHandoff *ledger.Handoff
	deps := TickDeps{
		Now: at(t0),
		Run: fakeRun(t, ws, "here goes:\n```json\n"+`{"function":"act","skill":"digest","var":"since=2026-09-01","handoff":{"type":"epoch.spec","version":1,"payload":{"spec_path":"output/spec/latest.json"}},"why":"PRs piled up"}`+"\n```"),
		Delegate: func(_ context.Context, parent, child, v string, h *ledger.Handoff) (*ledger.Record, error) {
			gotParent, gotChild, gotVar = parent, child, v
			gotHandoff = h
			return &ledger.Record{ID: "run_child", Skill: child, ParentRunID: parent}, nil
		},
	}
	out, err := Tick(context.Background(), ws, TickConfig{}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if gotParent != "run_hb" || gotChild != "digest" || gotVar != "since=2026-09-01" {
		t.Fatalf("delegate called with (%q,%q,%q)", gotParent, gotChild, gotVar)
	}
	if gotHandoff == nil || gotHandoff.Ref() != "epoch.spec@v1" {
		t.Fatalf("typed handoff not delegated: %+v", gotHandoff)
	}
	if out.Child == nil || out.Child.ID != "run_child" {
		t.Fatalf("child run not surfaced: %+v", out.Child)
	}
	if !strings.Contains(out.Action, "delegated digest") {
		t.Fatalf("action = %q", out.Action)
	}
}

func TestTickActWithoutDelegateWiredIsError(t *testing.T) {
	ws := t.TempDir()
	out, err := Tick(context.Background(), ws, TickConfig{}, TickDeps{
		Now: at(t0),
		Run: fakeRun(t, ws, `{"function":"act","skill":"digest","why":"x"}`),
	})
	if err == nil {
		t.Fatal("act with no Delegate wired must error")
	}
	if out.Decision.Function != Act {
		t.Fatalf("decision should still parse as act, got %q", out.Decision.Function)
	}
}

func TestTickGoalsFormsIntention(t *testing.T) {
	ws := t.TempDir()
	_, err := Tick(context.Background(), ws, TickConfig{}, TickDeps{
		Now: at(t0),
		Run: fakeRun(t, ws, `{"function":"goals","note":"track the reliability stack landing","why":"recurs"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	open, err := OpenIntentions(ws)
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 1 || open[0].Note != "track the reliability stack landing" || open[0].SourceRun != "run_hb" {
		t.Fatalf("intention not formed as expected: %+v", open)
	}
}

func TestTickGoalsTendsExistingIntention(t *testing.T) {
	ws := t.TempDir()
	in, err := Add(ws, "ship c2", "seed", t0.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Tick(context.Background(), ws, TickConfig{}, TickDeps{
		Now: at(t0),
		Run: fakeRun(t, ws, `{"function":"goals","intention_id":"`+in.ID+`","why":"advancing"}`),
	}); err != nil {
		t.Fatal(err)
	}
	got, err := Get(ws, in.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != Tending {
		t.Fatalf("intention status = %q, want tending", got.Status)
	}
}

func TestTickShareQueuesOutboxWhenChannelEnabled(t *testing.T) {
	ws := t.TempDir()
	_, err := Tick(context.Background(), ws, TickConfig{TelegramEnabled: true}, TickDeps{
		Now: at(t0),
		Run: fakeRun(t, ws, `{"function":"share","message":"the CAS branch is unblocked now","why":"operator asked"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	items, err := channels.ListOutbox(ws)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Body != "the CAS branch is unblocked now" || !items[0].Telegram {
		t.Fatalf("outbox item wrong: %+v", items)
	}
}

// TestTickShareKeepsTheRunOwnOutboxItem: a share is queued under its own key,
// so an item the tick's own run left in the outbox (a failed send still being
// retried) is not overwritten with the share text and its attempt count reset.
// The share's key also survives dead-lettering and an operator retry.
func TestTickShareKeepsTheRunOwnOutboxItem(t *testing.T) {
	ws := t.TempDir()
	own := channels.OutboxItem{RunID: "run_hb", Skill: "monolith", Title: "monolith", Body: "run output", Telegram: true, Attempts: 3}
	if err := channels.SaveOutbox(ws, own); err != nil {
		t.Fatal(err)
	}
	if _, err := Tick(context.Background(), ws, TickConfig{TelegramEnabled: true}, TickDeps{
		Now: at(t0),
		Run: fakeRun(t, ws, `{"function":"share","message":"worth telling","why":"x"}`),
	}); err != nil {
		t.Fatal(err)
	}
	items, err := channels.ListOutbox(ws)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]channels.OutboxItem{}
	for _, it := range items {
		byID[it.RunID] = it
	}
	if got := byID["run_hb"]; len(items) != 2 || got.Body != "run output" || got.Attempts != 3 {
		t.Fatalf("the run's own item must be kept as it was, got %+v", items)
	}
	share := byID[ShareOutboxID("run_hb")]
	if share.Body != "worth telling" || share.Attempts != 0 {
		t.Fatalf("the share must be queued under its own key, got %+v", items)
	}
	if err := channels.DeadLetter(ws, share); err != nil {
		t.Fatal(err)
	}
	if err := channels.RetryDead(ws, share.RunID); err != nil {
		t.Fatalf("a dead-lettered share must be retryable by its key: %v", err)
	}
	if items, _ := channels.ListOutbox(ws); len(items) != 2 {
		t.Fatalf("retry must requeue the share beside the run's item, got %+v", items)
	}
}

// TestTickShareNeedsNotificationGrant: a share goes out under the
// sends_notifications grant like any notification. With no grant left (missing
// or at max_daily_actions) it is logged to the stream instead of queued; with
// one it is queued and one action is charged to that grant.
func TestTickShareNeedsNotificationGrant(t *testing.T) {
	ws := t.TempDir()
	out, err := Tick(context.Background(), ws, TickConfig{TelegramEnabled: true}, TickDeps{
		Now:         at(t0),
		Run:         fakeRun(t, ws, `{"function":"share","message":"over the cap","why":"x"}`),
		ShareGrant:  func(time.Time) string { return "" },
		ChargeGrant: func(string, time.Time) { t.Fatal("a suppressed share must not charge a grant") },
	})
	if err != nil {
		t.Fatal(err)
	}
	if items, _ := channels.ListOutbox(ws); len(items) != 0 {
		t.Fatalf("a share with no grant must not queue: %+v", items)
	}
	if !strings.Contains(out.Action, "suppressed") {
		t.Fatalf("action = %q", out.Action)
	}
	if body, _ := os.ReadFile(StreamPath(ws)); !strings.Contains(string(body), "over the cap") {
		t.Fatalf("suppressed share must land in the stream: %s", body)
	}

	ws = t.TempDir()
	var charged []string
	if _, err := Tick(context.Background(), ws, TickConfig{TelegramEnabled: true}, TickDeps{
		Now:         at(t0),
		Run:         fakeRun(t, ws, `{"function":"share","message":"worth telling","why":"x"}`),
		ShareGrant:  func(time.Time) string { return "notify" },
		ChargeGrant: func(g string, _ time.Time) { charged = append(charged, g) },
	}); err != nil {
		t.Fatal(err)
	}
	if items, _ := channels.ListOutbox(ws); len(items) != 1 {
		t.Fatalf("a granted share must queue: %+v", items)
	}
	if len(charged) != 1 || charged[0] != "notify" {
		t.Fatalf("a queued share must charge its grant once, got %v", charged)
	}
}

func TestTickShareSuppressedWithNoChannel(t *testing.T) {
	ws := t.TempDir()
	out, err := Tick(context.Background(), ws, TickConfig{}, TickDeps{
		Now: at(t0),
		Run: fakeRun(t, ws, `{"function":"share","message":"nobody is listening","why":"x"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if items, _ := channels.ListOutbox(ws); len(items) != 0 {
		t.Fatalf("share must not queue with no channel: %+v", items)
	}
	body, err := os.ReadFile(StreamPath(ws))
	if err != nil {
		t.Fatalf("share with no channel must fall back to the stream: %v", err)
	}
	if !strings.Contains(string(body), "nobody is listening") || !strings.Contains(string(body), "suppressed") {
		t.Fatalf("stream missing the suppressed share: %s", body)
	}
	if !strings.Contains(out.Action, "suppressed") {
		t.Fatalf("action = %q", out.Action)
	}
}

func TestTickThinkAppendsStream(t *testing.T) {
	ws := t.TempDir()
	if _, err := Tick(context.Background(), ws, TickConfig{}, TickDeps{
		Now: at(t0),
		Run: fakeRun(t, ws, `{"function":"think","text":"c2 needs the daemon hook next","why":"advance"}`),
	}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(StreamPath(ws))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "think") || !strings.Contains(string(body), "c2 needs the daemon hook next") {
		t.Fatalf("stream entry missing: %s", body)
	}
}

func TestTickBackstopsOnGarbageOutputButStillReschedules(t *testing.T) {
	ws := t.TempDir()
	out, err := Tick(context.Background(), ws, TickConfig{DefaultWakeMinutes: 30}, TickDeps{
		Now: at(t0),
		Run: fakeRun(t, ws, "HEARTBEAT_OK"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.ParseErr == nil || out.Decision.Function != Idle || out.Action != "idle" {
		t.Fatalf("garbage output must backstop to idle: err=%v fn=%q action=%q", out.ParseErr, out.Decision.Function, out.Action)
	}
	if !out.NextWake.Equal(t0.Add(30 * time.Minute)) {
		t.Fatalf("backstop tick must still reschedule (default 30m), got %s", out.NextWake)
	}
}

func TestTickFailedRunWithoutDecisionSkipsAndReschedules(t *testing.T) {
	ws := t.TempDir()
	failure := "usage gate: quota unavailable"
	out, err := Tick(context.Background(), ws, TickConfig{DefaultWakeMinutes: 30}, TickDeps{
		Now: at(t0),
		Run: func(context.Context) (*ledger.Record, error) {
			return &ledger.Record{
				ID:           "run_gated",
				Skill:        "heartbeat",
				Status:       ledger.StatusCompleted,
				SkillSuccess: ledger.Bool(false),
				Error:        failure,
			}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Ran || out.RunFailure != failure {
		t.Fatalf("failed tick = ran=%v failure=%q", out.Ran, out.RunFailure)
	}
	if out.Decision.Function != "" || out.Score.Honest || out.Score.Kind != "" {
		t.Fatalf("failed tick must not become a scored decision: decision=%+v score=%+v", out.Decision, out.Score)
	}
	if out.Action != "tick skipped" {
		t.Fatalf("action = %q", out.Action)
	}
	if !out.NextWake.Equal(t0.Add(30 * time.Minute)) {
		t.Fatalf("failed tick must reschedule (default 30m), got %s", out.NextWake)
	}
	if _, err := os.Stat(TicksPath(ws)); !os.IsNotExist(err) {
		t.Fatalf("failed tick must not write an idle-honesty record: %v", err)
	}
}

func TestTickRunErrorIsReturned(t *testing.T) {
	ws := t.TempDir()
	out, err := Tick(context.Background(), ws, TickConfig{}, TickDeps{
		Now: at(t0),
		Run: func(context.Context) (*ledger.Record, error) { return nil, errors.New("omp exit 1") },
	})
	if err == nil || !strings.Contains(err.Error(), "omp exit 1") {
		t.Fatalf("run error must propagate, got %v", err)
	}
	if !out.Ran {
		t.Fatal("Ran should be true once the run was attempted")
	}
}

// TestTickRunErrorStillReschedules: a tick whose run errored must still move the
// wake out of the past. Otherwise the loop stays due and every daemon tick pays
// for another monolith run.
func TestTickRunErrorStillReschedules(t *testing.T) {
	ws := t.TempDir()
	out, err := Tick(context.Background(), ws, TickConfig{DefaultWakeMinutes: 30}, TickDeps{
		Now: at(t0),
		Run: func(context.Context) (*ledger.Record, error) { return nil, errors.New("omp exit 1") },
	})
	if err == nil || !strings.Contains(err.Error(), "omp exit 1") {
		t.Fatalf("run error must propagate, got %v", err)
	}
	if !out.NextWake.Equal(t0.Add(30 * time.Minute)) {
		t.Fatalf("errored tick must reschedule at the default wake, got %s", out.NextWake)
	}
	if due, _ := Due(ws, t0.Add(time.Minute)); due {
		t.Fatal("errored tick left the wake in the past; the next daemon tick would rerun it")
	}
}

// TestTickCarryOutErrorStillReschedules: an act the loop could not carry out
// still schedules the next wake (the floor when no default is set).
func TestTickCarryOutErrorStillReschedules(t *testing.T) {
	ws := t.TempDir()
	out, err := Tick(context.Background(), ws, TickConfig{}, TickDeps{
		Now: at(t0),
		Run: fakeRun(t, ws, `{"function":"act","skill":"digest","why":"x"}`),
		Delegate: func(context.Context, string, string, string, *ledger.Handoff) (*ledger.Record, error) {
			return nil, errors.New("delegate refused")
		},
	})
	if err == nil || !strings.Contains(err.Error(), "delegate refused") {
		t.Fatalf("carry-out error must propagate, got %v", err)
	}
	if !out.NextWake.Equal(t0.Add(WakeFloor)) {
		t.Fatalf("errored tick must reschedule at the floor, got %s", out.NextWake)
	}
	if due, _ := Due(ws, t0.Add(time.Minute)); due {
		t.Fatal("errored tick left the wake in the past; the next daemon tick would rerun it")
	}
}

// TestTickRunErrorDuringInterruptSkipsReschedule reproduces the TUI's
// quit/ctrl+x on a tick it started (startTick in internal/tui/ops_extra.go,
// which owns the ctx's cancel func): the tick's own ctx is already canceled
// when deps.Run returns its error. The old behavior rescheduled exactly like
// any other run failure, writing "tick error: context canceled" into the
// persisted wake and pushing it out by DefaultWakeMinutes - a deliberate
// interrupt, backed off and mislabeled as a failure. The fix must leave the
// wake exactly where a prior Schedule call left it.
func TestTickRunErrorDuringInterruptSkipsReschedule(t *testing.T) {
	ws := t.TempDir()
	if _, err := Schedule(ws, t0.Add(-time.Minute), t0.Add(-time.Hour), WakeFloor, "previous wake"); err != nil {
		t.Fatal(err)
	}
	before, _, err := Next(ws)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runErr := errors.New("run interrupted before it finished")
	out, err := Tick(ctx, ws, TickConfig{DefaultWakeMinutes: 30}, TickDeps{
		Now: at(t0),
		Run: func(context.Context) (*ledger.Record, error) { return nil, runErr },
	})
	if err == nil || !strings.Contains(err.Error(), "interrupted") || !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted tick error = %v, want it to name the interrupt and wrap context.Canceled", err)
	}
	if !errors.Is(err, runErr) {
		t.Fatalf("interrupted tick error = %v, want it to wrap the run's own error too", err)
	}
	if !out.NextWake.IsZero() {
		t.Fatalf("interrupted tick must not report a new wake, got %s", out.NextWake)
	}
	after, _, err := Next(ws)
	if err != nil {
		t.Fatal(err)
	}
	if !after.At.Equal(before.At) || after.Reason != before.Reason {
		t.Fatalf("interrupted tick rewrote the wake: before %+v, after %+v", before, after)
	}
}

// TestTickCarryOutErrorDuringInterruptStillSchedules is the same interrupt at
// the carryOut step (an act's Delegate call cut off by the same ctx). Here the
// run already succeeded, was paid for and logged its tick, so the tick must not
// stay due (that would rerun a whole monolith): it takes the decision's own
// wake, labelled as interrupted rather than as a tick error.
func TestTickCarryOutErrorDuringInterruptStillSchedules(t *testing.T) {
	ws := t.TempDir()
	if _, err := Schedule(ws, t0.Add(-time.Minute), t0.Add(-time.Hour), WakeFloor, "previous wake"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out, err := Tick(ctx, ws, TickConfig{DefaultWakeMinutes: 30}, TickDeps{
		Now: at(t0),
		Run: fakeRun(t, ws, `{"function":"act","skill":"digest","why":"x","next_wake_minutes":90}`),
		Delegate: func(ctx context.Context, _, _, _ string, _ *ledger.Handoff) (*ledger.Record, error) {
			return nil, ctx.Err()
		},
	})
	if err == nil || !strings.Contains(err.Error(), "interrupted") || !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted tick error = %v, want it to name the interrupt and wrap context.Canceled", err)
	}
	if !out.NextWake.Equal(t0.Add(90 * time.Minute)) {
		t.Fatalf("interrupted carry-out must take the decision's own wake, got %s", out.NextWake)
	}
	after, _, err := Next(ws)
	if err != nil {
		t.Fatal(err)
	}
	if after.Reason != "act: x (interrupted)" {
		t.Fatalf("interrupted carry-out wake reason = %q, want the decision's reason marked interrupted", after.Reason)
	}
	if due, _ := Due(ws, t0.Add(time.Minute)); due {
		t.Fatal("interrupted carry-out left the tick due; the next daemon tick would rerun a paid monolith")
	}
}

// TestTickRunDeadlineStillReschedules: only cancellation is an interrupt. A
// deadline is a timeout, a real failure, so it must still back off through
// rescheduleAfterError; otherwise a per-tick timeout would leave a failed tick
// due and pay for it again every cycle.
func TestTickRunDeadlineStillReschedules(t *testing.T) {
	ws := t.TempDir()
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	out, err := Tick(ctx, ws, TickConfig{DefaultWakeMinutes: 30}, TickDeps{
		Now: at(t0),
		Run: func(ctx context.Context) (*ledger.Record, error) { return nil, ctx.Err() },
	})
	if err == nil || !errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("deadline tick error = %v, want a plain tick error wrapping context.DeadlineExceeded", err)
	}
	if !out.NextWake.Equal(t0.Add(30 * time.Minute)) {
		t.Fatalf("deadline tick must reschedule at the default wake, got %s", out.NextWake)
	}
	after, _, err := Next(ws)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(after.Reason, "tick error: ") {
		t.Fatalf("deadline tick wake reason = %q, want a tick error", after.Reason)
	}
}

func TestSpendTodaySumsMonolithAndItsChildren(t *testing.T) {
	since := t0.Add(-time.Hour)
	done := func(x time.Time) *time.Time { return &x }
	recs := []*ledger.Record{
		{ID: "m1", Skill: "monolith", CompletedAt: done(t0), Usage: ledger.Usage{CostUSD: 0.02}},
		{ID: "c1", Skill: "digest", ParentRunID: "m1", CompletedAt: done(t0), Usage: ledger.Usage{CostUSD: 0.05}},
		{ID: "s1", Skill: "digest", CompletedAt: done(t0), Usage: ledger.Usage{CostUSD: 9.00}},                        // scheduled, not the loop's
		{ID: "m0", Skill: "monolith", CompletedAt: done(since.Add(-time.Minute)), Usage: ledger.Usage{CostUSD: 1.00}}, // before the window
		{ID: "mp", Skill: "monolith", CompletedAt: nil, Usage: ledger.Usage{CostUSD: 1.00}},                           // still running
	}
	got := SpendToday(recs, since, ledger.CostList)
	if got != 0.07 {
		t.Fatalf("SpendToday = %v, want 0.07 (0.02 monolith + 0.05 its child)", got)
	}
}

func TestSpendTodayIncludesGrandchildren(t *testing.T) {
	since := t0.Add(-time.Hour)
	done := func(x time.Time) *time.Time { return &x }
	recs := []*ledger.Record{
		{ID: "m1", Skill: "monolith", CompletedAt: done(t0), Usage: ledger.Usage{CostUSD: 0.02}},
		{ID: "c1", Skill: "digest", ParentRunID: "m1", CompletedAt: done(t0), Usage: ledger.Usage{CostUSD: 0.05}},
		{ID: "g1", Skill: "github-monitor", ParentRunID: "c1", CompletedAt: done(t0), Usage: ledger.Usage{CostUSD: 0.10}}, // grandchild
		{ID: "s1", Skill: "digest", CompletedAt: done(t0), Usage: ledger.Usage{CostUSD: 9.00}},                            // scheduled, not the loop's
	}
	got := SpendToday(recs, since, ledger.CostList)
	if got != 0.17 {
		t.Fatalf("SpendToday = %v, want 0.17 (0.02 monolith + 0.05 child + 0.10 grandchild)", got)
	}
}

// TestLastStreamEntryHandlesHeadingInBody: an entry body that itself contains a
// "## " markdown heading must not split the entry. lastStreamEntry returns the
// whole body of the last entry, not a fragment.
func TestLastStreamEntryHandlesHeadingInBody(t *testing.T) {
	ws := t.TempDir()
	if err := appendStream(ws, "think", "first entry", t0.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	body := "intro line\n## a heading inside the body\nmore text"
	if err := appendStream(ws, "learn", body, t0); err != nil {
		t.Fatal(err)
	}
	if got := lastStreamEntry(ws); got != body {
		t.Fatalf("lastStreamEntry = %q, want %q", got, body)
	}
}

func TestTickSkipsWhenCostCapReached(t *testing.T) {
	ws := t.TempDir()
	ran := false
	out, err := Tick(context.Background(), ws, TickConfig{DailyCostCapUSD: 1.00}, TickDeps{
		Now:   at(t0),
		Run:   func(context.Context) (*ledger.Record, error) { ran = true; return nil, nil },
		Spend: func() (float64, error) { return 1.25, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if ran || out.Ran {
		t.Fatal("a capped tick must not run the skill")
	}
	if !strings.Contains(out.Action, "cap $1.00") {
		t.Fatalf("action = %q", out.Action)
	}
	// It still reschedules so the loop backs off instead of re-checking every cycle.
	if !out.NextWake.Equal(t0.Add(cappedWakeMinutes * time.Minute)) {
		t.Fatalf("capped tick next wake = %s, want %s", out.NextWake, t0.Add(cappedWakeMinutes*time.Minute))
	}
	if due, _ := Due(ws, t0); due {
		t.Fatal("capped tick did not persist a wake")
	}
}

func TestTickRunsWhenUnderCostCap(t *testing.T) {
	ws := t.TempDir()
	out, err := Tick(context.Background(), ws, TickConfig{DailyCostCapUSD: 1.00}, TickDeps{
		Now:   at(t0),
		Run:   fakeRun(t, ws, `{"function":"idle","why":"quiet"}`),
		Spend: func() (float64, error) { return 0.30, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Ran || out.Decision.Function != Idle {
		t.Fatalf("under-cap tick should run: ran=%v fn=%q", out.Ran, out.Decision.Function)
	}
}

func TestTickIgnoresCapWhenUnset(t *testing.T) {
	ws := t.TempDir()
	out, err := Tick(context.Background(), ws, TickConfig{}, TickDeps{
		Now:   at(t0),
		Run:   fakeRun(t, ws, `{"function":"idle","why":"x"}`),
		Spend: func() (float64, error) { return 999, nil }, // huge, but cap is 0 -> not consulted
	})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Ran {
		t.Fatal("cap of 0 must not gate the tick")
	}
}

func TestTickNextWakeIsFloored(t *testing.T) {
	ws := t.TempDir()
	out, err := Tick(context.Background(), ws, TickConfig{}, TickDeps{
		Now: at(t0),
		Run: fakeRun(t, ws, `{"function":"idle","why":"x","next_wake_minutes":1}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !out.NextWake.Equal(t0.Add(WakeFloor)) {
		t.Fatalf("next wake = %s, want floored to %s", out.NextWake, t0.Add(WakeFloor))
	}
}

// A run Aeon Next rejected (it broke its write scope) still leaves the agent's
// text in the result file, wrapped in a rejection notice. That text can parse as
// a decision, and acting on it would start a child skill on the say-so of a run
// the engine did not accept.
func TestTickDoesNotCarryOutADecisionFromAFailedRun(t *testing.T) {
	rejected := "# Rejected Aeon Next result\n\n**Final status:** failed\n\nAeon rejected this run because scope enforcement found: `modified:aeon.toml`. The agent output below is preserved for investigation and is not an accepted clean or successful result.\n\n## Unaccepted agent output\n\n```json\n%s\n```\n"
	decisions := map[string]string{
		"act":    `{"function":"act","skill":"deploy","why":"ship it"}`,
		"share":  `{"function":"share","message":"hello operator","why":"x"}`,
		"goals":  `{"function":"goals","note":"track something new","why":"x"}`,
		"think":  `{"function":"think","text":"a thought","why":"x"}`,
		"waking": `{"function":"act","skill":"deploy","next_wake_minutes":1}`,
	}
	runs := map[string]func(body string) *ledger.Record{
		"scope broken": func(body string) *ledger.Record {
			return &ledger.Record{ID: "run_hb", Skill: "heartbeat", Status: ledger.StatusCompleted, SkillSuccess: ledger.Bool(false), ScopeOK: ledger.Bool(false), ResultPath: body}
		},
		"success undecided": func(body string) *ledger.Record {
			return &ledger.Record{ID: "run_hb", Skill: "heartbeat", Status: ledger.StatusCompleted, ResultPath: body}
		},
	}
	for rname, mk := range runs {
		for dname, decision := range decisions {
			t.Run(rname+"/"+dname, func(t *testing.T) {
				ws := t.TempDir()
				delegated := false
				out, err := Tick(context.Background(), ws, TickConfig{DefaultWakeMinutes: 30}, TickDeps{
					Now: at(t0),
					Run: func(context.Context) (*ledger.Record, error) {
						dir := filepath.Join(ws, "output", "heartbeat")
						if err := os.MkdirAll(dir, 0o755); err != nil {
							return nil, err
						}
						p := filepath.Join(dir, "run_hb.md")
						if err := os.WriteFile(p, []byte(strings.Replace(rejected, "%s", decision, 1)), 0o644); err != nil {
							return nil, err
						}
						return mk(p), nil
					},
					Delegate: func(context.Context, string, string, string, *ledger.Handoff) (*ledger.Record, error) {
						delegated = true
						return &ledger.Record{ID: "run_child"}, nil
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				if delegated || out.Child != nil {
					t.Fatalf("a child was started from a run that did not succeed: %+v", out)
				}
				if out.Action != "tick skipped" || out.Decision.Function != "" {
					t.Fatalf("action=%q decision=%+v; want a skipped tick with no decision", out.Action, out.Decision)
				}
				if strings.TrimSpace(out.RunFailure) == "" {
					t.Fatal("a skipped tick must say why")
				}
				if !out.NextWake.Equal(t0.Add(30 * time.Minute)) {
					t.Fatalf("next wake = %s; a skipped tick reschedules at the default wake, not the failed run's request", out.NextWake)
				}
				if _, err := os.Stat(TicksPath(ws)); !os.IsNotExist(err) {
					t.Fatalf("a skipped tick must not write an idle-honesty record: %v", err)
				}
			})
		}
	}
}

func TestTickSaysWhenARunBrokeItsWriteScope(t *testing.T) {
	ws := t.TempDir()
	out, err := Tick(context.Background(), ws, TickConfig{DefaultWakeMinutes: 30}, TickDeps{
		Now: at(t0),
		Run: func(context.Context) (*ledger.Record, error) {
			return &ledger.Record{ID: "run_hb", Skill: "heartbeat", Status: ledger.StatusCompleted, SkillSuccess: ledger.Bool(false), ScopeOK: ledger.Bool(false)}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.RunFailure, "write scope") {
		t.Fatalf("run failure = %q; want it to name the write scope", out.RunFailure)
	}
}
