package rise

import (
	"testing"
	"time"
)

func TestClampAndTotal(t *testing.T) {
	s := Score{Reach: 30, Impact: -5, StrategicFit: 25, Ease: 10}
	c := s.Clamp()
	if c.Reach != Max || c.Impact != 0 || c.StrategicFit != 25 || c.Ease != 10 {
		t.Fatalf("clamp wrong: %+v", c)
	}
	if got := s.Total(); got != Max+0+25+10 {
		t.Fatalf("total = %d", got)
	}
}

func TestImpactPointsRounding(t *testing.T) {
	// round(impact/2.5): 0->0, 1->0, 2->1, 12->5, 13->5, 25->10.
	cases := map[int]int{0: 0, 1: 0, 2: 1, 3: 1, 12: 5, 13: 5, 24: 10, 25: 10}
	for in, want := range cases {
		if got := (Score{Impact: in}).ImpactPoints(); got != want {
			t.Errorf("ImpactPoints(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestRankTiebreak(t *testing.T) {
	base := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	in := []Candidate{
		{ID: "low-impact-high-total", Score: Score{Reach: 25, Impact: 10, StrategicFit: 25, Ease: 25}, CreatedAt: base},
		{ID: "high-impact", Score: Score{Reach: 1, Impact: 24, StrategicFit: 1, Ease: 1}, CreatedAt: base},
		{ID: "tie-a-older", Score: Score{Impact: 12}, CreatedAt: base},
		{ID: "tie-b-newer", Score: Score{Impact: 12}, CreatedAt: base.Add(time.Hour)},
	}
	got := Rank(in)
	// Impact points: high-impact=10, low-impact-high-total=4, ties=5,5.
	if got[0].ID != "high-impact" {
		t.Fatalf("highest impact should lead, got %s", got[0].ID)
	}
	// The two impact-5 ties come next, newer first.
	if got[1].ID != "tie-b-newer" || got[2].ID != "tie-a-older" {
		t.Fatalf("recency tiebreak wrong: %s then %s", got[1].ID, got[2].ID)
	}
	if got[3].ID != "low-impact-high-total" {
		t.Fatalf("lowest impact should trail despite high total, got %s", got[3].ID)
	}
	// Rank must not mutate the input order.
	if in[0].ID != "low-impact-high-total" {
		t.Fatal("Rank mutated its input")
	}
}

func TestTop(t *testing.T) {
	in := []Candidate{
		{ID: "a", Score: Score{Impact: 20}},
		{ID: "b", Score: Score{Impact: 10}},
		{ID: "c", Score: Score{Impact: 5}},
	}
	if got := Top(in, 2); len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("Top(2) = %+v", got)
	}
	if got := Top(in, 0); len(got) != 3 {
		t.Fatalf("Top(0) should return all, got %d", len(got))
	}
}
