package runner

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// TestSpendCapSkipsScheduledRun: once today's recorded spend reaches the hard
// daily cap, a scheduled run is skipped as a policy skip (not a circuit
// failure) and the engine is never invoked. An event-triggered run is just as
// unattended, so it is capped the same way (issue #540).
func TestSpendCapSkipsScheduledRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		opts Options
	}{
		{"scheduled", Options{Scheduled: true}},
		{"event", Options{TriggerKind: "event", TriggerRef: "issues.opened"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeInstance(t, root)
			cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
			if err != nil {
				t.Fatal(err)
			}
			cfg.Scheduler.DailyCostCapUSD = 1.0
			now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)

			store := ledger.New(root)
			done := now.Add(-1 * time.Hour)
			prior := &ledger.Record{ID: "run_prior", Skill: "digest", Status: ledger.StatusCompleted, CompletedAt: &done, Usage: ledger.Usage{CostUSD: 1.5}}
			if err := store.Save(prior); err != nil {
				t.Fatal(err)
			}

			fake := &fakeOMP{text: "should not run"}
			opts := tc.opts
			opts.Skill, opts.NoGit, opts.NoScore, opts.NoNotify = "heartbeat", true, true, true
			rec, err := Run(context.Background(), cfg, opts, Deps{
				OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return now },
			})
			if err != nil {
				t.Fatal(err)
			}
			if rec.SkillSuccess == nil || *rec.SkillSuccess {
				t.Fatal("a capped run must not succeed")
			}
			if !strings.HasPrefix(rec.Error, "spend cap:") {
				t.Fatalf("want a spend-cap skip, got error %q", rec.Error)
			}
			if fake.calls != 0 {
				t.Fatalf("a capped run must not invoke the engine, calls=%d", fake.calls)
			}
		})
	}
}

// TestSpendCapAllowsUnderBudget: yesterday's spend does not count toward today,
// so with today under the cap the run proceeds and invokes the engine.
func TestSpendCapAllowsUnderBudget(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Scheduler.DailyCostCapUSD = 1.0
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)

	store := ledger.New(root)
	// Spend that would blow the cap, but it landed yesterday, so it is excluded.
	y := now.Add(-20 * time.Hour)
	if err := store.Save(&ledger.Record{ID: "run_yest", Skill: "digest", Status: ledger.StatusCompleted, CompletedAt: &y, Usage: ledger.Usage{CostUSD: 9.0}}); err != nil {
		t.Fatal(err)
	}

	fake := &fakeOMP{text: "runs fine"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(rec.Error, "spend cap:") {
		t.Fatalf("yesterday's spend must not gate today, got %q", rec.Error)
	}
	if fake.calls != 1 {
		t.Fatalf("an under-budget run must invoke the engine once, calls=%d", fake.calls)
	}
}

// TestSpendSinceSumsFromCutoff pins the accounting: only runs completed at or
// after the cutoff contribute, and a missing cost contributes zero.
func TestSpendSinceSumsFromCutoff(t *testing.T) {
	t.Parallel()
	cut := time.Date(2026, 8, 31, 0, 0, 0, 0, time.UTC)
	before := cut.Add(-time.Hour)
	after1 := cut.Add(time.Hour)
	after2 := cut.Add(2 * time.Hour)
	recs := []*ledger.Record{
		{CompletedAt: &before, Usage: ledger.Usage{CostUSD: 5.0}},  // excluded (before cutoff)
		{CompletedAt: &after1, Usage: ledger.Usage{CostUSD: 0.25}}, // included
		{CompletedAt: &after2, Usage: ledger.Usage{CostUSD: 0.75}}, // included
		{CompletedAt: nil, Usage: ledger.Usage{CostUSD: 100}},      // excluded (not completed)
		{CompletedAt: &after2, Usage: ledger.Usage{Unknown: true}}, // included, zero cost
	}
	if got := ledger.SpendSince(recs, cut, ledger.CostBilled); got != 1.0 {
		t.Fatalf("SpendSince = %v, want 1.0", got)
	}
}
