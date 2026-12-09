package runner

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/providerpause"
)

// recordNotify delivers every message and keeps it for the test to read.
type recordNotify struct{ msgs []channels.Message }

func (r *recordNotify) Send(_ context.Context, m channels.Message) channels.Result {
	r.msgs = append(r.msgs, m)
	return channels.Result{Status: "delivered", Receipts: map[string]string{"telegram": "ok"}}
}

// alerts are the provider failure alerts among the messages sent.
func (r *recordNotify) alerts() []channels.Message {
	var out []channels.Message
	for _, m := range r.msgs {
		if m.ThreadKey == "provider-health" {
			out = append(out, m)
		}
	}
	return out
}

// failCfg is an instance on provider with the scaffold's default cascade
// reasons and a Telegram channel the run may notify.
func failCfg(t *testing.T, provider string, order ...string) *config.File {
	t.Helper()
	// The remedy reads where it runs and which credential is set.
	for _, k := range []string{"GITHUB_ACTIONS", "ANTHROPIC_API_KEY", "ANTHROPIC_OAUTH_TOKEN"} {
		t.Setenv(k, "")
	}
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.OMP.Provider = provider
	cfg.Cascade.Order = order
	cfg.Cascade.On = []string{"unavailable", "rate_limited", "quota_exceeded", "timeout", "auth"}
	cfg.Channels.Telegram.Enabled = true
	cfg.Grants = map[string]config.Grant{"notify": {Capabilities: []string{"sends_notifications"}}}
	return cfg
}

func runFail(t *testing.T, cfg *config.File, o *seqOMP, n *recordNotify, at time.Time, scheduled bool) *ledger.Record {
	t.Helper()
	return runFailWith(t, cfg, o, n, at, scheduled, nil)
}

// runFailWith is runFail with the login check stood in (nil reads this
// machine's).
func runFailWith(t *testing.T, cfg *config.File, o *seqOMP, n *recordNotify, at time.Time, scheduled bool, hasLogin func(string) bool) *ledger.Record {
	t.Helper()
	rec, _ := Run(context.Background(), cfg, Options{Skill: "heartbeat", Scheduled: scheduled, NoGit: true, NoScore: true}, Deps{
		OMP: o, Git: noopGit{}, Notify: n,
		Now:          func() time.Time { return at },
		PickSelector: func(provider, tier string) string { return provider + "/model" },
		HasLogin:     hasLogin,
	})
	if rec == nil {
		t.Fatal("no record")
	}
	return rec
}

func fails(errs ...string) *seqOMP {
	o := &seqOMP{text: sentResult}
	for _, e := range errs {
		o.errs = append(o.errs, fmt.Errorf("%s", e))
	}
	return o
}

func wantContains(t *testing.T, what, got string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(got, s) {
			t.Errorf("%s = %q, want it to contain %q", what, got, s)
		}
	}
}

func consecutiveFails(t *testing.T, cfg *config.File) int {
	t.Helper()
	cron, _ := ledger.New(cfg.WorkspaceDir).LoadCron()
	return cron["heartbeat"].ConsecutiveFails
}

// (a) A used-up subscription with nowhere to cascade pauses the provider until
// the reset the error names, is a policy skip, says when runs resume, and
// alerts once; the next ticks skip without a request until the reset.
func TestSubscriptionExhaustedPausesUntilItsReset(t *testing.T) {
	cfg := failCfg(t, "anthropic", "anthropic")
	n := &recordNotify{}
	reset := pauseNow.Add(3 * time.Hour)
	rec := runFail(t, cfg, fails("omp exit 1: Claude AI usage limit reached|"+strconv.FormatInt(reset.Unix(), 10)), n, pauseNow, true)
	if !ledger.IsPolicySkip(rec.Error) || consecutiveFails(t, cfg) != 0 {
		t.Fatalf("a used-up subscription must not be a skill failure: error=%q fails=%d", rec.Error, consecutiveFails(t, cfg))
	}
	e, ok := providerpause.Check(cfg.WorkspaceDir, "anthropic", pauseNow)
	if !ok || e.Reason != "subscription_exhausted" || !e.Until.Equal(reset) {
		t.Fatalf("pause = %+v ok=%v, want until the reset %v", e, ok, reset)
	}
	wantContains(t, "remedy", rec.Remedy, "anthropic subscription is used up until "+reset.Format("2006-01-02 15:04 MST"), "add another subscription provider")
	if a := n.alerts(); len(a) != 1 || a[0].Severity != channels.Error {
		t.Fatalf("alerts = %+v, want one Error alert", a)
	}
	o := fails()
	rec = runFail(t, cfg, o, n, pauseNow.Add(time.Hour), true)
	if o.calls != 0 || !strings.HasPrefix(rec.Error, "provider paused: anthropic is subscription_exhausted until") {
		t.Fatalf("calls=%d error=%q", o.calls, rec.Error)
	}
	wantContains(t, "skip", rec.Error, "what to do: the anthropic subscription is used up")
	if len(n.alerts()) != 1 {
		t.Fatalf("the paused tick alerted again: %d alerts", len(n.alerts()))
	}
	o = fails()
	runFail(t, cfg, o, n, reset.Add(time.Minute), true)
	if o.calls != 1 {
		t.Fatal("the run did not resume after the reset")
	}
}

