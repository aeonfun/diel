package runner

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/providerpause"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// Issues found running a real instance: the per-skill cap, the run budget in
// the env, refusals, alerts for runs dispatched on Actions, the circuit, the
// spend cap basis and a dispatch queued behind a tick.

const realRefusal = "Refusal (cyber): This request triggered restrictions on violative cyber content and was blocked under Anthropic's Usage Policy. To learn more, see https://platform.claude.com/docs/en/build-with-claude/refusals-and-fallback."

// A skill may ask for up to 120 minutes; only --timeout goes past it.
func TestSkillTimeoutCapsAt120Minutes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		override int
		manifest int
		model    string
		flag     time.Duration
		want     time.Duration
	}{
		{"default", 0, 0, "standard", 0, 10 * time.Minute},
		{"default small", 0, 0, "small", 0, 5 * time.Minute},
		{"manifest", 0, 60, "standard", 0, 60 * time.Minute},
		{"manifest over the cap", 0, 200, "standard", 0, 120 * time.Minute},
		{"override over the cap", 150, 60, "standard", 0, 120 * time.Minute},
		{"override", 90, 60, "standard", 0, 90 * time.Minute},
		{"flag", 90, 60, "standard", 10 * time.Hour, 10 * time.Hour},
	} {
		cfg := &config.File{Skills: map[string]config.SkillConfig{"x": {TimeoutMinutes: c.override}}}
		sk := &skill.Skill{Name: "x", TimeoutMinutes: c.manifest, Model: c.model}
		if got := SkillTimeout(cfg, sk, c.flag); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// omp gets the run's own deadline and budget in its env, so a long skill
// paces itself to the real limit instead of a number in its SKILL.md.
func TestRunExportsItsBudgetToOMP(t *testing.T) {
	cfg := failCfg(t, "anthropic", "anthropic")
	o := &fakeOMP{text: "HEARTBEAT_OK"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: o, Git: noopGit{}, Notify: skipNotify{},
		Now:          func() time.Time { return pauseNow },
		PickSelector: func(provider, tier string) string { return provider + "/model" },
	})
	if err != nil || rec.Deadline == nil {
		t.Fatalf("run: %v", err)
	}
	env := map[string]string{}
	for _, kv := range o.last.ExtraEnv {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	if dl, err := time.Parse(time.RFC3339, env[RunDeadlineEnv]); err != nil || !dl.Equal(rec.Deadline.Truncate(time.Second)) {
		t.Fatalf("%s = %q, want %s", RunDeadlineEnv, env[RunDeadlineEnv], rec.Deadline)
	}
	want := strconv.Itoa(int(rec.Deadline.Sub(rec.CreatedAt).Minutes()))
	if env[RunTimeoutMinutesEnv] != want {
		t.Fatalf("%s = %q, want %s", RunTimeoutMinutesEnv, env[RunTimeoutMinutesEnv], want)
	}
}

// A policy refusal fails the run without pausing the provider, says what to
// do, and moves to the next provider only when [cascade] on lists refusal.
func TestRefusalCascadesOnlyWhenOptedIn(t *testing.T) {
	refused := func() *seqOMP {
		return &seqOMP{errs: []error{&omp.RunError{ExitCode: 1, Partial: true, Cause: realRefusal}}, text: "HEARTBEAT_OK"}
	}
	cfg := failCfg(t, "anthropic", "anthropic", "openrouter")
	o := refused()
	rec := runFail(t, cfg, o, &recordNotify{}, pauseNow, true)
	if o.calls != 1 || rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatalf("calls=%d success=%v, want one failed attempt", o.calls, rec.SkillSuccess)
	}
	if len(rec.AttemptLog) != 1 || rec.AttemptLog[0].Reason != omp.ClassRefusal {
		t.Fatalf("attempts = %+v, want one refusal", rec.AttemptLog)
	}
	wantContains(t, "remedy", rec.Remedy, "usage policy", `"refusal" to [cascade] on`)
	if _, paused := providerpause.Check(cfg.WorkspaceDir, "anthropic", pauseNow); paused {
		t.Fatal("a refusal paused the provider")
	}
	if consecutiveFails(t, cfg) != 1 {
		t.Fatalf("a scheduled refusal is a skill failure: fails=%d", consecutiveFails(t, cfg))
	}

	cfg = failCfg(t, "anthropic", "anthropic", "openrouter")
	cfg.Cascade.On = append(cfg.Cascade.On, "refusal")
	o = refused()
	rec = runFail(t, cfg, o, &recordNotify{}, pauseNow, true)
	if o.calls != 2 || rec.Provider != "openrouter" || rec.FallbackReason != omp.ClassRefusal || rec.SkillSuccess == nil || !*rec.SkillSuccess {
		t.Fatalf("calls=%d provider=%s fallback=%s success=%v, want the next provider to run it", o.calls, rec.Provider, rec.FallbackReason, rec.SkillSuccess)
	}
}

