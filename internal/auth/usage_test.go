package auth

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
)

func TestParsePeakUsage(t *testing.T) {
	raw := []byte(`{
  "reports": [{
    "provider": "openai-codex",
    "limits": [
      {"amount": {"usedFraction": 0.2, "used": 20, "limit": 100}},
      {"amount": {"usedFraction": 0.09, "used": 9, "limit": 100}}
    ]
  }]
}`)
	snap := parsePeakUsageSince(raw, time.Time{})
	if !snap.Known || snap.Provider != "openai-codex" || snap.Percent < 19 || snap.Percent > 21 {
		t.Fatalf("%+v", snap)
	}
}

// TestParsePeakUsageByProvider: each provider keeps its own peak, and the
// overall peak is the highest of them.
func TestParsePeakUsageByProvider(t *testing.T) {
	raw := []byte(`{"reports":[
  {"provider":"anthropic","limits":[{"amount":{"usedFraction":0.41}},{"amount":{"usedFraction":0.12}}]},
  {"provider":"openai-codex","limits":[{"amount":{"used":7,"limit":100}}]}
]}`)
	snap := parsePeakUsageSince(raw, time.Time{})
	if !snap.Known || snap.Provider != "anthropic" || snap.Percent < 40.9 || snap.Percent > 41.1 {
		t.Fatalf("peak %+v", snap)
	}
	if len(snap.ByProvider) != 2 || snap.ByProvider["anthropic"] < 40.9 || math.Abs(snap.ByProvider["openai-codex"]-7) > 1e-9 {
		t.Fatalf("by provider %+v", snap.ByProvider)
	}
}

// TestParsePeakUsageNeedsAReading: a limit entry with no usedFraction and no
// positive limit carries no reading, so it must not make usage "known" at 0%
// (which would skip the conservative unknown-usage gate). A used/limit pair and
// an explicit fraction still count.
func TestParsePeakUsageNeedsAReading(t *testing.T) {
	for name, raw := range map[string]string{
		"empty amount":  `{"reports":[{"provider":"p","limits":[{"amount":{}}]}]}`,
		"zero limit":    `{"reports":[{"provider":"p","limits":[{"amount":{"used":50,"limit":0}}]}]}`,
		"used only":     `{"reports":[{"provider":"p","limits":[{"amount":{"used":50}}]}]}`,
		"no limits":     `{"reports":[{"provider":"p","limits":[]}]}`,
		"missing limit": `{"reports":[{"provider":"p","limits":[{}]}]}`,
	} {
		if snap := parsePeakUsageSince([]byte(raw), time.Time{}); snap.Known {
			t.Fatalf("%s: an entry without a reading must leave usage unknown, got %+v", name, snap)
		}
	}
	sub := config.Subscription{Provider: "anthropic", UsageTargetPercent: 80, ReservePercent: 10}
	if !OverTarget(parsePeakUsageSince([]byte(`{"reports":[{"provider":"p","limits":[{"amount":{"limit":0}}]}]}`), time.Time{}), sub, time.Now()) {
		t.Fatal("an unreadable usage report must gate a configured subscription")
	}
	// A readable entry wins over an unreadable one beside it.
	snap := parsePeakUsageSince([]byte(`{"reports":[{"provider":"p","limits":[{"amount":{}},{"amount":{"used":30,"limit":100}}]}]}`), time.Time{})
	if !snap.Known || snap.Percent != 30 {
		t.Fatalf("used/limit reading lost: %+v", snap)
	}
	// An explicit zero fraction is a real reading: nothing used yet.
	snap = parsePeakUsageSince([]byte(`{"reports":[{"provider":"p","limits":[{"amount":{"usedFraction":0}}]}]}`), time.Time{})
	if !snap.Known || snap.Percent != 0 {
		t.Fatalf("explicit zero fraction should be known 0%%: %+v", snap)
	}
}