// (b) A credential omp cannot use (a login is there, omp finds no key in it)
// cascades, pauses the provider so later ticks start on the fallback, alerts
// once with the fix, and the delivered result says why it came from the
// fallback.
func TestMissingKeyCascadesPausesAndAlertsOnce(t *testing.T) {
	cfg := failCfg(t, "anthropic", "anthropic", "openrouter")
	n := &recordNotify{}
	signedIn := func(string) bool { return true }
	rec := runFailWith(t, cfg, fails("omp exit 1: No API key found for anthropic. Use /login"), n, pauseNow, true, signedIn)
	if rec.Provider != "openrouter" || rec.FallbackReason != "auth_missing" || rec.SkillSuccess == nil || !*rec.SkillSuccess {
		t.Fatalf("provider=%s fallback=%s error=%q", rec.Provider, rec.FallbackReason, rec.Error)
	}
	if e, ok := providerpause.Check(cfg.WorkspaceDir, "anthropic", pauseNow.Add(5*time.Hour)); !ok || e.Reason != "auth_missing" {
		t.Fatalf("pause = %+v ok=%v, want anthropic paused for hours", e, ok)
	}
	wantContains(t, "remedy", rec.Remedy, "no anthropic login here", "aeon auth login anthropic", "remove anthropic from [cascade].order", "aeon provider unpause anthropic")
	alerts := n.alerts()
	if len(alerts) != 1 || alerts[0].Severity != channels.Error {
		t.Fatalf("alerts = %+v", alerts)
	}
	wantContains(t, "alert", alerts[0].Body, "anthropic auth_missing", "it ran on openrouter instead")
	var result *channels.Message
	for i, m := range n.msgs {
		if m.ThreadKey == "heartbeat" {
			result = &n.msgs[i]
		}
	}
	// The fallback is a warning in the footer, not a [WARN] title.
	if result == nil || result.Severity != channels.Info || result.Title != "heartbeat" {
		t.Fatalf("result message = %+v, want the plain skill title", result)
	}
	wantContains(t, "result footer", result.Body, "· ⚠️ ran on openrouter after auth_missing")

	o := fails()
	rec = runFail(t, cfg, o, n, pauseNow.Add(10*time.Minute), true)
	if o.calls != 1 || rec.Provider != "openrouter" || rec.Attempts != 1 {
		t.Fatalf("next tick: calls=%d provider=%s attempts=%d", o.calls, rec.Provider, rec.Attempts)
	}
	if len(n.alerts()) != 1 {
		t.Fatalf("the same failure alerted again: %d alerts", len(n.alerts()))
	}
}

// (c) A revoked API key is paused rather than retried every tick, the remedy
// names the env var to rotate, and lifting the pause lets the next tick try.
func TestRevokedKeyIsPausedAndNamesTheKey(t *testing.T) {
	cfg := failCfg(t, "openrouter", "openrouter")
	n := &recordNotify{}
	rec := runFail(t, cfg, fails("omp exit 1: 401 User not found."), n, pauseNow, true)
	if !ledger.IsPolicySkip(rec.Error) {
		t.Fatalf("error = %q, want a policy skip", rec.Error)
	}
	wantContains(t, "remedy", rec.Remedy, "openrouter rejected OPENROUTER_API_KEY", "create a new key")
	o := fails()
	runFail(t, cfg, o, n, pauseNow.Add(10*time.Minute), true)
	if o.calls != 0 {
		t.Fatal("a dead key was retried on the next tick")
	}
	// A person running the skill by hand still reaches the provider.
	o = fails("401 User not found.")
	runFail(t, cfg, o, n, pauseNow.Add(11*time.Minute), false)
	if o.calls != 1 {
		t.Fatal("a manual run must still try the paused provider")
	}
	if err := providerpause.Clear(cfg.WorkspaceDir, "openrouter", pauseNow.Add(12*time.Minute)); err != nil {
		t.Fatal(err)
	}
	o = fails()
	runFail(t, cfg, o, n, pauseNow.Add(13*time.Minute), true)
	if o.calls != 1 {
		t.Fatal("an unpaused provider was not tried")
	}
}

