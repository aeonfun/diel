package ledger

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

// Only unattended runs move a skill's failure streak. A run started by hand
// counts in the totals; its failure leaves the streak alone and its success
// still ends it.
func TestManualRunsDoNotMoveTheCircuit(t *testing.T) {
	base := time.Date(2026, 10, 9, 8, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name  string
		kinds []string // each run's trigger kind; "+" before it marks a success
		fails int
		total int
	}{
		{"scheduled failures", []string{"schedule", "schedule", "schedule"}, 3, 3},
		{"manual failures", []string{"manual", "manual", "manual"}, 0, 3},
		{"resume failures", []string{"resume", "resume"}, 0, 2},
		{"mixed", []string{"schedule", "manual", "event", "delegate", "manual"}, 3, 5},
		{"older record without a kind", []string{"", ""}, 2, 2},
		{"manual success ends a streak", []string{"schedule", "schedule", "+manual"}, 0, 2},
		{"heartbeat", []string{"heartbeat", "reactive"}, 2, 2},
	} {
		var e CronEntry
		for i, k := range c.kinds {
			ok := len(k) > 0 && k[0] == '+'
			if ok {
				k = k[1:]
			}
			at := base.Add(time.Duration(i) * time.Minute)
			r := &Record{ID: "run_" + string(rune('a'+i)), Skill: "s", TriggerKind: k, Status: StatusCompleted, SkillSuccess: Bool(ok), CreatedAt: at, CompletedAt: &at}
			e = applyCronEntry(e, r)
		}
		if e.ConsecutiveFails != c.fails || e.TotalFailures != c.total || e.TotalRuns != len(c.kinds) {
			t.Errorf("%s: fails=%d total failures=%d runs=%d, want %d %d %d", c.name, e.ConsecutiveFails, e.TotalFailures, e.TotalRuns, c.fails, c.total, len(c.kinds))
		}
	}
	at := base
	lost := &Record{ID: "run_lost", Skill: "s", TriggerKind: "manual", Status: StatusLost, CreatedAt: at, CompletedAt: &at}
	if e := applyCronEntry(CronEntry{}, lost); e.ConsecutiveFails != 0 || e.TotalFailures != 1 || e.LastFailed != nil {
		t.Fatalf("a lost hand run moved the circuit: %+v", e)
	}
}

// A circuit reset ends the streak live, and a rebuild from the ledger replays
// it at its own time: runs before it are cleared, runs after it count again.
func TestCircuitResetSurvivesRebuild(t *testing.T) {
	s := New(t.TempDir())
	live := cronLife{t: t, s: s}
	base := time.Date(2020, 1, 2, 8, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }
	no := false
	fail := func(id string, m int) {
		r := &Record{ID: id, Skill: "alpha", TriggerKind: "schedule", CreatedAt: at(m)}
		live.touch(r, StatusDispatched, at(m))
		r.SkillSuccess = &no
		live.touch(r, StatusCompleted, at(m+1))
	}
	fail("run_a1", 0)
	fail("run_a2", 10)
	fail("run_a3", 20)
	// A run of another skill in flight across the reset is untouched by it.
	b := &Record{ID: "run_b1", Skill: "beta", TriggerKind: "schedule", CreatedAt: at(25)}
	live.touch(b, StatusDispatched, at(25))
	if _, err := s.ResetCircuit("alpha", at(30)); err != nil {
		t.Fatal(err)
	}
	cron, _ := s.LoadCron()
	if e := cron["alpha"]; e.ConsecutiveFails != 0 || e.TotalFailures != 3 {
		t.Fatalf("live reset: %+v", e)
	}
	fail("run_a4", 40)
	b.SkillSuccess = &no
	live.touch(b, StatusCompleted, at(45))

	liveState, err := s.LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RebuildCron(); err != nil {
		t.Fatal(err)
	}
	rebuilt, err := s.LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	lj, _ := json.Marshal(liveState)
	rj, _ := json.Marshal(rebuilt)
	if string(lj) != string(rj) {
		t.Fatalf("rebuild differs from live\nlive:    %s\nrebuilt: %s", lj, rj)
	}
	if a := rebuilt["alpha"]; a.ConsecutiveFails != 1 || a.TotalFailures != 4 {
		t.Fatalf("alpha after the reset and one more failure: %+v", a)
	}
	if b := rebuilt["beta"]; b.ConsecutiveFails != 1 {
		t.Fatalf("beta: %+v", b)
	}

	// Without the marker the rebuild would bring the streak back.
	if err := os.RemoveAll(s.ResetsDir()); err != nil {
		t.Fatal(err)
	}
	if err := s.RebuildCron(); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.LoadCron(); again["alpha"].ConsecutiveFails != 4 {
		t.Fatalf("without the marker: %+v", again["alpha"])
	}
	// The marker dir is never read as a run.
	if _, bad, err := s.ListWithErrors(); err != nil || len(bad) != 0 {
		t.Fatalf("list: %v %v", bad, err)
	}
}

