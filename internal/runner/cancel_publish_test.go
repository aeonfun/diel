package runner

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// countNotify delivers every message and counts the sends.
type countNotify struct{ sends int }

func (n *countNotify) Send(ctx context.Context, m channels.Message) channels.Result {
	n.sends++
	return channels.Result{Status: ledger.NotifyDelivered, Rendered: channels.Delivery{Telegram: m.Body}}
}

// commitPushGit records the paths of every commit and counts the pushes.
type commitPushGit struct {
	commits [][]string
	pushes  int
}

func (g *commitPushGit) Commit(_ string, paths []string, _ string) (bool, error) {
	g.commits = append(g.commits, paths)
	return true, nil
}
func (g *commitPushGit) Push(string) error { g.pushes++; return nil }

// cancelOMP finishes the skill run, writing its output, and cancels the run's
// context either from inside omp (the job was cancelled mid-run) or, through
// the test clock, after runOnce has taken omp's result (cancelled just after
// the model's last turn, the I18 window where the success card used to go out).
type cancelOMP struct {
	cancel   context.CancelFunc
	inside   bool
	finished bool
}

func (o *cancelOMP) Fake() {}

func (o *cancelOMP) Run(ctx context.Context, req omp.Request) (omp.Result, error) {
	if req.NoTools && req.PromptFile == "" {
		return omp.Result{Text: `{"score":5}`}, nil
	}
	out := filepath.Join(req.Workspace, "output", "heartbeat", "status.txt")
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return omp.Result{}, err
	}
	if err := os.WriteFile(out, []byte("HEARTBEAT_OK\n"), 0o644); err != nil {
		return omp.Result{}, err
	}
	if o.inside {
		o.cancel()
	}
	o.finished = true
	return omp.Result{Text: sentResult, Usage: omp.Usage{InputTokens: 1, OutputTokens: 1}}, nil
}

func runCancelled(t *testing.T, inside bool) (*ledger.Record, *countNotify, *commitPushGit, string) {
	t.Helper()
	t.Setenv("GITHUB_ACTIONS", "true")
	root := t.TempDir()
	writeInstance(t, root)
	cfg := notifyCfg(t, root)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o := &cancelOMP{cancel: cancel, inside: inside}
	n := &countNotify{}
	g := &commitPushGit{}
	now := time.Date(2026, 10, 9, 20, 1, 0, 0, time.UTC)
	rec, _ := Run(ctx, cfg, Options{Skill: "heartbeat"}, Deps{
		OMP: o, Git: g, Notify: n,
		Now: func() time.Time {
			// The first clock read runOnce itself makes after omp returned is
			// past its interrupted-run check; the attempt loop's own read is not.
			if pc, _, _, ok := runtime.Caller(1); ok && o.finished && strings.HasSuffix(runtime.FuncForPC(pc).Name(), ".runOnce") {
				cancel()
			}
			return now
		},
	})
	if rec == nil {
		t.Fatal("no record")
	}
	return rec, n, g, root
}

func committedRun(g *commitPushGit, id string) bool {
	for _, paths := range g.commits {
		for _, p := range paths {
			if strings.Contains(filepath.ToSlash(p), "memory/events/"+id) {
				return true
			}
		}
	}
	return false
}

// A run whose job is cancelled right after the model finished must not send
// its success card before its state is saved: the card stays in the outbox for
// the next tick, the run is committed locally for the bundle step, and nothing
// is pushed in the kill window.
func TestCancelAfterModelFinishQueuesCardAndCommitsLocally(t *testing.T) {
	rec, n, g, root := runCancelled(t, false)
	if strings.Contains(rec.Error, "interrupted") {
		t.Fatalf("cancel landed before omp returned; the test no longer covers the post-run window: %q", rec.Error)
	}
	if n.sends != 0 {
		t.Fatalf("a stopped run sent %d notification(s) before its state was saved", n.sends)
	}
	if rec.Notify != ledger.NotifyPending {
		t.Fatalf("notify = %q, want pending (left in the outbox)", rec.Notify)
	}
	items, err := channels.ListOutbox(root)
	if err != nil || len(items) != 1 || items[0].RunID != rec.ID {
		t.Fatalf("outbox = %+v (err %v), want this run's card queued", items, err)
	}
	if !committedRun(g, rec.ID) {
		t.Fatalf("no local commit of the run's record: %v", g.commits)
	}
	if g.pushes != 0 || rec.Publish != ledger.PublishPending {
		t.Fatalf("pushes = %d, publish = %q; want no push and pending", g.pushes, rec.Publish)
	}
	if rec.ScoreStatus != ledger.ScoreSkipped {
		t.Fatalf("score = %q, want skipped on a stopped run", rec.ScoreStatus)
	}
}