// (d) invalid_grant (a rotated-away refresh token) is a rejected login: the
// remedy is a fresh sign-in, not an API key.
func TestInvalidGrantAsksForAFreshLogin(t *testing.T) {
	cfg := failCfg(t, "anthropic", "anthropic")
	rec := runFail(t, cfg, fails(`omp exit 1: {"error":"invalid_grant","error_description":"Refresh token revoked"}`), &recordNotify{}, pauseNow, true)
	if e, ok := providerpause.Check(cfg.WorkspaceDir, "anthropic", pauseNow); !ok || e.Reason != "auth_invalid" {
		t.Fatalf("pause = %+v ok=%v", e, ok)
	}
	wantContains(t, "remedy", rec.Remedy, "anthropic rejected its login", "aeon auth login anthropic")
	if strings.Contains(rec.Remedy, "API_KEY") {
		t.Fatalf("a subscription failure must not be fixed with an API key: %q", rec.Remedy)
	}
}

// (e) OpenRouter out of credit pauses it for hours and points at the top-up.
func TestOpenRouterOutOfCreditsPointsAtTopUp(t *testing.T) {
	cfg := failCfg(t, "openrouter", "openrouter")
	rec := runFail(t, cfg, fails("omp exit 1: 402 Insufficient credits. Add more using https://openrouter.ai/settings/credits"), &recordNotify{}, pauseNow, true)
	e, ok := providerpause.Check(cfg.WorkspaceDir, "openrouter", pauseNow)
	if !ok || e.Reason != "credits_exhausted" || !e.Until.Equal(pauseNow.Add(6*time.Hour)) {
		t.Fatalf("pause = %+v ok=%v", e, ok)
	}
	wantContains(t, "remedy", rec.Remedy, "https://openrouter.ai/settings/credits")
	if !ledger.IsPolicySkip(rec.Error) {
		t.Fatalf("error = %q", rec.Error)
	}
}

// (f) A retired model cascades to a provider that resolves its own model,
// does not pause the provider (other tiers on it still work), and says to
// repin; with nowhere to go it is a real failure the operator must fix.
func TestRetiredModelCascadesAndAsksForARepin(t *testing.T) {
	cfg := failCfg(t, "anthropic", "anthropic", "openrouter")
	retired := `omp exit 1: 404 {"type":"error","error":{"type":"not_found_error","message":"model: claude-3-opus-20240229"}}`
	rec := runFail(t, cfg, fails(retired), &recordNotify{}, pauseNow, true)
	if rec.Provider != "openrouter" || rec.FallbackReason != "model_not_found" {
		t.Fatalf("provider=%s fallback=%s error=%q", rec.Provider, rec.FallbackReason, rec.Error)
	}
	if _, ok := providerpause.Check(cfg.WorkspaceDir, "anthropic", pauseNow); ok {
		t.Fatal("a retired model paused the whole provider")
	}
	wantContains(t, "remedy", rec.Remedy, "repin [models]")

	cfg = failCfg(t, "anthropic", "anthropic")
	rec = runFail(t, cfg, fails(retired), &recordNotify{}, pauseNow, true)
	if ledger.IsPolicySkip(rec.Error) || consecutiveFails(t, cfg) != 1 {
		t.Fatalf("a retired model with no fallback must count as a failure: error=%q", rec.Error)
	}
	wantContains(t, "remedy", rec.Remedy, "repin [models]")
}

