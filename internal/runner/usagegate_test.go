package runner

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/providerpause"
)

func TestUnknownUsageConservativeSkip(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Subscriptions = map[string]config.Subscription{"primary": {Provider: "anthropic", UsageTargetPercent: 80}}
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	deps := Deps{OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Usage: &auth.UsageSnap{Known: false}, Now: func() time.Time { return time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC) }}
	rec, _ := Run(context.Background(), cfg, Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoScore: true, NoNotify: true}, deps)
	if fake.calls != 0 {
		t.Fatal("unknown usage with a configured subscription must not spend")
	}
	if rec == nil || !strings.Contains(rec.Error, "undiscoverable") {
		t.Fatalf("want conservative skip, got %q", rec.Error)
	}

	// With allow_unknown_usage the same run proceeds.
	cfg.Subscriptions = map[string]config.Subscription{"primary": {Provider: "anthropic", UsageTargetPercent: 80, AllowUnknownUsage: true}}
	fake2 := &fakeOMP{text: "HEARTBEAT_OK"}
	deps.OMP = fake2
	rec, err = Run(context.Background(), cfg, Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoScore: true, NoNotify: true}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if fake2.calls == 0 {
		t.Fatal("allow_unknown_usage should let the run proceed")
	}
	if rec.SkillSuccess == nil || !*rec.SkillSuccess {
		t.Fatalf("%+v", rec)
	}
}

// TestUsageReadBeforeEachRun: with no pinned snapshot the usage gate reads
// usage fresh for every scheduled run, so a batch of due skills stops once an
// earlier run pushes usage over the target instead of reusing one stale read.
func TestUsageReadBeforeEachRun(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Subscriptions = map[string]config.Subscription{"primary": {Provider: "anthropic", UsageTargetPercent: 80}}
	reads := []float64{10, 95}
	probes := 0
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	deps := Deps{OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC) },
		UsageProbe: func(*config.File) auth.UsageSnap {
			pct := reads[probes]
			probes++
			return auth.UsageSnap{Known: true, Percent: pct}
		}}
	opts := Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoScore: true, NoNotify: true}
	if _, err := Run(context.Background(), cfg, opts, deps); err != nil {
		t.Fatal(err)
	}
	rec, err := Run(context.Background(), cfg, opts, deps)
	if err != nil {
		t.Fatal(err)
	}
	if probes != 2 {
		t.Fatalf("usage must be read before each run, reads=%d", probes)
	}
	if fake.calls != 1 || !strings.HasPrefix(rec.Error, "usage gate:") {
		t.Fatalf("the second run must be gated on the fresh read: calls=%d err=%q", fake.calls, rec.Error)
	}
}

// TestUsageSkipMessageShowsEffectiveLimits: the skip message names the target
// and reserve OverTarget applied, so an unset subscription reads as the
// defaults 80/10, not "target 0% reserve 0%", and near renewal it says only
// the reserve applies.
func TestUsageSkipMessageShowsEffectiveLimits(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	if got := usageSkipMessage("", 85, config.Subscription{}, now); got != "usage gate: 85% used, target 80% reserve 10%" {
		t.Fatalf("unset subscription: %q", got)
	}
	if got := usageSkipMessage("openai-codex", 85, config.Subscription{UsageTargetPercent: 70, ReservePercent: 20}, now); got != "usage gate: openai-codex 85% used, target 70% reserve 20%" {
		t.Fatalf("configured subscription: %q", got)
	}
	near := config.Subscription{RenewalDate: "2026-09-02", Timezone: "UTC"}
	if got := usageSkipMessage("anthropic", 95, near, now); got != "usage gate: anthropic 95% used, near renewal so only the reserve 10% applies" {
		t.Fatalf("near renewal: %q", got)
	}
}

// TestUsageGatePerProvider: the gate reads the provider the run starts on, not
// the busiest one in the profile. Codex at 2% with anthropic at 87% lets a
// codex run through, the same reading skips an anthropic run naming
// anthropic, and a codex run whose provider is paused is gated on the
// provider the cascade moves it to.
func TestUsageGatePerProvider(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	snap := &auth.UsageSnap{Known: true, Provider: "anthropic", Percent: 87, ByProvider: map[string]float64{"openai-codex": 2, "anthropic": 87}}
	run := func(t *testing.T, provider string, setup func(*config.File)) (*fakeOMP, string) {
		t.Helper()
		root := t.TempDir()
		writeInstance(t, root)
		cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
		if err != nil {
			t.Fatal(err)
		}
		cfg.OMP.Provider = provider
		if setup != nil {
			setup(cfg)
		}
		fake := &fakeOMP{text: "HEARTBEAT_OK"}
		deps := Deps{OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Usage: snap, Now: func() time.Time { return now },
			PickSelector: func(provider, tier string) string { return provider + "/model" }}
		rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoScore: true, NoNotify: true}, deps)
		if err != nil {
			t.Fatal(err)
		}
		return fake, rec.Error
	}

	if fake, msg := run(t, "openai-codex", nil); fake.calls != 1 {
		t.Fatalf("a codex run at 2%% was gated on anthropic usage: %q", msg)
	}
	if fake, msg := run(t, "anthropic", nil); fake.calls != 0 || msg != "usage gate: anthropic 87% used, target 80% reserve 10%" {
		t.Fatalf("an anthropic run at 87%% must skip naming anthropic: calls=%d %q", fake.calls, msg)
	}
	// Auto with an anthropic subscription gates on the subscription's provider.
	if fake, msg := run(t, "auto", func(cfg *config.File) {
		cfg.Subscriptions = map[string]config.Subscription{"primary": {Provider: "anthropic", UsageTargetPercent: 80, ReservePercent: 10}}
	}); fake.calls != 0 || !strings.HasPrefix(msg, "usage gate: anthropic 87% used") {
		t.Fatalf("auto with an anthropic subscription: calls=%d %q", fake.calls, msg)
	}
	// Codex is paused, so the run starts on anthropic and is gated there.
	if fake, msg := run(t, "openai-codex", func(cfg *config.File) {
		cfg.Cascade.Order = []string{"openai-codex", "anthropic"}
		cfg.Cascade.On = []string{"rate_limited"}
		if err := providerpause.Set(cfg.WorkspaceDir, "openai-codex", "rate_limited", now.Add(time.Hour), now); err != nil {
			t.Fatal(err)
		}
	}); fake.calls != 0 || !strings.HasPrefix(msg, "usage gate: anthropic 87% used") {
		t.Fatalf("a paused codex run cascading to anthropic: calls=%d %q", fake.calls, msg)
	}
	// A provider with no reading of its own is not capped by another
	// provider's subscription.
	if fake, msg := run(t, "openrouter", func(cfg *config.File) {
		cfg.Subscriptions = map[string]config.Subscription{"primary": {Provider: "anthropic", UsageTargetPercent: 80, ReservePercent: 10}}
	}); fake.calls != 1 {
		t.Fatalf("an openrouter run was gated by the anthropic subscription: %q", msg)
	}
}
