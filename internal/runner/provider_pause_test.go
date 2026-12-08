package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/providerpause"
)

var pauseNow = time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

func pauseCfg(t *testing.T, provider string, order ...string) *config.File {
	t.Helper()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.OMP.Provider = provider
	cfg.Cascade.Order = order
	cfg.Cascade.On = []string{"unavailable", "rate_limited", "quota_exceeded", "timeout"}
	return cfg
}

func runHeartbeat(t *testing.T, cfg *config.File, o *seqOMP, at time.Time, scheduled bool) *ledger.Record {
	t.Helper()
	rec, _ := Run(context.Background(), cfg, Options{Skill: "heartbeat", Scheduled: scheduled, NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: o, Git: noopGit{}, Notify: skipNotify{},
		Now:          func() time.Time { return at },
		PickSelector: func(provider, tier string) string { return provider + "/model" },
	})
	return rec
}

// A rate limit with nowhere to cascade pauses the provider, and the failed run
// is not a skill failure: three of them must not trip the circuit breaker.
func TestRateLimitPausesTheProviderAndIsNotASkillFailure(t *testing.T) {
	t.Parallel()
	cfg := pauseCfg(t, "openai-codex", "openai-codex")
	limited := func() *seqOMP {
		return &seqOMP{errs: []error{fmt.Errorf("429 rate limit. try again in 20 minutes")}}
	}
	rec := runHeartbeat(t, cfg, limited(), pauseNow, false)
	if !strings.HasPrefix(rec.Error, "provider limited: ") {
		t.Fatalf("error = %q", rec.Error)
	}
	e, ok := providerpause.Check(cfg.WorkspaceDir, "openai-codex", pauseNow.Add(19*time.Minute))
	if !ok || e.Reason != "rate_limited" || !e.Until.Equal(pauseNow.Add(20*time.Minute)) {
		t.Fatalf("pause = %+v ok=%v", e, ok)
	}
	for i := 1; i < 3; i++ {
		runHeartbeat(t, cfg, limited(), pauseNow.Add(time.Duration(i)*30*time.Minute), false)
	}
	cron, _ := ledger.New(cfg.WorkspaceDir).LoadCron()
	if f := cron["heartbeat"].ConsecutiveFails; f != 0 {
		t.Fatalf("provider rate limits counted as %d consecutive skill failures", f)
	}
}

// While a provider is paused and the cascade has nowhere else to go, an
// unattended run is skipped without a request, and starts again when the pause
// ends.
func TestPausedProviderSkipsUntilThePauseEnds(t *testing.T) {
	t.Parallel()
	cfg := pauseCfg(t, "openai-codex", "openai-codex")
	if err := providerpause.Set(cfg.WorkspaceDir, "openai-codex", "rate_limited", pauseNow.Add(30*time.Minute), pauseNow); err != nil {
		t.Fatal(err)
	}
	o := &seqOMP{text: "HEARTBEAT_OK"}
	rec := runHeartbeat(t, cfg, o, pauseNow.Add(5*time.Minute), true)
	if o.calls != 0 || !strings.HasPrefix(rec.Error, "provider paused: openai-codex is rate_limited until") {
		t.Fatalf("calls=%d error=%q", o.calls, rec.Error)
	}
	cron, _ := ledger.New(cfg.WorkspaceDir).LoadCron()
	if cron["heartbeat"].ConsecutiveFails != 0 || cron["heartbeat"].TotalFailures != 0 {
		t.Fatalf("a paused provider counted as a skill failure: %+v", cron["heartbeat"])
	}
	o2 := &seqOMP{text: "HEARTBEAT_OK"}
	rec = runHeartbeat(t, cfg, o2, pauseNow.Add(31*time.Minute), true)
	if o2.calls != 1 || strings.HasPrefix(rec.Error, "provider paused") {
		t.Fatalf("the run did not resume after the pause: calls=%d error=%q", o2.calls, rec.Error)
	}
}

// With a fallback provider available, a paused primary is not even tried: the
// run starts on the fallback.
func TestPausedProviderMovesTheRunToTheFallback(t *testing.T) {
	t.Parallel()
	cfg := pauseCfg(t, "openai-codex", "openai-codex", "openrouter")
	if err := providerpause.Set(cfg.WorkspaceDir, "openai-codex", "rate_limited", pauseNow.Add(time.Hour), pauseNow); err != nil {
		t.Fatal(err)
	}
	o := &seqOMP{text: "HEARTBEAT_OK"}
	rec := runHeartbeat(t, cfg, o, pauseNow.Add(time.Minute), true)
	if o.calls != 1 || rec.Provider != "openrouter" || rec.FallbackReason != "rate_limited" || rec.Attempts != 1 {
		t.Fatalf("calls=%d provider=%s reason=%s attempts=%d error=%q", o.calls, rec.Provider, rec.FallbackReason, rec.Attempts, rec.Error)
	}
}

