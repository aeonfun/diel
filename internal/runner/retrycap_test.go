package runner

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/providerpause"
)

// stormOMP fails its first attempt with res/err and answers after that. It
// records each attempt's request.
type stormOMP struct {
	res  omp.Result
	err  error
	reqs []omp.Request
}

func (s *stormOMP) Fake() {}

func (s *stormOMP) Run(_ context.Context, req omp.Request) (omp.Result, error) {
	s.reqs = append(s.reqs, req)
	if len(s.reqs) == 1 {
		return s.res, s.err
	}
	return omp.Result{Text: "HEARTBEAT_OK"}, nil
}

func runStorm(t *testing.T, cfg *config.File, o *stormOMP) *ledger.Record {
	t.Helper()
	rec, _ := Run(context.Background(), cfg, Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: o, Git: noopGit{}, Notify: skipNotify{},
		Now:          func() time.Time { return pauseNow },
		PickSelector: func(provider, tier string) string { return provider + "/model" },
	})
	return rec
}

// A 429 storm on the first provider no longer eats the whole budget: with a
// fallback left the attempt carries a retry cap well under its time, ends as
// rate_limited when omp hits it, and the cascade runs the skill on the next
// provider with the time that is left.
func TestRetryCapLeavesTheCascadeItsTurn(t *testing.T) {
	t.Parallel()
	cfg := pauseCfg(t, "openai-codex", "openai-codex", "openrouter")
	o := &stormOMP{err: errors.New("retry cancelled by aeon after 9 retries over 3m20s, to leave the rest of the run's time for the cascade (while retrying: 429 Too Many Requests)")}
	rec := runStorm(t, cfg, o)
	if len(o.reqs) != 2 {
		t.Fatalf("attempts = %d, want the cascade to run a second (error %q)", len(o.reqs), rec.Error)
	}
	first := o.reqs[0]
	if first.RetryCap <= 0 || (first.MaxTime > 0 && first.RetryCap >= first.MaxTime) {
		t.Fatalf("first attempt retry cap = %s (max time %s), want a cap under the budget", first.RetryCap, first.MaxTime)
	}
	if o.reqs[1].RetryCap != 0 {
		t.Fatalf("the last provider got a retry cap %s with nowhere left to cascade", o.reqs[1].RetryCap)
	}
	if rec.Provider != "openrouter" || rec.FallbackReason != omp.ClassRateLimited || rec.Error != "" {
		t.Fatalf("provider=%s reason=%s error=%q", rec.Provider, rec.FallbackReason, rec.Error)
	}
}

// One retried 429 the deadline cut short at the very end of a slow run is
// labeled rate_limited but does not pause the provider (round 1 kept it a
// timeout for that reason); a sustained saga still does.
func TestRetryBlipDoesNotPauseTheProvider(t *testing.T) {
	t.Parallel()
	for _, blip := range []bool{true, false} {
		cfg := pauseCfg(t, "openai-codex", "openai-codex")
		o := &stormOMP{res: omp.Result{RetryBlip: blip}, err: errors.New("Deadline exceeded (while retrying: 429 Too Many Requests)")}
		runStorm(t, cfg, o)
		_, paused := providerpause.Check(cfg.WorkspaceDir, "openai-codex", pauseNow.Add(time.Second))
		if paused == blip {
			t.Fatalf("blip=%v: paused=%v", blip, paused)
		}
	}
}
