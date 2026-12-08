package runner

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
)

// TestRunEstimatesCostWhenEngineOmitsIt: the fake engine returns token counts
// but no dollar cost (as some providers do). With a known model resolved, the
// runner fills in an estimated cost so the spend cap and trace are not blind.
func TestRunEstimatesCostWhenEngineOmitsIt(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	// heartbeat runs at the small tier; give that tier a priced model.
	cfg.Models.Small = "claude-sonnet-5"

	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.ActualModel != "claude-sonnet-5" {
		t.Fatalf("precondition: actual model = %q, want claude-sonnet-5", rec.ActualModel)
	}
	if rec.Usage.CostUSD <= 0 {
		t.Fatalf("cost should be estimated from tokens, got %v", rec.Usage.CostUSD)
	}
}

// The ledger records the model omp says answered, and prices the run at it: a
// tier word or an omp-side fallback can serve a run on a model other than the
// one requested, and recording the request made the trace and the estimate
// name a model that never ran.
func TestRunRecordsTheModelThatAnswered(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Models.Small = "anthropic/claude-sonnet-5"

	fake := &fakeOMP{text: "HEARTBEAT_OK", actualModel: "anthropic/claude-haiku-5-5"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if fake.last.Model != "anthropic/claude-sonnet-5" {
		t.Fatalf("precondition: requested model = %q", fake.last.Model)
	}
	if rec.ActualModel != "anthropic/claude-haiku-5-5" {
		t.Fatalf("actual model = %q, want the model omp reported", rec.ActualModel)
	}
	if len(rec.AttemptLog) != 1 || rec.AttemptLog[0].Model != "anthropic/claude-sonnet-5" {
		t.Fatalf("attempt log must keep the requested model: %+v", rec.AttemptLog)
	}
}