// If the fallback is paused too there is nowhere to go, so the run is skipped.
func TestEveryProviderPausedSkipsTheRun(t *testing.T) {
	t.Parallel()
	cfg := pauseCfg(t, "openai-codex", "openai-codex", "openrouter")
	for _, p := range []string{"openai-codex", "openrouter"} {
		providerpause.Set(cfg.WorkspaceDir, p, "quota_exceeded", pauseNow.Add(time.Hour), pauseNow)
	}
	o := &seqOMP{text: "HEARTBEAT_OK"}
	rec := runHeartbeat(t, cfg, o, pauseNow.Add(time.Minute), true)
	if o.calls != 0 || !strings.HasPrefix(rec.Error, "provider paused:") {
		t.Fatalf("calls=%d error=%q", o.calls, rec.Error)
	}
}

// A cascade that hits a rate limit on the primary and succeeds on the fallback
// still records the pause, so the next tick starts on the fallback.
func TestCascadedRateLimitPausesThePrimaryForNextTime(t *testing.T) {
	t.Parallel()
	cfg := pauseCfg(t, "openai-codex", "openai-codex", "openrouter")
	o := &seqOMP{errs: []error{fmt.Errorf("429 rate limit")}, text: "HEARTBEAT_OK"}
	rec := runHeartbeat(t, cfg, o, pauseNow, true)
	if rec.Provider != "openrouter" || o.calls != 2 {
		t.Fatalf("provider=%s calls=%d", rec.Provider, o.calls)
	}
	o2 := &seqOMP{text: "HEARTBEAT_OK"}
	rec = runHeartbeat(t, cfg, o2, pauseNow.Add(time.Minute), true)
	if o2.calls != 1 || rec.Attempts != 1 || rec.Provider != "openrouter" {
		t.Fatalf("next tick: calls=%d attempts=%d provider=%s", o2.calls, rec.Attempts, rec.Provider)
	}
}

// A person running a skill by hand is not held back by a pause, and is not
// moved to a provider they did not ask for even when the cascade has one.
func TestManualRunIgnoresThePause(t *testing.T) {
	t.Parallel()
	for _, order := range [][]string{{"openai-codex"}, {"openai-codex", "openrouter"}} {
		cfg := pauseCfg(t, "openai-codex", order...)
		providerpause.Set(cfg.WorkspaceDir, "openai-codex", "rate_limited", pauseNow.Add(time.Hour), pauseNow)
		o := &seqOMP{text: "HEARTBEAT_OK"}
		rec := runHeartbeat(t, cfg, o, pauseNow.Add(time.Minute), false)
		if o.calls != 1 || rec.Provider != "openai-codex" || rec.FallbackReason != "" {
			t.Fatalf("order %v: calls=%d provider=%s fallback=%q", order, o.calls, rec.Provider, rec.FallbackReason)
		}
	}
}

// "auto" names no provider, so a limit hit under it records no pause (a pause
// under the key "auto" would reroute every later run for a day).
func TestAutoProviderRecordsNoPause(t *testing.T) {
	t.Parallel()
	cfg := pauseCfg(t, "auto", "auto")
	runHeartbeat(t, cfg, &seqOMP{errs: []error{fmt.Errorf("429 rate limit")}}, pauseNow, true)
	if got := providerpause.Active(cfg.WorkspaceDir, pauseNow); len(got) != 0 {
		t.Fatalf("a pause was recorded for an unresolved provider: %v", got)
	}
}

// Only an error omp itself returned is a provider limit: an interrupted run
// whose text happens to mention one is an ordinary failure.
func TestInterruptedRunIsNotAProviderLimit(t *testing.T) {
	t.Parallel()
	cfg := pauseCfg(t, "openai-codex", "openai-codex")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec, _ := Run(ctx, cfg, Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: &seqOMP{errs: []error{fmt.Errorf("429 rate limit")}}, Git: noopGit{}, Notify: skipNotify{},
		Now:          func() time.Time { return pauseNow },
		PickSelector: func(provider, tier string) string { return provider + "/model" },
	})
	if rec != nil && strings.HasPrefix(rec.Error, "provider limited:") {
		t.Fatalf("an interrupted run was recorded as a provider limit: %q", rec.Error)
	}
}