// A run started by hand on Actions (a workflow_dispatch with a skill) alerts
// on each failure, since no terminal watches it, but never moves the circuit.
// A local hand run reports in the terminal only.
func TestManualRunsAlertOnActionsAndLeaveTheCircuit(t *testing.T) {
	cfg := failCfg(t, "anthropic", "anthropic")
	n := &recordNotify{}
	for i := 0; i < 4; i++ {
		runFail(t, cfg, fails("omp exit 1: boom"), n, pauseNow.Add(time.Duration(i)*time.Hour), false)
	}
	if got := len(n.failureAlerts()); got != 0 {
		t.Fatalf("a local hand run alerted: %d", got)
	}
	cron, _ := ledger.New(cfg.WorkspaceDir).LoadCron()
	if e := cron["heartbeat"]; e.ConsecutiveFails != 0 || e.TotalFailures != 4 || e.TotalRuns != 4 {
		t.Fatalf("hand runs moved the circuit: %+v", e)
	}

	t.Setenv("GITHUB_ACTIONS", "true")
	for i := 0; i < 3; i++ {
		rec := runFail(t, cfg, fails("omp exit 1: boom"), n, pauseNow.Add(time.Duration(5+i)*time.Hour), false)
		if rec.Executor != "actions" || rec.TriggerKind != "manual" {
			t.Fatalf("executor=%s trigger=%s", rec.Executor, rec.TriggerKind)
		}
	}
	a := n.failureAlerts()
	if len(a) != 3 {
		t.Fatalf("dispatched failures alerted %d times, want each of 3", len(a))
	}
	wantContains(t, "title", a[0].Title, "heartbeat: failed (")
	if consecutiveFails(t, cfg) != 0 {
		t.Fatalf("dispatched runs moved the circuit: %d", consecutiveFails(t, cfg))
	}
}

// The circuit pause alert names the reset command.
func TestCircuitPauseAlertNamesTheReset(t *testing.T) {
	cfg := failCfg(t, "anthropic", "anthropic")
	n := &recordNotify{}
	for i := 0; i < 3; i++ {
		runFail(t, cfg, fails("omp exit 1: boom"), n, pauseNow.Add(time.Duration(i)*time.Hour), true)
	}
	a := n.failureAlerts()
	if len(a) != 2 {
		t.Fatalf("alerts = %d, want the first failure and the pause", len(a))
	}
	wantContains(t, "body", a[1].Body, "aeon circuit reset heartbeat")
}

