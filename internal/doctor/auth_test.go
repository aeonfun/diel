package doctor

import (
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/providerpause"
	"github.com/aeonfun/aeon-next/internal/remedy"
)

var authNow = time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)

func authCfg(t *testing.T, sub config.Subscription, order ...string) *config.File {
	t.Helper()
	cfg := &config.File{WorkspaceDir: t.TempDir(), Subscriptions: map[string]config.Subscription{"primary": sub}}
	cfg.Cascade.Order = order
	return cfg
}

func quiet() authState {
	return authState{
		durable: map[string]bool{}, vault: map[string]bool{},
		usageKnown: func() bool { return true },
		getenv:     func(string) string { return "" },
		env:        remedy.Env{Getenv: func(string) string { return "" }},
	}
}

// (g) A configured subscription whose usage cannot be read (a durable token
// has no usage row) makes the usage gate skip every scheduled run: doctor says
// so, and how to fix it, before or after it has happened.
func TestDoctorWarnsTheUsageGateSkipsEverything(t *testing.T) {
	sub := config.Subscription{Provider: "anthropic", UsageTargetPercent: 80}
	st := quiet()
	st.durable = map[string]bool{"anthropic": true}
	st.usageKnown = func() bool { return false }
	got := authChecks(authCfg(t, sub), authNow, st)
	if !has(got, "warn", "usage gate will skip every scheduled run") || !has(got, "warn", "allow_unknown_usage = true") {
		t.Fatalf("findings = %v", got)
	}

	st = quiet()
	st.recs = []*ledger.Record{
		{ID: "r2", Error: "usage gate: quota undiscoverable, running conservatively"},
		{ID: "r1", Error: "usage gate: quota undiscoverable, running conservatively"},
	}
	if got := authChecks(authCfg(t, sub), authNow, st); !has(got, "warn", "usage gate skipped 2 of the last 2 runs") {
		t.Fatalf("findings = %v", got)
	}

	sub.AllowUnknownUsage = true
	st.durable = map[string]bool{"anthropic": true}
	st.usageKnown = func() bool { return false }
	if got := authChecks(authCfg(t, sub), authNow, st); len(got) != 0 {
		t.Fatalf("allow_unknown_usage opted out, findings = %v", got)
	}
}

// Recent credential, credit and model failures are listed with their remedy
// until a later attempt on that provider succeeds; transient ones are not.
func TestDoctorListsRecentProviderFailures(t *testing.T) {
	cfg := authCfg(t, config.Subscription{})
	providerpause.Set(cfg.WorkspaceDir, "openrouter", "credits_exhausted", authNow.Add(6*time.Hour), authNow)
	st := quiet()
	st.recs = []*ledger.Record{ // newest first
		{ID: "r3", CreatedAt: authNow, AttemptLog: []ledger.Attempt{{Provider: "openrouter", Reason: "credits_exhausted"}}},
		{ID: "r2", CreatedAt: authNow.Add(-time.Hour), AttemptLog: []ledger.Attempt{{Provider: "anthropic", Reason: "auth_invalid"}, {Provider: "openai-codex"}}},
		{ID: "r1", CreatedAt: authNow.Add(-2 * time.Hour), AttemptLog: []ledger.Attempt{{Provider: "openai-codex", Reason: "auth_missing"}, {Provider: "zai", Reason: "rate_limited"}}},
	}
	got := authChecks(cfg, authNow, st)
	if !has(got, "warn", "provider openrouter failed with credits_exhausted in run r3") || !has(got, "warn", "https://openrouter.ai/settings/credits") {
		t.Fatalf("findings = %v", got)
	}
	if !has(got, "warn", "provider anthropic failed with auth_invalid in run r2") {
		t.Fatalf("findings = %v", got)
	}
	if has(got, "warn", "openai-codex failed") {
		t.Fatalf("openai-codex recovered in a later run, findings = %v", got)
	}
	if has(got, "warn", "zai") {
		t.Fatalf("a rate limit clears by itself, findings = %v", got)
	}
}

// A provider in [cascade] order with no credential here is named with how to
// add one or drop it from the order.
func TestDoctorFlagsCascadeProvidersWithNoCredential(t *testing.T) {
	cfg := authCfg(t, config.Subscription{}, "anthropic", "openrouter", "deepseek")
	st := quiet()
	st.vault = map[string]bool{"anthropic": true}
	st.getenv = func(k string) string {
		if k == "DEEPSEEK_API_KEY" {
			return "sk-x"
		}
		return ""
	}
	got := authChecks(cfg, authNow, st)
	if !has(got, "warn", "cascade provider openrouter has no credential") || !has(got, "warn", "OPENROUTER_API_KEY") {
		t.Fatalf("findings = %v", got)
	}
	if has(got, "warn", "cascade provider anthropic") || has(got, "warn", "cascade provider deepseek") {
		t.Fatalf("a provider with a credential was flagged: %v", got)
	}
}

// On a machine whose schedule runs on Actions, a cascade provider with no
// credential here is a note: Actions has its own secrets.
func TestCascadeNoCredentialIsANoteWhenActionsOwns(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	cfg := authCfg(t, config.Subscription{}, "anthropic", "openrouter")
	cfg.Scheduler.Owner = "actions"
	st := quiet()
	st.vault = map[string]bool{"anthropic": true}
	got := authChecks(cfg, authNow, st)
	if !has(got, "note", "cascade provider openrouter has no credential") || has(got, "warn", "cascade provider openrouter") {
		t.Fatalf("findings = %v", got)
	}
}

// An active pause names its remedy, and a credential pause is a warning.
func TestProviderPauseFindingsCarryTheRemedy(t *testing.T) {
	cfg := &config.File{WorkspaceDir: t.TempDir()}
	providerpause.Set(cfg.WorkspaceDir, "openrouter", "auth_invalid", authNow.Add(6*time.Hour), authNow)
	got := providerPauseFindings(cfg, authNow)
	if !has(got, "warn", "openrouter is paused (auth_invalid)") || !has(got, "warn", "What to do: openrouter rejected OPENROUTER_API_KEY") {
		t.Fatalf("findings = %v", got)
	}
}

// A model typed once with `aeon run --model` is not a pin: doctor does not ask
// to repin [models] for it, but still reports a pinned model that is gone.
func TestDoctorSkipsAModelFlagTypo(t *testing.T) {
	st := quiet()
	st.recs = []*ledger.Record{
		{ID: "r2", CreatedAt: authNow, ModelOverride: true, AttemptLog: []ledger.Attempt{{Provider: "openrouter", Model: "openrouter/google/nosuch-model-9", Reason: "model_not_found"}}},
	}
	if got := authChecks(authCfg(t, config.Subscription{}), authNow, st); has(got, "warn", "nosuch-model-9") {
		t.Fatalf("flag typo reported as a pin: %v", got)
	}
	st.recs[0].ModelOverride = false
	if got := authChecks(authCfg(t, config.Subscription{}), authNow, st); !has(got, "warn", "repin [models]") {
		t.Fatalf("pinned model gone not reported: %v", got)
	}
}
