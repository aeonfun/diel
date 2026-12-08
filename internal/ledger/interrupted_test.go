package ledger

import (
	"testing"
	"time"
)

// An interrupted run (SIGTERM from a restart, a cancelled job) is counted but is
// not the skill's failure, live and on rebuild; a genuine failure still is.
func TestInterruptedRunDoesNotMoveCircuit(t *testing.T) {
	const interrupted = InterruptedPrefix + " run stopped before it finished"
	if !IsPolicySkip(interrupted) {
		t.Errorf("IsPolicySkip(%q) = false", interrupted)
	}
	s := New(t.TempDir())
	base := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	no := false
	for i, msg := range []string{"boom", interrupted, interrupted, interrupted} {
		at := base.Add(time.Duration(i) * time.Minute)
		rec := &Record{ID: "run_" + string(rune('a'+i)), Skill: "x", Status: StatusCompleted, TriggerKind: "schedule", Error: msg, SkillSuccess: &no, CreatedAt: at, UpdatedAt: at, CompletedAt: &at}
		if err := s.Save(rec); err != nil {
			t.Fatal(err)
		}
		if err := s.TouchCron("x", rec); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when string) {
		t.Helper()
		cron, err := s.LoadCron()
		if err != nil {
			t.Fatal(err)
		}
		e := cron["x"]
		if e.TotalRuns != 4 || e.TotalFailures != 1 || e.ConsecutiveFails != 1 {
			t.Fatalf("%s: interrupted runs moved the circuit: %+v", when, e)
		}
	}
	check("live")
	if err := s.RebuildCron(); err != nil {
		t.Fatal(err)
	}
	check("rebuilt")
}
