package ledger

import (
	"testing"
	"time"
)

// A policy skip (spend cap, usage gate) records its dispatch stamp so a
// run_latest_only skill counts the slot as used (#539). An interrupted run does
// not: it should retry. The rebuild replays the same reducer, so it keeps it.
func TestPolicySkipRecordsSlot(t *testing.T) {
	no := false
	at := time.Date(2026, 10, 1, 12, 5, 0, 0, time.UTC)
	done := at.Add(time.Minute)
	skip := &Record{ID: "run_a", Skill: "x", TriggerKind: "schedule", Status: StatusCompleted, Error: "spend cap: daily limit reached", SkillSuccess: &no, CreatedAt: at, UpdatedAt: done, CompletedAt: &done}
	e := applyCronEntry(CronEntry{}, skip)
	if e.LastPolicySkip == nil || !e.LastPolicySkip.Equal(at) {
		t.Fatalf("spend cap skip: LastPolicySkip = %v, want %s", e.LastPolicySkip, at)
	}
	if e.LastSuccess != nil || e.ConsecutiveFails != 0 {
		t.Fatalf("spend cap skip moved success or circuit: %+v", e)
	}
	interrupted := &Record{ID: "run_b", Skill: "x", TriggerKind: "schedule", Status: StatusCompleted, Error: InterruptedPrefix + " run stopped", SkillSuccess: &no, CreatedAt: at, UpdatedAt: done, CompletedAt: &done}
	if e := applyCronEntry(CronEntry{}, interrupted); e.LastPolicySkip != nil {
		t.Fatalf("interrupted run set LastPolicySkip = %s", e.LastPolicySkip)
	}

	s := New(t.TempDir())
	if err := s.Save(skip); err != nil {
		t.Fatal(err)
	}
	if err := s.RebuildCron(); err != nil {
		t.Fatal(err)
	}
	cron, err := s.LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	if got := cron["x"].LastPolicySkip; got == nil || !got.Equal(at) {
		t.Fatalf("rebuilt LastPolicySkip = %v, want %s", got, at)
	}
}