// writeThenFail writes a file during the skill run, then fails with err.
type writeThenFail struct {
	path string
	err  error
}

func (w *writeThenFail) Fake() {}

func (w *writeThenFail) Run(ctx context.Context, req omp.Request) (omp.Result, error) {
	_ = os.WriteFile(w.path, []byte("tampered\n"), 0o644)
	return omp.Result{}, w.err
}

// A run that wrote out of scope and then hit a rate limit is still a skill
// failure: the provider limit must not hide the violation from the breaker.
func TestRateLimitDoesNotMaskAScopeViolation(t *testing.T) {
	t.Parallel()
	cfg := pauseCfg(t, "openai-codex", "openai-codex")
	o := &writeThenFail{path: filepath.Join(cfg.WorkspaceDir, "aeon.toml"), err: fmt.Errorf("429 rate limit")}
	rec, _ := Run(context.Background(), cfg, Options{Skill: "heartbeat", TriggerKind: "schedule", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: o, Git: noopGit{}, Notify: skipNotify{},
		Now:          func() time.Time { return pauseNow },
		PickSelector: func(provider, tier string) string { return provider + "/model" },
	})
	if rec.ScopeOK == nil || *rec.ScopeOK {
		t.Fatalf("expected a scope violation, got %+v", rec.ScopeViolations)
	}
	if strings.HasPrefix(rec.Error, "provider limited: ") {
		t.Fatalf("a scope-violating run was filed as a provider limit: %q", rec.Error)
	}
	cron, _ := ledger.New(cfg.WorkspaceDir).LoadCron()
	if f := cron["heartbeat"].ConsecutiveFails; f != 1 {
		t.Fatalf("consecutive fails = %d, want 1", f)
	}
}

// A cascade onto openai-codex runs a skill's model_hints entry for codex in
// place of the model its tier resolves to there: the default codex models lack
// the cyber access program, so a security skill falling back onto them is
// refused. init pins those defaults into [models], so the hint beats that pin.
func TestCascadeRunsTheSkillModelHint(t *testing.T) {
	t.Parallel()
	codexDefault := config.DefaultModel("openai-codex", "small") // heartbeat is a small-tier skill
	for _, tc := range []struct {
		name, pin, want string
	}{
		{"default replaced", "", "openai-codex/gpt-6-sol"},
		{"[models] pin replaced", codexDefault, "openai-codex/gpt-6-sol"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := pauseCfg(t, "anthropic", "anthropic", "openai-codex")
			cfg.Models.Small = tc.pin
			man := filepath.Join(cfg.WorkspaceDir, "skills", "heartbeat", "skill.toml")
			raw, err := os.ReadFile(man)
			if err != nil {
				t.Fatal(err)
			}
			raw = append(raw, "\n[model_hints]\nopenai-codex = \"openai-codex/gpt-6-sol\"\n"...)
			if err := os.WriteFile(man, raw, 0o644); err != nil {
				t.Fatal(err)
			}
			o := &seqOMP{errs: []error{fmt.Errorf("429 rate limit. try again in 20 minutes")}, text: "HEARTBEAT_OK"}
			rec, _ := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
				OMP: o, Git: noopGit{}, Notify: skipNotify{},
				Now: func() time.Time { return pauseNow },
				PickSelector: func(provider, tier string) string {
					if sel := config.DefaultModel(provider, tier); sel != "" {
						return sel
					}
					return provider + "/model"
				},
			})
			if rec.Provider != "openai-codex" || len(rec.AttemptLog) != 2 {
				t.Fatalf("provider=%s attempts=%+v error=%q", rec.Provider, rec.AttemptLog, rec.Error)
			}
			if got := rec.AttemptLog[1].Model; got != tc.want {
				t.Fatalf("codex attempt ran %q, want %q", got, tc.want)
			}
		})
	}
}

// A rejected key is labelled a credential failure, not a limit: no wait fixes
// it. It is still the provider's state, not the skill's.
func TestInvalidKeyIsLabelledAuthNotLimited(t *testing.T) {
	t.Parallel()
	cfg := pauseCfg(t, "openai-codex", "openai-codex")
	rec := runHeartbeat(t, cfg, &seqOMP{errs: []error{fmt.Errorf("401 authentication_error: invalid x-api-key")}}, pauseNow, false)
	if !strings.HasPrefix(rec.Error, "provider auth: ") || !ledger.IsPolicySkip(rec.Error) {
		t.Fatalf("error = %q", rec.Error)
	}
}
