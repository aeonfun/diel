package runner

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/providerpause"
)

func TestUsageRoutingBeforeEveryRun(t *testing.T) {
	t.Parallel()
	for _, scheduled := range []bool{false, true} {
		root := t.TempDir()
		writeInstance(t, root)
		cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
		if err != nil {
			t.Fatal(err)
		}
		cfg.OMP.Provider = "anthropic"
		cfg.Cascade.Order = []string{"anthropic", "openai-codex"}
		cfg.Cascade.UsageThresholdPercent = 95
		cfg.Models.Standard = "anthropic/claude-sonnet-5-5"
		probes := 0
		claude := []float64{94.9, 95, 99, 20}
		fake := &fakeOMP{text: "HEARTBEAT_OK"}
		deps := Deps{OMP: fake, Git: noopGit{}, Notify: skipNotify{},
			Now:          func() time.Time { return time.Date(2026, 10, 17, 8, 0, 0, 0, time.UTC) },
			PickSelector: func(provider, tier string) string { return provider + "/model" },
			UsageProbe: func(*config.File) auth.UsageSnap {
				pct := claude[probes]
				probes++
				return auth.UsageSnap{Known: true, Provider: "anthropic", Percent: pct,
					ByProvider: map[string]float64{"anthropic": pct, "openai-codex": 12}}
			}}
		for i, want := range []string{"anthropic", "openai-codex", "openai-codex", "anthropic"} {
			rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", Scheduled: scheduled, NoGit: true, NoScore: true, NoNotify: true}, deps)
			if err != nil || rec.Provider != want || rec.SkillSuccess == nil || !*rec.SkillSuccess {
				t.Fatalf("scheduled=%v run=%d want=%s rec=%+v err=%v", scheduled, i, want, rec, err)
			}
			if rec.Quota == nil || rec.Quota.Providers["anthropic"] != claude[i] {
				t.Fatalf("quota missing from run %d: %+v", i, rec.Quota)
			}
			if want == "openai-codex" && rec.FallbackReason != "usage_threshold" {
				t.Fatalf("missing threshold reason: %+v", rec)
			}
		}
		if probes != 4 || fake.calls != 4 {
			t.Fatalf("probes=%d calls=%d", probes, fake.calls)
		}
	}
}

// TestUsageSwitchSendsPlainMessage: a planned usage switch is how routing is
// meant to work, so its message is a normal one, with no Warn label and no
// "ran on ... after ..." title.
func TestUsageSwitchSendsPlainMessage(t *testing.T) {
	for _, quotas := range []map[string]float64{
		{"anthropic": 99, "openai-codex": 12},
		{"openai-codex": 12},
	} {
		cfg := failCfg(t, "anthropic", "anthropic", "openai-codex")
		cfg.Cascade.UsageThresholdPercent = 95
		n := &recordNotify{}
		rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoScore: true}, Deps{
			OMP: &fakeOMP{text: sentResult}, Git: noopGit{}, Notify: n,
			Now:          func() time.Time { return time.Date(2026, 10, 22, 17, 0, 0, 0, time.UTC) },
			PickSelector: func(provider, tier string) string { return provider + "/model" },
			UsageProbe: func(*config.File) auth.UsageSnap {
				return auth.UsageSnap{ByProvider: quotas}
			}})
		if err != nil || rec.Provider != "openai-codex" || !plannedSwitch(rec.FallbackReason) {
			t.Fatalf("quotas=%v rec=%+v err=%v", quotas, rec, err)
		}
		if len(n.msgs) != 1 || n.msgs[0].Severity != channels.Info || n.msgs[0].Title != "heartbeat" {
			t.Fatalf("quotas=%v msgs=%+v, want one plain Info message", quotas, n.msgs)
		}
	}
}

func TestUsageRoutingUnknownAndSpent(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		quotas map[string]float64
		want   string
	}{
		{"unreadable primary", map[string]float64{"openai-codex": 10}, "openai-codex"},
		{"both spent", map[string]float64{"anthropic": 95, "openai-codex": 99}, ""},
		{"both unreadable", map[string]float64{}, ""},
		{"logged-in fallback unreadable", map[string]float64{"anthropic": 97}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := &config.File{}
			cfg.Cascade.Order = []string{"anthropic", "openai-codex"}
			cfg.Cascade.UsageThresholdPercent = 95
			snap := &auth.UsageSnap{ByProvider: c.quotas}
			deps := Deps{PickSelector: func(provider, tier string) string { return provider + "/model" }}
			p, _, reason := usageProvider(cfg, "anthropic", "anthropic/model", "standard", snap, deps, time.Now())
			if p != c.want {
				t.Fatalf("provider=%q want=%q reason=%s", p, c.want, reason)
			}
			if p == "" && !strings.HasPrefix(reason, "usage gate:") {
				t.Fatalf("not a policy skip: %q", reason)
			}
			if c.name == "unreadable primary" && reason != "usage_unknown" {
				t.Fatalf("unknown quota disguised as a threshold: %q", reason)
			}
		})
	}
}

