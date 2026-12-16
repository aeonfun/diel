package ledger

import "testing"

// A nested run's spend is already in the parent's Usage; what an API key paid
// for it is its own BilledUSD, so a nested run on a subscription login adds to
// the list-price total but not to the billed one, and one on an API key adds
// to both.
func TestNestedRunsCountTowardTheParentsCost(t *testing.T) {
	own := Usage{CostUSD: 0.5}
	rec := &Record{
		Usage:      Usage{CostUSD: 0.5 + 2 + 1},
		AttemptLog: []Attempt{{Provider: "openrouter", Usage: &own, Billing: BillingAPIKey}},
		NestedRuns: []NestedRun{
			{RunID: "run_sub", Usage: Usage{CostUSD: 2}},
			{RunID: "run_key", Usage: Usage{CostUSD: 1}, BilledUSD: 1},
		},
	}
	if got := rec.TotalCostUSD(); got != 3.5 {
		t.Fatalf("total = %v, want 3.5", got)
	}
	if got := rec.BilledCostUSD(); got != 1.5 {
		t.Fatalf("billed = %v, want 1.5 (own 0.5 + the API-key nested run's 1)", got)
	}
	if got := rec.CapCostUSD(CostList); got != 3.5 {
		t.Fatalf("list cap cost = %v, want 3.5", got)
	}
	if got := SpendSince([]*Record{withDone(rec)}, rec.CreatedAt, ""); got != 1.5 {
		t.Fatalf("spend = %v, want 1.5", got)
	}
}

// The footer's "list price (subscription)" holds only when nothing the run
// started was billed either.
func TestOnSubscriptionCoversNestedRuns(t *testing.T) {
	own := Usage{CostUSD: 0.2}
	rec := &Record{
		Usage:      Usage{CostUSD: 1.2},
		AttemptLog: []Attempt{{Usage: &own, Billing: BillingSubscription}},
		NestedRuns: []NestedRun{{RunID: "run_sub", Usage: Usage{CostUSD: 1}}},
	}
	if !rec.OnSubscription() || rec.BilledCostUSD() != 0 {
		t.Fatalf("all on subscription: on=%v billed=%v", rec.OnSubscription(), rec.BilledCostUSD())
	}
	rec.NestedRuns[0].BilledUSD = 1
	if rec.OnSubscription() || rec.BilledCostUSD() != 1 {
		t.Fatalf("a billed nested run: on=%v billed=%v", rec.OnSubscription(), rec.BilledCostUSD())
	}
	// A billed figure above the nested run's cost is not believed.
	rec.NestedRuns[0].BilledUSD = 50
	if got := rec.BilledCostUSD(); got != 1 {
		t.Fatalf("billed = %v, want it capped at the nested run's cost", got)
	}
}

func withDone(r *Record) *Record {
	done := r.CreatedAt
	r.CompletedAt = &done
	return r
}
