package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// saveUsageRun writes one completed, metered run (two cascade attempts, a
// scorer charge and a quota reading) into the workspace ledger.
func saveUsageRun(t *testing.T, m model) *ledger.Record {
	t.Helper()
	done := time.Now().UTC().Add(-time.Hour)
	rec := &ledger.Record{
		ID: "run_20261007T120000Z_digest_abcdef", Skill: "digest", Status: ledger.StatusCompleted, Provider: "zai",
		ActualModel: "zai/glm-5.3", CreatedAt: done.Add(-time.Minute), CompletedAt: &done,
		AttemptLog: []ledger.Attempt{
			{Provider: "anthropic", Model: "claude-sonnet-5-5", Reason: "timeout", Usage: &ledger.Usage{InputTokens: 1200, OutputTokens: 300, CostUSD: 0.5, Estimated: true}},
			{Provider: "zai", Model: "zai/glm-5.3", Usage: &ledger.Usage{InputTokens: 2000, CacheRead: 6000, OutputTokens: 100, CostUSD: 0.25}},
		},
		Usage:      ledger.Usage{InputTokens: 3200, CacheRead: 6000, OutputTokens: 400, CostUSD: 0.75, Estimated: true, PricedAs: "claude-sonnet-5-5"},
		ScoreUsage: &ledger.Usage{InputTokens: 500, OutputTokens: 40, CostUSD: 0.01, Estimated: true},
		Quota:      &ledger.Quota{At: done.Add(-time.Minute), Providers: map[string]float64{"anthropic": 41}},
	}
	if err := ledger.New(m.cfg.WorkspaceDir).Save(rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// TestUsageOverlay: /usage opens the 7-day usage summary, grouped by skill
// unless a grouping is named; --since moves the window; an unknown grouping or
// window is an error line before any overlay opens.
func TestUsageOverlay(t *testing.T) {
	m := newReactModel(t)
	saveUsageRun(t, m)
	tm, _ := m.execSlash("/usage")
	m = tm.(model)
	if m.activeOverlay != overlayUsage || m.overlayArg != "skill 7d" {
		t.Fatalf("/usage should open the usage overlay by skill, got %v %q", m.activeOverlay, m.overlayArg)
	}
	out := m.overlayLoader(overlayUsage, m.overlayArg)()
	for _, want := range []string{"by skill", "digest", "TOTAL", "$0.7500", "$0.0100", "anthropic", "41%"} {
		if !strings.Contains(out, want) {
			t.Fatalf("usage overlay missing %q:\n%s", want, out)
		}
	}
	tm, _ = m.execSlash("/usage provider")
	m = tm.(model)
	if out := m.overlayLoader(overlayUsage, m.overlayArg)(); !strings.Contains(out, "zai") || !strings.Contains(out, "by provider") {
		t.Fatalf("usage by provider:\n%s", out)
	}
	if out := loadUsage(m.cfg, "week", "7d"); !strings.Contains(out, "unknown grouping") {
		t.Fatalf("bad grouping should say so:\n%s", out)
	}
	tm, _ = m.execSlash("/usage model --since 30m")
	m = tm.(model)
	if m.overlayArg != "model 30m" {
		t.Fatalf("--since should ride in the overlay arg, got %q", m.overlayArg)
	}
	if out := m.overlayLoader(overlayUsage, m.overlayArg)(); strings.Contains(out, "digest") {
		t.Fatalf("a 30m window should leave out the run an hour ago:\n%s", out)
	}
	for _, line := range []string{"/usage digest", "/usage --since 0d", "/usage --since"} {
		m.activeOverlay = overlayNone
		tm, _ = m.execSlash(line)
		got := tm.(model)
		if got.activeOverlay != overlayNone || !got.statusErr || !strings.Contains(got.status, "usage: /usage") {
			t.Fatalf("%s should be an error line, not an overlay: overlay=%v status=%q", line, got.activeOverlay, got.status)
		}
	}
}

// TestRunDetailShowsUsage: the run detail carries each attempt's usage, the
// cache hit, the scorer's cost and the subscription reading.
func TestRunDetailShowsUsage(t *testing.T) {
	m := newReactModel(t)
	rec := saveUsageRun(t, m)
	out := loadRunDetail(m.cfg, rec.ID)
	for _, want := range []string{
		"1.2k in / 300 out, $0.5000 (est)",
		"2.0k in / 100 out, cache 6.0k/0, $0.2500",
		"65%",
		"$0.7500 (est)",
		"claude-sonnet-5-5",
		"500 in / 40 out, $0.0100 (est)",
		"anthropic 41%",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("run detail missing %q:\n%s", want, out)
		}
	}
}
