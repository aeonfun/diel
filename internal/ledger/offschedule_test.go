package ledger

import (
	"reflect"
	"testing"
	"time"
)

// offScheduleKinds are the triggers that run off the schedule and attempt no
// slot: an event, a run by hand, a resume and a delegated child.
var offScheduleKinds = []string{"event", "manual", "resume", "delegate"}

// scheduledBase is the cron entry of a skill whose 08:00 scheduled run
// succeeded: the anchors a later off-schedule refusal must leave alone.
func scheduledBase(t *testing.T, s *Store) (*Record, CronEntry) {
	t.Helper()
	yes := true
	at := time.Date(2026, 10, 13, 8, 0, 0, 0, time.UTC)
	done := at.Add(time.Minute)
	prev := &Record{ID: "run_sched", Skill: "x", TriggerKind: "schedule", Status: StatusCompleted, SkillSuccess: &yes, CreatedAt: at, UpdatedAt: done, CompletedAt: &done}
	if s != nil {
		if err := s.Save(prev); err != nil {
			t.Fatal(err)
		}
	}
	d := *prev
	d.Status = StatusDispatched
	d.CompletedAt = nil
	return prev, applyCronEntry(applyCronEntry(CronEntry{}, &d), prev)
}

// refused is a run of kind dispatched at 10:00 that a policy refused before it
// started: completed, a policy-skip error and no deadline.
func refused(kind, errText string) *Record {
	no := false
	at := time.Date(2026, 10, 13, 10, 0, 0, 0, time.UTC)
	return &Record{ID: "run_" + kind, Skill: "x", TriggerKind: kind, Status: StatusCompleted, Error: errText, SkillSuccess: &no, CreatedAt: at, UpdatedAt: at, CompletedAt: &at}
}

// A run started off the schedule that a policy refused never moves the cron
// entry (#579, #585): not LastDispatch, so a missed slot stays in catch-up, not
// LastPolicySkip, so a run_latest_only slot is not used up, and not LastRunID,
// LastStatus or the totals. The live touch (finishSkip) and the rebuild both go
// through the reducer, so both leave it alone.
func TestOffScheduleRefusalLeavesCronAlone(t *testing.T) {
	for _, kind := range offScheduleKinds {
		for _, errText := range []string{"spend cap: today $5.0000 >= daily cap $5.00", CircuitOpenPrefix + " x is paused", "runtime: skill is actions-only", "score gate: y last score 2 < 3"} {
			t.Run(kind+" "+errText, func(t *testing.T) {
				_, base := scheduledBase(t, nil)
				rec := refused(kind, errText)
				if !RefusedOffSchedule(rec) {
					t.Fatalf("RefusedOffSchedule(%s %q) = false", kind, errText)
				}
				if got := applyCronEntry(base, rec); !reflect.DeepEqual(got, base) {
					t.Fatalf("refused %s run moved the cron entry:\n got %+v\nwant %+v", kind, got, base)
				}

				s := New(t.TempDir())
				prev, _ := scheduledBase(t, s)
				if err := s.Save(rec); err != nil {
					t.Fatal(err)
				}
				if err := s.RebuildCron(); err != nil {
					t.Fatal(err)
				}
				cron, err := s.LoadCron()
				if err != nil {
					t.Fatal(err)
				}
				e := cron["x"]
				if e.LastRunID != prev.ID || e.LastDispatch == nil || !e.LastDispatch.Equal(prev.CreatedAt) || e.LastPolicySkip != nil || e.TotalRuns != 1 {
					t.Fatalf("rebuild folded the refused %s run in: %+v", kind, e)
				}
			})
		}
	}
}

// The scheduler's own runs still use up their slot with a policy skip: a
// scheduled, reactive or heartbeat run, and a legacy record with no trigger
// kind, which predates the field and was scheduled.
func TestSlotTriggerPolicySkipStillStamps(t *testing.T) {
	for _, kind := range []string{"schedule", "reactive", "heartbeat", ""} {
		t.Run("kind "+kind, func(t *testing.T) {
			_, base := scheduledBase(t, nil)
			rec := refused(kind, "spend cap: today $5.0000 >= daily cap $5.00")
			if RefusedOffSchedule(rec) {
				t.Fatalf("RefusedOffSchedule(%q) = true", kind)
			}
			e := applyCronEntry(base, rec)
			if e.LastPolicySkip == nil || !e.LastPolicySkip.Equal(rec.CreatedAt) || e.LastDispatch == nil || !e.LastDispatch.Equal(rec.CreatedAt) || e.LastRunID != rec.ID {
				t.Fatalf("%q policy skip: %+v, want LastPolicySkip and LastDispatch at %s", kind, e, rec.CreatedAt)
			}

			s := New(t.TempDir())
			scheduledBase(t, s)
			if err := s.Save(rec); err != nil {
				t.Fatal(err)
			}
			if err := s.RebuildCron(); err != nil {
				t.Fatal(err)
			}
			cron, err := s.LoadCron()
			if err != nil {
				t.Fatal(err)
			}
			if got := cron["x"].LastPolicySkip; got == nil || !got.Equal(rec.CreatedAt) {
				t.Fatalf("rebuilt %q LastPolicySkip = %v, want %s", kind, got, rec.CreatedAt)
			}
		})
	}
}

// An off-schedule run that passed its gates (it has a deadline) and then ended
// as a policy skip, a provider limit here, folds in as before: the live path
// touched cron-state when it started, so the rebuild must too. It still uses
// up no run_latest_only slot.
func TestOffSchedulePolicySkipAfterStart(t *testing.T) {
	for _, kind := range offScheduleKinds {
		t.Run(kind, func(t *testing.T) {
			_, base := scheduledBase(t, nil)
			rec := refused(kind, "provider limited: rate limited")
			dead := rec.CreatedAt.Add(time.Hour)
			rec.Deadline = &dead
			if RefusedOffSchedule(rec) {
				t.Fatalf("a %s run that started counts as refused", kind)
			}
			e := applyCronEntry(base, rec)
			if e.LastRunID != rec.ID || e.LastStatus != StatusCompleted || e.LastDispatch == nil || !e.LastDispatch.Equal(rec.CreatedAt) || e.TotalRuns != base.TotalRuns+1 {
				t.Fatalf("started %s run not folded in: %+v", kind, e)
			}
			if e.LastPolicySkip != nil {
				t.Fatalf("started %s run stamped LastPolicySkip = %s", kind, e.LastPolicySkip)
			}
			if e.ConsecutiveFails != 0 || e.TotalFailures != 0 {
				t.Fatalf("a policy skip counted as a failure: %+v", e)
			}
		})
	}
}

// A gate refusal that is not a policy skip (a missing secret, an unconfirmed
// critical skill) is a failure the operator is told about, so an off-schedule
// one still folds in: the failure alert reads the entry it just updated.
func TestOffScheduleGateFailureStillCounts(t *testing.T) {
	for _, kind := range offScheduleKinds {
		t.Run(kind, func(t *testing.T) {
			_, base := scheduledBase(t, nil)
			rec := refused(kind, "missing required secrets: API_KEY")
			if RefusedOffSchedule(rec) {
				t.Fatalf("a %s gate failure counts as a policy refusal", kind)
			}
			e := applyCronEntry(base, rec)
			if e.LastRunID != rec.ID || e.TotalFailures != 1 || e.LastPolicySkip != nil {
				t.Fatalf("%s gate failure: %+v", kind, e)
			}
		})
	}
}
