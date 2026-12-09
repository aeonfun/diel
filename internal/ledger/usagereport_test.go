package ledger

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func usageFixture() []*Record {
	at := func(h int) *time.Time {
		t := time.Date(2026, 10, 6, h, 0, 0, 0, time.UTC)
		return &t
	}
	return []*Record{
		{
			ID: "run_a", Skill: "digest", Provider: "zai", ActualModel: "zai/glm-5.3", CompletedAt: at(23),
			AttemptLog: []Attempt{
				{Provider: "anthropic", Model: "claude-sonnet-5-5", Reason: "timeout", Usage: &Usage{InputTokens: 1000, CacheRead: 3000, OutputTokens: 100, CostUSD: 0.5, Estimated: true}},
				{Provider: "zai", Model: "zai/glm-5.3", Usage: &Usage{InputTokens: 2000, OutputTokens: 200, CostUSD: 0.25}},
			},
			Usage:      Usage{InputTokens: 3000, CacheRead: 3000, OutputTokens: 300, CostUSD: 0.75, Estimated: true},
			ScoreUsage: &Usage{InputTokens: 500, OutputTokens: 50, CostUSD: 0.01, Estimated: true},
			Quota:      &Quota{At: *at(22), Providers: map[string]float64{"anthropic": 30}},
		},
		{
			// A record from before attempts were metered: its whole usage is one part.
			ID: "run_b", Skill: "heartbeat", Provider: "anthropic", ActualModel: "claude-haiku-5-5", CompletedAt: at(10),
			AttemptLog: []Attempt{{Provider: "anthropic", Model: "claude-haiku-5-5"}},
			Usage:      Usage{InputTokens: 100, OutputTokens: 10, CostUSD: 0.002},
			Quota:      &Quota{At: *at(9), Providers: map[string]float64{"anthropic": 25, "openai-codex": 12}},
		},
		// A skip never invoked a model and is left out.
		{ID: "run_c", Skill: "digest", CompletedAt: at(11), Error: "spend cap: today"},
		// Outside the window.
		{ID: "run_d", Skill: "digest", CompletedAt: at(1), AttemptLog: []Attempt{{Provider: "anthropic"}}, Usage: Usage{CostUSD: 9}},
	}
}

// TestUsageReportBySkill: runs fold per skill with tokens, cache hit, cost, the
// estimated share and scorer cost, plus a totals row and the latest
// subscription reading per provider.
func TestUsageReportBySkill(t *testing.T) {
	since := time.Date(2026, 10, 6, 5, 0, 0, 0, time.UTC)
	rep, err := BuildUsageReport(usageFixture(), since, "skill", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rows) != 2 || rep.Rows[0].Key != "digest" || rep.Rows[1].Key != "heartbeat" {
		t.Fatalf("rows = %+v", rep.Rows)
	}
	d := rep.Rows[0]
	if d.Runs != 1 || d.InputTokens != 3000 || d.CacheRead != 3000 || d.OutputTokens != 300 {
		t.Fatalf("digest = %+v", d)
	}
	if !near(d.CacheHitPct, 50) || !near(d.CostUSD, 0.75) || !near(d.EstimatedPct, 0.5*100/0.75) || !near(d.ScorerUSD, 0.01) {
		t.Fatalf("digest figures = %+v", d)
	}
	if rep.Total.Runs != 2 || !near(rep.Total.CostUSD, 0.752) || !near(rep.Total.ScorerUSD, 0.01) {
		t.Fatalf("total = %+v", rep.Total)
	}
	if len(rep.Quota) != 2 || rep.Quota[0].Provider != "anthropic" || rep.Quota[0].Percent != 30 || rep.Quota[0].RunID != "run_a" || rep.Quota[1].Percent != 12 {
		t.Fatalf("quota = %+v", rep.Quota)
	}
	text := rep.Text()
	for _, want := range []string{"SKILL", "digest", "TOTAL", "50%", "$0.7500", "spend (runs + scorer): $0.7620", "anthropic", "30%"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text missing %q:\n%s", want, text)
		}
	}
}

// TestUsageReportByProviderSplitsAttempts: a cascaded run counts under each
// provider it ran on with that attempt's own usage; the scorer cost goes to the
// provider it finished on.
func TestUsageReportByProviderSplitsAttempts(t *testing.T) {
	since := time.Date(2026, 10, 6, 5, 0, 0, 0, time.UTC)
	rep, err := BuildUsageReport(usageFixture(), since, "provider", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]UsageRow{}
	for _, r := range rep.Rows {
		got[r.Key] = r
	}
	if a := got["anthropic"]; a.Runs != 2 || a.InputTokens != 1100 || !near(a.CostUSD, 0.502) || a.ScorerUSD != 0 {
		t.Fatalf("anthropic = %+v", a)
	}
	if z := got["zai"]; z.Runs != 1 || z.InputTokens != 2000 || !near(z.CostUSD, 0.25) || !near(z.ScorerUSD, 0.01) || z.EstimatedPct != 0 {
		t.Fatalf("zai = %+v", z)
	}
	if rep.Total.Runs != 2 {
		t.Fatalf("total runs = %d, want each run once", rep.Total.Runs)
	}
}

