package ledger

import (
	"testing"
	"time"
)

// TestRuntimeSkipIsPolicySkip: a run the runtime gate refused (a skill pinned to
// the other executor) is counted but never opens the circuit, since the skill
// did nothing wrong.
func TestRuntimeSkipIsPolicySkip(t *testing.T) {
	for _, msg := range []string{"runtime: skill is local-only", "runtime: skill is actions-only"} {
		if !IsPolicySkip(msg) {
			t.Fatalf("IsPolicySkip(%q) = false", msg)
		}
	}
	s := New(t.TempDir())
	base := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	no := false
	for i, msg := range []string{"boom", "runtime: skill is actions-only", "runtime: skill is actions-only"} {
		at := base.Add(time.Duration(i) * time.Minute)
		rec := &Record{ID: "run_" + string(rune('a'+i)), Skill: "x", Status: StatusCompleted, Error: msg, SkillSuccess: &no, CreatedAt: at, UpdatedAt: at, CompletedAt: &at}
		if err := s.TouchCron("x", rec); err != nil {
			t.Fatal(err)
		}
	}
	cron, err := s.LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	e := cron["x"]
	if e.TotalRuns != 3 || e.TotalFailures != 1 || e.ConsecutiveFails != 1 {
		t.Fatalf("runtime skips counted as failures: %+v", e)
	}
}