func TestOverTarget(t *testing.T) {
	sub := config.Subscription{UsageTargetPercent: 80, ReservePercent: 10}
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	// Unknown usage against a configured subscription is conservative: gate it
	// rather than assume unlimited headroom (spec section 4).
	if !OverTarget(UsageSnap{Known: false, Percent: 0}, sub, now) {
		t.Fatal("unknown usage with a configured cap must gate conservatively")
	}
	// No subscription cap (pay-as-you-go) has nothing to respect, so it runs.
	if OverTarget(UsageSnap{Known: false, Percent: 0}, config.Subscription{}, now) {
		t.Fatal("unknown usage with no subscription must not gate")
	}
	// The operator can opt into spending on unverified usage.
	if OverTarget(UsageSnap{Known: false, Percent: 0}, config.Subscription{UsageTargetPercent: 80, AllowUnknownUsage: true}, now) {
		t.Fatal("allow_unknown_usage should let unknown usage run")
	}
	if OverTarget(UsageSnap{Known: true, Percent: 20}, sub, now) {
		t.Fatal("20% should run")
	}
	if !OverTarget(UsageSnap{Known: true, Percent: 85}, sub, now) {
		t.Fatal("85% over 80 target")
	}
	if !OverTarget(UsageSnap{Known: true, Percent: 92}, sub, now) {
		t.Fatal("8% remaining under 10 reserve")
	}
	near := config.Subscription{UsageTargetPercent: 80, ReservePercent: 10, RenewalDate: "2026-06-02"}
	// Near renewal, unused allowance would expire, so work may spend PAST the
	// usage target (85% > 80% would normally gate).
	if OverTarget(UsageSnap{Known: true, Percent: 85}, near, now) {
		t.Fatal("near renewal should spend leftover allowance past the target")
	}
	// ...but it must still respect the reserve: at 95% only 5% remains, under the
	// 10% reserve, so gate it. (Regression: this used to return false and spend
	// the plan into the reserve.)
	if !OverTarget(UsageSnap{Known: true, Percent: 95}, near, now) {
		t.Fatal("near renewal must still respect the reserve")
	}
}

// TestUsageSnapFor: For narrows a reading to one provider, keeps a reading
// with no breakdown (and "auto") as the overall peak, and is unknown for a
// provider the breakdown has no entry for.
func TestUsageSnapFor(t *testing.T) {
	snap := UsageSnap{Known: true, Provider: "anthropic", Percent: 87, ByProvider: map[string]float64{"openai-codex": 2, "anthropic": 87}}
	if got := snap.For("openai-codex"); !got.Known || got.Percent != 2 || got.Provider != "openai-codex" {
		t.Fatalf("codex: %+v", got)
	}
	if got := snap.For("auto"); got.Percent != 87 || got.Provider != "anthropic" {
		t.Fatalf("auto: %+v", got)
	}
	if got := snap.For("openrouter"); got.Known {
		t.Fatalf("a provider with no reading must be unknown: %+v", got)
	}
	plain := UsageSnap{Known: true, Percent: 40}
	if got := plain.For("anthropic"); !got.Known || got.Percent != 40 {
		t.Fatalf("no breakdown: %+v", got)
	}
}

func TestUsageRoutingRejectsStaleReadings(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	for _, c := range []struct {
		name  string
		stamp int64
		known bool
	}{
		{"fresh", now.UnixMilli(), true},
		{"old", now.Add(-time.Hour).UnixMilli(), false},
		{"no timestamp", 0, false},
	} {
		raw := []byte(fmt.Sprintf(`{"reports":[{"provider":"openai-codex","fetchedAt":%d,"limits":[{"amount":{"usedFraction":0.12}}]}]}`, c.stamp))
		if got := parsePeakUsageSince(raw, now); got.Known != c.known {
			t.Fatalf("%s: known=%v want=%v", c.name, got.Known, c.known)
		}
	}
}

func TestHasLogin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("OPENAI_CODEX_OAUTH_TOKEN", "")
	cfg := &config.File{}
	if HasLogin(cfg, "openai-codex") || HasLogin(cfg, "auto") || HasLogin(cfg, "") {
		t.Fatal("no env key and no vault must not count as a login")
	}
	t.Setenv("OPENAI_CODEX_OAUTH_TOKEN", "durable-test")
	if !HasLogin(cfg, "codex") {
		t.Fatal("durable codex token should count as a login")
	}
}