// billingFor reads which credential a provider's attempt pays with.
func TestBillingFor(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, provider string
		env            map[string]string
		want           string
	}{
		{"durable token", "anthropic", map[string]string{"ANTHROPIC_OAUTH_TOKEN": "sk-ant-oat-x"}, ledger.BillingSubscription},
		{"durable token wins over a key", "anthropic", map[string]string{"ANTHROPIC_OAUTH_TOKEN": "sk-ant-oat-x", "ANTHROPIC_API_KEY": "sk-ant-api-x"}, ledger.BillingSubscription},
		{"api key", "anthropic", map[string]string{"ANTHROPIC_API_KEY": "sk-ant-api-x"}, ledger.BillingAPIKey},
		{"vault login", "anthropic", nil, ledger.BillingSubscription},
		{"key provider", "openrouter", map[string]string{"OPENROUTER_API_KEY": "sk-or-x"}, ledger.BillingAPIKey},
		{"key provider without a key", "openrouter", nil, ledger.BillingAPIKey},
		{"codex login", "openai-codex", nil, ledger.BillingSubscription},
		{"auto", "auto", nil, ""},
		// A model pinned as openai/..., google/... or minimax/... runs on omp's
		// own API-key provider of that vendor, not its subscription login.
		{"openai key", "openai", map[string]string{"OPENAI_API_KEY": "sk-x"}, ledger.BillingAPIKey},
		{"openai key, upper case", "OpenAI", map[string]string{"OPENAI_API_KEY": "sk-x"}, ledger.BillingAPIKey},
		{"google key", "google", map[string]string{"GEMINI_API_KEY": "g-x"}, ledger.BillingAPIKey},
		{"minimax key", "minimax", map[string]string{"MINIMAX_API_KEY": "m-x"}, ledger.BillingAPIKey},
		{"codex login with an openai key set", "openai-codex", map[string]string{"OPENAI_API_KEY": "sk-x"}, ledger.BillingSubscription},
	} {
		getenv := func(k string) string { return c.env[k] }
		if got := billingFor(c.provider, getenv); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// A run and a scorer call on openai/ or google/ models paid with an API key
// count toward the daily cost cap and spend, not as free subscription runs.
func TestSelectorKeyRunCountsTowardCostCap(t *testing.T) {
	t.Parallel()
	env := map[string]string{"OPENAI_API_KEY": "sk-x", "GEMINI_API_KEY": "g-x"}
	getenv := func(k string) string { return env[k] }
	u := ledger.Usage{CostUSD: 2}
	su := ledger.Usage{CostUSD: 0.5}
	done := time.Now()
	rec := &ledger.Record{
		CompletedAt:  &done,
		Usage:        u,
		AttemptLog:   []ledger.Attempt{{Provider: "openai", Billing: billingFor("openai", getenv), Usage: &u}},
		ScoreUsage:   &su,
		ScoreBilling: billingFor(auth.SelectorProvider("google/gemini-3-flash"), getenv),
	}
	if got := ledger.SpendSince([]*ledger.Record{rec}, done.Add(-time.Hour), ""); got != 2.5 {
		t.Fatalf("spend = %v, want 2.5 (run + scorer on API keys)", got)
	}
}

// A subscription run's footer shows its cost as a list price, not a charge.
func TestUsageFooterLabelsSubscriptionCostAsListPrice(t *testing.T) {
	t.Parallel()
	u := ledger.Usage{InputTokens: 1000, OutputTokens: 2000, CostUSD: 18.54, Estimated: true}
	sub := &ledger.Record{Usage: u, AttemptLog: []ledger.Attempt{{Provider: "anthropic", Billing: ledger.BillingSubscription, Usage: &u}}}
	wantContains(t, "footer", usageFooter(sub), "💵 $18.54 list (sub)")
	key := &ledger.Record{Usage: u, AttemptLog: []ledger.Attempt{{Provider: "anthropic", Billing: ledger.BillingAPIKey, Usage: &u}}}
	if f := usageFooter(key); !strings.Contains(f, "💵 $18.54 est") || strings.Contains(f, "list") {
		t.Fatalf("api key footer = %q", f)
	}
}

// The daily cap counts only API-key usage by default: a subscription run's
// list-price estimate does not stop the next scheduled run. "list" counts it.
func TestSpendCapBasis(t *testing.T) {
	for _, c := range []struct {
		basis   string
		skipped bool
	}{{"", false}, {"billed", false}, {"list", true}} {
		cfg := failCfg(t, "anthropic", "anthropic")
		cfg.Scheduler.DailyCostCapUSD = 1
		cfg.Scheduler.CostCapBasis = c.basis
		if err := cfg.Validate(); err != nil {
			t.Fatal(err)
		}
		done := pauseNow.Add(-time.Hour)
		u := ledger.Usage{CostUSD: 18.54, Estimated: true}
		prior := &ledger.Record{ID: "run_prior", Skill: "digest", Status: ledger.StatusCompleted, CreatedAt: done, CompletedAt: &done, Usage: u,
			AttemptLog: []ledger.Attempt{{Provider: "anthropic", Billing: ledger.BillingSubscription, Usage: &u}}}
		if err := ledger.New(cfg.WorkspaceDir).Save(prior); err != nil {
			t.Fatal(err)
		}
		o := fails()
		rec := runFail(t, cfg, o, &recordNotify{}, pauseNow, true)
		if got := strings.HasPrefix(rec.Error, "spend cap:"); got != c.skipped {
			t.Errorf("basis %q: spend cap skip = %v (%q), want %v", c.basis, got, rec.Error, c.skipped)
		}
	}
	cfg := failCfg(t, "anthropic", "anthropic")
	cfg.Scheduler.CostCapBasis = "estimate"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "cost_cap_basis") {
		t.Fatalf("a bad basis must be refused: %v", err)
	}
}

