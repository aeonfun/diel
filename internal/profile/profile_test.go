package profile

import (
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

func rec(id, skill string, r *ledger.Reaction, a *ledger.Approval) *ledger.Record {
	return &ledger.Record{ID: id, Skill: skill, Reaction: r, Approval: a}
}

func TestSummarizeTallies(t *testing.T) {
	base := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	recs := []*ledger.Record{
		rec("r1", "digest", &ledger.Reaction{Rank: "up", At: base}, nil),
		rec("r2", "digest", &ledger.Reaction{Rank: "up", At: base.Add(time.Hour)}, nil),
		rec("r3", "digest", &ledger.Reaction{Rank: "down", At: base.Add(2 * time.Hour)}, nil),
		rec("r4", "evolve", nil, &ledger.Approval{State: ledger.ApprovalApproved, At: base.Add(3 * time.Hour)}),
		rec("r5", "evolve", nil, &ledger.Approval{State: ledger.ApprovalRejected, At: base.Add(4 * time.Hour)}),
		// Pending approval is not a decision: it must not count.
		rec("r6", "evolve", nil, &ledger.Approval{State: ledger.ApprovalPending, At: base.Add(5 * time.Hour)}),
		rec("r7", "quiet", nil, nil),
	}
	s := Summarize(recs, 10)
	if s.TotalUp != 2 || s.TotalDown != 1 || s.TotalApproved != 1 || s.TotalRejected != 1 {
		t.Fatalf("totals wrong: %+v", s)
	}
	// digest has 3 signals, evolve 2 -> digest first.
	if len(s.Skills) != 2 || s.Skills[0].Skill != "digest" {
		t.Fatalf("skill order wrong: %+v", s.Skills)
	}
	if s.Skills[0].Up != 2 || s.Skills[0].Down != 1 {
		t.Fatalf("digest tally wrong: %+v", s.Skills[0])
	}
	// Recent newest-first; the pending approval (r6) contributes no signal.
	if len(s.Recent) != 5 {
		t.Fatalf("expected 5 recent signals, got %d", len(s.Recent))
	}
	if s.Recent[0].RunID != "r5" {
		t.Fatalf("recent should be newest-first, got %s", s.Recent[0].RunID)
	}
}

func TestSummarizeRecentLimit(t *testing.T) {
	base := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	var recs []*ledger.Record
	for i := 0; i < 30; i++ {
		recs = append(recs, rec("r", "s", &ledger.Reaction{Rank: "up", At: base.Add(time.Duration(i) * time.Hour)}, nil))
	}
	s := Summarize(recs, 5)
	if len(s.Recent) != 5 {
		t.Fatalf("limit not applied: %d", len(s.Recent))
	}
}

func TestSummaryTextEmpty(t *testing.T) {
	s := Summarize(nil, 10)
	txt := s.Text()
	if !strings.Contains(txt, "no reactions or approvals recorded yet") {
		t.Fatalf("empty text wrong: %q", txt)
	}
}