func TestUsageRoutingNeverRetriesSpentProvider(t *testing.T) {
	t.Parallel()
	cfg := &config.File{}
	cfg.Cascade.Order = []string{"anthropic", "openai-codex"}
	cfg.Cascade.UsageThresholdPercent = 95
	deps := Deps{Now: time.Now,
		Usage:        &auth.UsageSnap{ByProvider: map[string]float64{"anthropic": 96, "openai-codex": 20}},
		PickSelector: func(provider, tier string) string { return provider + "/model" }}
	if p, _ := nextCascade(cfg, cfg.Cascade.Order, map[string]bool{"openai-codex": true}, deps, "standard"); p != "" {
		t.Fatalf("reactive retry returned to spent provider: %s", p)
	}
}

func TestUsageRoutingScorerFollowsFallback(t *testing.T) {
	t.Parallel()
	cfg := &config.File{}
	cfg.Cascade.UsageThresholdPercent = 95
	cfg.Models.Scorer = "anthropic/claude-sonnet-5-5"
	rec := &ledger.Record{Provider: "openai-codex", ActualModel: "openai-codex/gpt-6.1-sol", FallbackReason: "usage_threshold"}
	if got := scorerModel(cfg, rec); got != config.DefaultModel("openai-codex", "scorer") {
		t.Fatalf("scorer stayed on exhausted Claude: %s", got)
	}
	cfg.Cascade.UsageThresholdPercent = 0
	if got := scorerModel(cfg, rec); got != cfg.Models.Scorer {
		t.Fatalf("default scorer pin changed without opt-in: %s", got)
	}
}

func TestUsageRoutingRecoversOnlyExhaustionPause(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{providerpause.SubscriptionExhausted, providerpause.RateLimited, providerpause.AuthInvalid} {
		cfg := &config.File{WorkspaceDir: t.TempDir()}
		cfg.Cascade.Order = []string{"anthropic", "openai-codex"}
		cfg.Cascade.UsageThresholdPercent = 95
		now := time.Now()
		if err := providerpause.Set(cfg.WorkspaceDir, "anthropic", reason, now.Add(time.Hour), now); err != nil {
			t.Fatal(err)
		}
		snap := &auth.UsageSnap{ByProvider: map[string]float64{"anthropic": 20, "openai-codex": 10}}
		deps := Deps{PickSelector: func(provider, tier string) string { return provider + "/model" }}
		p, _, _ := usageProvider(cfg, "anthropic", "anthropic/model", "standard", snap, deps, now)
		want := "openai-codex"
		if reason == providerpause.SubscriptionExhausted {
			want = "anthropic"
		}
		if p != want {
			t.Fatalf("pause %s: provider=%s want=%s", reason, p, want)
		}
		_, paused := providerpause.Check(cfg.WorkspaceDir, "anthropic", now)
		if paused != (reason != providerpause.SubscriptionExhausted) {
			t.Fatalf("pause %s incorrectly changed", reason)
		}
	}
}

// TestUsageRoutingLoggedInUnreadableIsLastResort: an instance skipped every run
// for over a day because its codex fallback had a seeded login but no quota reading
// while the Anthropic plan sat at 97-100%. A logged-in provider whose quota
// cannot be read is used, but only after every readable one is spent.
func TestUsageRoutingLoggedInUnreadableIsLastResort(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		quotas map[string]float64
		login  map[string]bool
		want   string
		reason string
	}{
		{"spent primary, logged-in unreadable fallback", map[string]float64{"anthropic": 97}, map[string]bool{"openai-codex": true}, "openai-codex", reasonUsageUnknown},
		{"readable primary below threshold wins", map[string]float64{"anthropic": 50}, map[string]bool{"openai-codex": true}, "anthropic", reasonUsageThreshold},
		{"readable fallback beats unreadable primary", map[string]float64{"openai-codex": 10}, map[string]bool{"anthropic": true, "openai-codex": true}, "openai-codex", reasonUsageUnknown},
		{"both unreadable, primary logged in", map[string]float64{}, map[string]bool{"anthropic": true, "openai-codex": true}, "anthropic", reasonUsageUnknown},
		{"unreadable fallback with no login", map[string]float64{"anthropic": 97}, map[string]bool{}, "", ""},
		{"both spent", map[string]float64{"anthropic": 97, "openai-codex": 99}, map[string]bool{"anthropic": true, "openai-codex": true}, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := &config.File{WorkspaceDir: t.TempDir()}
			cfg.Cascade.Order = []string{"anthropic", "openai-codex"}
			cfg.Cascade.UsageThresholdPercent = 95
			snap := &auth.UsageSnap{ByProvider: c.quotas}
			deps := Deps{
				PickSelector: func(provider, tier string) string { return provider + "/model" },
				HasLogin:     func(provider string) bool { return c.login[provider] },
			}
			p, sel, reason := usageProvider(cfg, "anthropic", "anthropic/model", "standard", snap, deps, time.Now())
			if p != c.want {
				t.Fatalf("provider=%q want=%q reason=%s", p, c.want, reason)
			}
			if p == "" {
				if !strings.HasPrefix(reason, "usage gate:") {
					t.Fatalf("not a policy skip: %q", reason)
				}
				return
			}
			if reason != c.reason || sel != p+"/model" {
				t.Fatalf("reason=%q selector=%q", reason, sel)
			}
		})
	}
}