// (h) When every provider fails the remedy lists each attempt with its own
// fix, and one alert carries them all.
func TestEveryProviderFailingListsEachRemedy(t *testing.T) {
	cfg := failCfg(t, "anthropic", "anthropic", "openrouter")
	n := &recordNotify{}
	rec := runFail(t, cfg, fails("Claude AI usage limit reached", "402 Insufficient credits"), n, pauseNow, true)
	if rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatal("the run should have failed")
	}
	wantContains(t, "remedy", rec.Remedy, "every provider failed: 1) anthropic subscription_exhausted:", "2) openrouter credits_exhausted: OpenRouter")
	for _, p := range []string{"anthropic", "openrouter"} {
		if _, ok := providerpause.Check(cfg.WorkspaceDir, p, pauseNow); !ok {
			t.Errorf("%s was not paused", p)
		}
	}
	alerts := n.alerts()
	if len(alerts) != 1 {
		t.Fatalf("alerts = %d, want one carrying both", len(alerts))
	}
	wantContains(t, "alert", alerts[0].Body, "anthropic subscription_exhausted", "openrouter credits_exhausted", "it did not complete")
}

// (i) An alert is sent once per provider and class until the provider works
// again; after it recovers, the next failure is news.
func TestAlertIsDedupedUntilTheProviderRecovers(t *testing.T) {
	cfg := failCfg(t, "openrouter", "openrouter")
	n := &recordNotify{}
	runFail(t, cfg, fails("401 Incorrect API key provided"), n, pauseNow, false)
	runFail(t, cfg, fails("401 Incorrect API key provided"), n, pauseNow.Add(time.Minute), false)
	if got := len(n.alerts()); got != 1 {
		t.Fatalf("alerts = %d after two identical failures, want 1", got)
	}
	rec := runFail(t, cfg, fails(), n, pauseNow.Add(2*time.Minute), false)
	if rec.SkillSuccess == nil || !*rec.SkillSuccess {
		t.Fatalf("recovery run failed: %q", rec.Error)
	}
	if _, ok := providerpause.Check(cfg.WorkspaceDir, "openrouter", pauseNow.Add(2*time.Minute)); ok {
		t.Fatal("a successful run must lift the provider's pause")
	}
	runFail(t, cfg, fails("401 Incorrect API key provided"), n, pauseNow.Add(3*time.Minute), false)
	if got := len(n.alerts()); got != 2 {
		t.Fatalf("alerts = %d after a recovery and a new failure, want 2", got)
	}
}

// A transient failure (a rate limit, an outage) clears up by itself and is not
// alerted.
func TestTransientFailureIsNotAlerted(t *testing.T) {
	cfg := failCfg(t, "openrouter", "openrouter")
	n := &recordNotify{}
	runFail(t, cfg, fails("429 Too Many Requests"), n, pauseNow, true)
	runFail(t, cfg, fails("503 Service Unavailable"), n, pauseNow.Add(time.Hour), false)
	if got := len(n.alerts()); got != 0 {
		t.Fatalf("alerts = %d for transient failures", got)
	}
}

// A provider with no key or login at all is not paused: the run cascades and
// alerts once, but adding the key works on the next run, with no 6h wait or
// unpause step.
func TestNoKeyAtAllDoesNotPause(t *testing.T) {
	cfg := failCfg(t, "anthropic", "anthropic", "openrouter")
	n := &recordNotify{}
	noLogin := func(string) bool { return false }
	rec := runFailWith(t, cfg, fails("omp exit 1: No API key found for anthropic. Use /login"), n, pauseNow, true, noLogin)
	if rec.Provider != "openrouter" || rec.FallbackReason != "auth_missing" {
		t.Fatalf("provider=%s fallback=%s error=%q", rec.Provider, rec.FallbackReason, rec.Error)
	}
	if e, ok := providerpause.Check(cfg.WorkspaceDir, "anthropic", pauseNow.Add(time.Minute)); ok {
		t.Fatalf("anthropic paused with no key at all: %+v", e)
	}
	wantContains(t, "remedy", rec.Remedy, "no anthropic login here", "aeon auth login anthropic")
	if strings.Contains(rec.Remedy, "unpause") {
		t.Errorf("remedy names an unpause for no pause: %q", rec.Remedy)
	}
	if len(n.alerts()) != 1 {
		t.Fatalf("alerts = %d, want 1", len(n.alerts()))
	}
	// A manual run with nowhere to cascade fails, still without a pause.
	cfg = failCfg(t, "openrouter")
	rec = runFailWith(t, cfg, fails("omp exit 1: No API key found for openrouter."), &recordNotify{}, pauseNow, false, noLogin)
	if rec.SkillSuccess != nil && *rec.SkillSuccess {
		t.Fatalf("run succeeded: %+v", rec)
	}
	if e, ok := providerpause.Check(cfg.WorkspaceDir, "openrouter", pauseNow.Add(time.Minute)); ok {
		t.Fatalf("openrouter paused by a manual run with no key: %+v", e)
	}
}