// What a daily cap counts: billed (the default) leaves out attempts and
// scoring on a subscription login; list counts everything.
func TestBilledCost(t *testing.T) {
	u := func(c float64) *Usage { return &Usage{CostUSD: c} }
	for _, c := range []struct {
		name         string
		rec          Record
		billed, list float64
	}{
		{"older record", Record{Usage: Usage{CostUSD: 2}}, 2, 2},
		{"subscription", Record{Usage: Usage{CostUSD: 18.54}, AttemptLog: []Attempt{{Billing: BillingSubscription, Usage: u(18.54)}}}, 0, 18.54},
		{"api key", Record{Usage: Usage{CostUSD: 3}, AttemptLog: []Attempt{{Billing: BillingAPIKey, Usage: u(3)}}}, 3, 3},
		{"unknown billing", Record{Usage: Usage{CostUSD: 3}, AttemptLog: []Attempt{{Usage: u(3)}}}, 3, 3},
		{"cascade from a subscription to a key", Record{Usage: Usage{CostUSD: 5}, AttemptLog: []Attempt{{Billing: BillingSubscription, Usage: u(4)}, {Billing: BillingAPIKey, Usage: u(1)}}}, 1, 5},
		{"unmetered subscription", Record{Usage: Usage{CostUSD: 0.5}, AttemptLog: []Attempt{{Billing: BillingSubscription}}}, 0, 0.5},
		{"scorer on a key", Record{Usage: Usage{CostUSD: 2}, AttemptLog: []Attempt{{Billing: BillingSubscription, Usage: u(2)}}, ScoreUsage: u(0.25), ScoreBilling: BillingAPIKey}, 0.25, 2.25},
		{"scorer on a subscription", Record{Usage: Usage{CostUSD: 2}, AttemptLog: []Attempt{{Billing: BillingAPIKey, Usage: u(2)}}, ScoreUsage: u(0.25), ScoreBilling: BillingSubscription}, 2, 2.25},
	} {
		if got := c.rec.CapCostUSD(CostBilled); got != c.billed {
			t.Errorf("%s: billed %v, want %v", c.name, got, c.billed)
		}
		if got := c.rec.CapCostUSD(""); got != c.billed {
			t.Errorf("%s: default %v, want billed %v", c.name, got, c.billed)
		}
		if got := c.rec.CapCostUSD(CostList); got != c.list {
			t.Errorf("%s: list %v, want %v", c.name, got, c.list)
		}
	}
	done := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	recs := []*Record{
		{CompletedAt: &done, Usage: Usage{CostUSD: 18.54}, AttemptLog: []Attempt{{Billing: BillingSubscription, Usage: u(18.54)}}},
		{CompletedAt: &done, Usage: Usage{CostUSD: 1}, AttemptLog: []Attempt{{Billing: BillingAPIKey, Usage: u(1)}}},
	}
	if got := SpendSince(recs, done.Add(-time.Hour), CostBilled); got != 1 {
		t.Fatalf("billed spend %v, want 1", got)
	}
	if got := SpendSince(recs, done.Add(-time.Hour), CostList); got != 19.54 {
		t.Fatalf("list spend %v, want 19.54", got)
	}
}