// A run cancelled while omp is still working is recorded as interrupted with
// what it wrote, committed locally and never pushed or announced.
func TestCancelMidRunCommitsPartialLocally(t *testing.T) {
	rec, n, g, root := runCancelled(t, true)
	if !strings.Contains(rec.Error, "interrupted") {
		t.Fatalf("error = %q, want the run recorded as interrupted", rec.Error)
	}
	if n.sends != 0 {
		t.Fatalf("an interrupted run sent %d notification(s)", n.sends)
	}
	if !committedRun(g, rec.ID) {
		t.Fatalf("no local commit of the interrupted run: %v", g.commits)
	}
	if !ledger.IsPolicySkip(rec.Error) {
		t.Fatalf("an interrupted run is a skill failure: %q", rec.Error)
	}
	if g.pushes != 0 || rec.Publish != ledger.PublishPending {
		t.Fatalf("pushes = %d, publish = %q; want no push and pending", g.pushes, rec.Publish)
	}
	cron, err := ledger.New(root).LoadCron()
	if e := cron["heartbeat"]; err != nil || e.TotalRuns != 1 || e.TotalFailures != 0 || e.ConsecutiveFails != 0 {
		t.Fatalf("interrupted run moved the circuit: %+v (err %v)", e, err)
	}
}

// writeThenCancel writes a file during the skill run, then cancels the run's
// context as a restart or a cancelled job would.
type writeThenCancel struct {
	path   string
	cancel context.CancelFunc
}

func (w *writeThenCancel) Fake() {}

func (w *writeThenCancel) Run(ctx context.Context, req omp.Request) (omp.Result, error) {
	_ = os.WriteFile(w.path, []byte("tampered\n"), 0o644)
	w.cancel()
	return omp.Result{}, ctx.Err()
}

// A run that wrote out of scope and was then interrupted is still a skill
// failure: the interrupt must not hide the violation from the breaker.
func TestInterruptDoesNotMaskAScopeViolation(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg := notifyCfg(t, root)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o := &writeThenCancel{path: filepath.Join(cfg.WorkspaceDir, "aeon.toml"), cancel: cancel}
	rec, _ := Run(ctx, cfg, Options{Skill: "heartbeat", TriggerKind: "schedule", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: o, Git: &commitPushGit{}, Notify: &countNotify{},
		Now: func() time.Time { return time.Date(2026, 10, 9, 20, 1, 0, 0, time.UTC) },
	})
	if rec == nil {
		t.Fatal("no record")
	}
	if rec.ScopeOK == nil || *rec.ScopeOK {
		t.Fatalf("expected a scope violation, got %+v", rec.ScopeViolations)
	}
	if !strings.Contains(rec.Error, "interrupted") || ledger.IsPolicySkip(rec.Error) {
		t.Fatalf("error = %q, want an interrupted run that stays a failure", rec.Error)
	}
	cron, _ := ledger.New(root).LoadCron()
	if f := cron["heartbeat"].ConsecutiveFails; f != 1 {
		t.Fatalf("consecutive fails = %d, want 1", f)
	}
}

// The same run with no cancel is unchanged: delivered, committed and pushed.
func TestUncancelledRunStillNotifiesAndPushes(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	root := t.TempDir()
	writeInstance(t, root)
	cfg := notifyCfg(t, root)
	n := &countNotify{}
	g := &commitPushGit{}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoScore: true}, Deps{
		OMP: &fakeOMP{text: sentResult}, Git: g, Notify: n,
		Now: func() time.Time { return time.Date(2026, 10, 9, 20, 1, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if n.sends != 1 || rec.Notify != ledger.NotifyDelivered {
		t.Fatalf("sends = %d, notify = %q; want one delivered card", n.sends, rec.Notify)
	}
	if g.pushes == 0 || rec.Publish != ledger.PublishPublished {
		t.Fatalf("pushes = %d, publish = %q; want published", g.pushes, rec.Publish)
	}
}
