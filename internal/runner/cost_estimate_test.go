package runner

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/pricing"
)

// usageOMP is a fake engine that reports a fixed usage, standing in for a
// provider that returns no cost (or no usage at all).
type usageOMP struct {
	*fakeOMP
	usage omp.Usage
}

func (u usageOMP) Run(ctx context.Context, req omp.Request) (omp.Result, error) {
	res, err := u.fakeOMP.Run(ctx, req)
	res.Usage = u.usage
	return res, err
}

// TestUnreportedCostStillTripsDailyCap: a run on a provider that reported
// neither cost nor tokens is charged the conservative per-run estimate and
// marked estimated, so daily_cost_cap_usd fires on the next scheduled run
// instead of reading $0 forever.
func TestUnreportedCostStillTripsDailyCap(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Scheduler.DailyCostCapUSD = 0.5
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	eng := usageOMP{fakeOMP: &fakeOMP{text: "HEARTBEAT_OK"}, usage: omp.Usage{Unknown: true}}
	deps := Deps{OMP: eng, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return now }}
	opts := Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoScore: true, NoNotify: true}

	first, err := Run(context.Background(), cfg, opts, deps)
	if err != nil {
		t.Fatal(err)
	}
	if first.Usage.CostUSD != pricing.FallbackRunUSD || !first.Usage.Estimated {
		t.Fatalf("unknown usage must be charged the fallback and marked estimated, got %+v", first.Usage)
	}
	second, err := Run(context.Background(), cfg, opts, deps)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(second.Error, "spend cap:") {
		t.Fatalf("the estimated spend must trip the daily cap, got %q", second.Error)
	}
	if eng.calls != 1 {
		t.Fatalf("the capped run must not invoke the engine, calls=%d", eng.calls)
	}
}

// TestReportedCostIsAuthoritative: a cost omp reported is recorded as is and
// not marked estimated, whatever the model.
func TestReportedCostIsAuthoritative(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	eng := usageOMP{fakeOMP: &fakeOMP{text: "HEARTBEAT_OK"}, usage: omp.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000, CostUSD: 0.02}}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: eng, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Usage.CostUSD != 0.02 || rec.Usage.Estimated {
		t.Fatalf("a reported cost must be kept as is, got %+v", rec.Usage)
	}
}