// A dispatch queued behind a tick that already ran the skill is skipped as a
// policy skip; one with its own var, or with no such tick run, runs.
func TestDispatchQueuedBehindATickSkips(t *testing.T) {
	queued := pauseNow.Add(-20 * time.Minute)
	setup := func(t *testing.T, kind string, ok bool, at time.Time) *config.File {
		cfg := failCfg(t, "anthropic", "anthropic")
		done := at.Add(5 * time.Minute)
		prior := &ledger.Record{ID: "run_tick", Skill: "heartbeat", Status: ledger.StatusCompleted, TriggerKind: kind, SkillSuccess: ledger.Bool(ok), CreatedAt: at, CompletedAt: &done}
		if err := ledger.New(cfg.WorkspaceDir).Save(prior); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	run := func(t *testing.T, cfg *config.File, opts Options) (*ledger.Record, *seqOMP) {
		o := fails()
		opts.Skill, opts.NoGit, opts.NoScore, opts.NoNotify, opts.DispatchedAt = "heartbeat", true, true, true, queued
		rec, err := Run(context.Background(), cfg, opts, Deps{
			OMP: o, Git: noopGit{}, Notify: skipNotify{},
			Now:          func() time.Time { return pauseNow },
			PickSelector: func(provider, tier string) string { return provider + "/model" },
		})
		if err != nil {
			t.Fatal(err)
		}
		return rec, o
	}
	for _, c := range []struct {
		name    string
		kind    string
		ok      bool
		at      time.Time
		opts    Options
		skipped bool
	}{
		{"tick ran it since", "schedule", true, queued.Add(time.Minute), Options{}, true},
		{"tick ran it before the dispatch", "schedule", true, queued.Add(-time.Minute), Options{}, false},
		{"tick run failed", "schedule", false, queued.Add(time.Minute), Options{}, false},
		{"a hand run since", "manual", true, queued.Add(time.Minute), Options{}, false},
		{"dispatch with its own var", "schedule", true, queued.Add(time.Minute), Options{Var: "owner/repo", VarSet: true}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec, o := run(t, setup(t, c.kind, c.ok, c.at), c.opts)
			skipped := strings.Contains(rec.Error, "already ran since this dispatch was queued (run_tick)")
			if skipped != c.skipped || skipped && (o.calls != 0 || !ledger.IsPolicySkip(rec.Error)) {
				t.Fatalf("skipped=%v calls=%d error=%q, want skipped=%v", skipped, o.calls, rec.Error, c.skipped)
			}
		})
	}
}

// DispatchQueuedAt reads the run's created_at from the API, and gives up (the
// run goes ahead) off a first-attempt dispatch or when the API fails.
func TestDispatchQueuedAt(t *testing.T) {
	var path, auth string
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		if status != http.StatusOK {
			http.Error(w, `{"message":"Not Found"}`, status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id": 77, "event": "workflow_dispatch", "status": "in_progress", "created_at": "2026-10-09T15:00:05Z"}`)
	}))
	defer srv.Close()
	env := map[string]string{
		"GITHUB_ACTIONS": "true", "GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_RUN_ID": "77",
		"GITHUB_RUN_ATTEMPT": "1", "GITHUB_REPOSITORY": "o/r", "GITHUB_API_URL": srv.URL, "GH_TOKEN": "tok-dispatch",
	}
	set := func(over map[string]string) {
		for k, v := range env {
			if o, ok := over[k]; ok {
				v = o
			}
			t.Setenv(k, v)
		}
	}
	set(nil)
	at, ok := DispatchQueuedAt(context.Background())
	if !ok || !at.Equal(time.Date(2026, 10, 9, 15, 0, 5, 0, time.UTC)) || path != "/repos/o/r/actions/runs/77" || auth != "Bearer tok-dispatch" {
		t.Fatalf("at=%s ok=%v path=%s auth=%q", at, ok, path, auth)
	}
	for name, over := range map[string]map[string]string{
		"schedule":   {"GITHUB_EVENT_NAME": "schedule"},
		"re-run":     {"GITHUB_RUN_ATTEMPT": "2"},
		"local":      {"GITHUB_ACTIONS": ""},
		"no run id":  {"GITHUB_RUN_ID": ""},
		"no token":   {"GH_TOKEN": "", "GITHUB_TOKEN": "", "GH_GLOBAL": ""},
		"api broken": {},
	} {
		set(over)
		if name == "api broken" {
			status = http.StatusNotFound
		}
		if _, ok := DispatchQueuedAt(context.Background()); ok {
			t.Errorf("%s: want the run to go ahead", name)
		}
	}
}