// TestUsageReportByDayUsesZone: the day a run lands on is its completion date in
// the given zone, not UTC.
func TestUsageReportByDayUsesZone(t *testing.T) {
	loc := time.FixedZone("UTC+3", 3*3600)
	rep, err := BuildUsageReport(usageFixture(), time.Date(2026, 10, 6, 5, 0, 0, 0, time.UTC), "day", loc)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rows) != 2 || rep.Rows[0].Key != "2026-10-06" || rep.Rows[1].Key != "2026-10-07" {
		t.Fatalf("rows = %+v", rep.Rows)
	}
	if _, err := BuildUsageReport(nil, time.Time{}, "week", nil); err == nil {
		t.Fatal("an unknown grouping must be refused")
	}
}

// TestSpendSinceCountsScorer: the daily cap sees the scorer's cost too.
func TestSpendSinceCountsScorer(t *testing.T) {
	recs := usageFixture()
	got := SpendSince(recs, time.Date(2026, 10, 6, 5, 0, 0, 0, time.UTC), CostList)
	if !near(got, 0.75+0.01+0.002) {
		t.Fatalf("SpendSince = %v, want 0.762", got)
	}
}

// TestQuotaPeak: the peak is the highest provider; a nil quota has none.
func TestQuotaPeak(t *testing.T) {
	p, pct, ok := (&Quota{Providers: map[string]float64{"anthropic": 25, "openai-codex": 40}}).Peak()
	if !ok || p != "openai-codex" || pct != 40 {
		t.Fatalf("peak = %s %v %v", p, pct, ok)
	}
	if _, _, ok := (*Quota)(nil).Peak(); ok {
		t.Fatal("nil quota has no peak")
	}
}

// TestTraceReportShowsTurns: a report trace lists the per-turn breakdown kept
// in the run dir, and the run line carries tokens and scorer cost.
func TestTraceReportShowsTurns(t *testing.T) {
	ws := t.TempDir()
	rec := usageFixture()[0]
	dir := filepath.Join(ws, ".aeon", rec.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	turns := `[{"attempt":1,"n":1,"model":"claude-sonnet-5-5","ttft_ms":1650,"duration_ms":4001,"in":1000,"out":100,"cache_read":3000,"cost_usd":0.5,"cost_estimated":true,"tools":["bash","bash","read"]},{"attempt":2,"n":1,"in":2000,"out":200,"cost_usd":0.25}]`
	if err := os.WriteFile(filepath.Join(dir, "turns.json"), []byte(turns), 0o644); err != nil {
		t.Fatal(err)
	}
	out := Format(&TraceNode{Record: rec}, rec.ID, true, ws)
	for _, want := range []string{
		"tokens=6.0k/300(cache 50%)",
		"scorer=$0.0100(est)",
		"turns:",
		"attempt 1 turn 1: ctx 4.0k (in 1.0k, cache 3.0k/0) out 100 $0.5000(est) ttft 1.6s gen 4.0s tools=bash*2,read model=claude-sonnet-5-5",
		"attempt 2 turn 1: ctx 2.0k (in 2.0k, cache 0/0) out 200 $0.2500",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("trace missing %q:\n%s", want, out)
		}
	}
	if brief := Format(&TraceNode{Record: rec}, rec.ID, false, ws); strings.Contains(brief, "turns:") {
		t.Fatalf("a brief trace must not list turns:\n%s", brief)
	}
}

// A subscription run's cost is list price nobody is billed: its row says so in
// SUB, rather than reading as an exact, billed cost with EST 0%.
func TestUsageReportMarksSubscriptionCost(t *testing.T) {
	at := time.Date(2026, 10, 6, 6, 0, 0, 0, time.UTC)
	recs := []*Record{
		{ID: "s", Skill: "a", Provider: "anthropic", CompletedAt: &at, Usage: Usage{InputTokens: 10, CostUSD: 0.05},
			AttemptLog: []Attempt{{Provider: "anthropic", Billing: BillingSubscription, Usage: &Usage{InputTokens: 10, CostUSD: 0.05}}}},
		{ID: "k", Skill: "b", Provider: "openrouter", CompletedAt: &at, Usage: Usage{InputTokens: 10, CostUSD: 0.01},
			AttemptLog: []Attempt{{Provider: "openrouter", Usage: &Usage{InputTokens: 10, CostUSD: 0.01}}}},
	}
	rep, err := BuildUsageReport(recs, at.Add(-time.Hour), "provider", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]UsageRow{}
	for _, r := range rep.Rows {
		got[r.Key] = r
	}
	if a := got["anthropic"]; a.SubscriptionPct != 100 || !near(a.SubscriptionUSD, 0.05) {
		t.Fatalf("anthropic = %+v", a)
	}
	if o := got["openrouter"]; o.SubscriptionPct != 0 {
		t.Fatalf("openrouter = %+v", o)
	}
	if txt := rep.Text(); !strings.Contains(txt, " SUB ") || !strings.Contains(txt, "100%") {
		t.Fatalf("text:\n%s", txt)
	}
}