// TestUsageRoutingLoggedInUnreadablePauseHolds: a paused provider stays
// skipped even when it is the only logged-in one, so a real 429 still stops it.
func TestUsageRoutingLoggedInUnreadablePauseHolds(t *testing.T) {
	t.Parallel()
	cfg := &config.File{WorkspaceDir: t.TempDir()}
	cfg.Cascade.Order = []string{"anthropic", "openai-codex"}
	cfg.Cascade.UsageThresholdPercent = 95
	now := time.Now()
	if err := providerpause.Set(cfg.WorkspaceDir, "openai-codex", providerpause.RateLimited, now.Add(time.Hour), now); err != nil {
		t.Fatal(err)
	}
	snap := &auth.UsageSnap{ByProvider: map[string]float64{"anthropic": 97}}
	deps := Deps{PickSelector: func(provider, tier string) string { return provider + "/model" },
		HasLogin: func(string) bool { return true }}
	if p, _, reason := usageProvider(cfg, "anthropic", "anthropic/model", "standard", snap, deps, now); p != "" {
		t.Fatalf("paused provider used: %s (%s)", p, reason)
	}
}

// TestUsageRoutingNamesADisabledLogin: one instance skipped 525 runs over ~82h
// with only "openai-codex quota unknown" because omp had disabled its seeded
// Codex login (refresh token rotated elsewhere). The skip line now says the
// login is dead and why, so the operator knows to re-export it.
func TestUsageRoutingNamesADisabledLogin(t *testing.T) {
	t.Parallel()
	cfg := &config.File{WorkspaceDir: t.TempDir()}
	cfg.Cascade.Order = []string{"anthropic", "openai-codex"}
	cfg.Cascade.UsageThresholdPercent = 95
	snap := &auth.UsageSnap{ByProvider: map[string]float64{"anthropic": 98}}
	deps := Deps{
		PickSelector: func(provider, tier string) string { return provider + "/model" },
		HasLogin:     func(string) bool { return false },
		DisabledLogin: func(provider string) string {
			if provider == "openai-codex" {
				return "Encountered invalidated oauth token for user"
			}
			return ""
		},
	}
	p, _, reason := usageProvider(cfg, "anthropic", "anthropic/model", "standard", snap, deps, time.Now())
	if p != "" {
		t.Fatalf("disabled login used: %s", p)
	}
	if !strings.Contains(reason, "openai-codex quota unknown (login disabled by omp, re-export it: Encountered invalidated oauth token for user)") {
		t.Fatalf("skip line does not name the disabled login: %q", reason)
	}
}

// TestUsageRoutingRunsOnLoggedInUnreadableFallback drives a whole run with the
// same shape: Anthropic at 97%, codex logged in but unreadable.
func TestUsageRoutingRunsOnLoggedInUnreadableFallback(t *testing.T) {
	cfg := failCfg(t, "anthropic", "anthropic", "openai-codex")
	cfg.Cascade.UsageThresholdPercent = 95
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: &fakeOMP{text: "HEARTBEAT_OK"}, Git: noopGit{}, Notify: skipNotify{},
		Now:          func() time.Time { return time.Date(2026, 11, 9, 6, 30, 0, 0, time.UTC) },
		PickSelector: func(provider, tier string) string { return provider + "/model" },
		HasLogin:     func(provider string) bool { return provider == "openai-codex" },
		UsageProbe: func(*config.File) auth.UsageSnap {
			return auth.UsageSnap{Known: true, Provider: "anthropic", Percent: 97, ByProvider: map[string]float64{"anthropic": 97}}
		}})
	if err != nil || rec.Provider != "openai-codex" || rec.FallbackReason != reasonUsageUnknown || rec.SkillSuccess == nil || !*rec.SkillSuccess {
		t.Fatalf("rec=%+v err=%v", rec, err)
	}
}
