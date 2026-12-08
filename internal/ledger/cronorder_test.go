package ledger

import (
	"encoding/json"
	"testing"
	"time"
)

// cronLife drives one record through the same Save + TouchCron transitions the
// runner and reconciliation make live.
type cronLife struct {
	t *testing.T
	s *Store
}

func (l cronLife) touch(r *Record, status string, at time.Time) {
	l.t.Helper()
	r.Status = status
	if cronTerminal(status) {
		r.CompletedAt = tp(at)
	}
	if err := l.s.Save(r); err != nil {
		l.t.Fatal(err)
	}
	if err := l.s.TouchCron(r.Skill, r); err != nil {
		l.t.Fatal(err)
	}
}

// TestRebuildCronMatchesLiveLifecycle: replaying the ledger must reproduce the
// cron-state the live TouchCron sequence built, field for field, including
// LastDispatch for finished runs, a stuck run reconciled after a newer run, a
// late re-touch of finished runs, a policy skip, a lost run, and a run still
// in flight. A rebuild that lost LastDispatch let due.Items re-run failed and
// skipped slots and re-fired reactive skills.
func TestRebuildCronMatchesLiveLifecycle(t *testing.T) {
	s := New(t.TempDir())
	live := cronLife{t: t, s: s}
	base := time.Date(2020, 1, 2, 8, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }
	yes, no := true, false
	rec := func(id, skill string, m int) *Record {
		return &Record{ID: id, Skill: skill, CreatedAt: at(m)}
	}

	a1 := rec("run_a1", "alpha", 0)
	live.touch(a1, StatusDispatched, at(0))
	live.touch(a1, StatusRunning, at(0))
	a1.SkillSuccess = &yes
	live.touch(a1, StatusCompleted, at(1))

	// a2 dies mid-engine and stays running.
	a2 := rec("run_a2", "alpha", 2)
	live.touch(a2, StatusDispatched, at(2))
	live.touch(a2, StatusRunning, at(2))

	b1 := rec("run_b1", "beta", 5)
	live.touch(b1, StatusDispatched, at(5))
	live.touch(b1, StatusRunning, at(5))
	b1.SkillSuccess = &yes
	live.touch(b1, StatusCompleted, at(6))

	a3 := rec("run_a3", "alpha", 10)
	live.touch(a3, StatusDispatched, at(10))
	live.touch(a3, StatusRunning, at(10))
	a3.SkillSuccess = &no
	live.touch(a3, StatusCompleted, at(11))
	a3.Error = "git: push rejected"
	live.touch(a3, StatusCompleted, at(11)) // publish re-touch

	b2 := rec("run_b2", "beta", 20) // still in flight at the end
	live.touch(b2, StatusDispatched, at(20))
	live.touch(b2, StatusRunning, at(20))

	// Reconciliation marks a2 partial long after a3 finished, then a deferred
	// publish check re-touches it.
	a2.SkillSuccess = &no
	live.touch(a2, StatusPartial, at(60))
	live.touch(a2, StatusPartial, at(60))

	a4 := rec("run_a4", "alpha", 70)
	live.touch(a4, StatusDispatched, at(70))
	a4.SkillSuccess = &no
	a4.Error = "usage gate: 90% used, target 80% reserve 10%"
	live.touch(a4, StatusCompleted, at(70))

	a5 := rec("run_a5", "alpha", 80)
	live.touch(a5, StatusDispatched, at(80))
	a5.SkillSuccess = &no
	live.touch(a5, StatusLost, at(130))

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

	a := rebuilt["alpha"]
	if a.LastRunID != "run_a5" || a.LastStatus != StatusLost {
		t.Fatalf("alpha last run: %+v", a)
	}
	if a.LastDispatch == nil || !a.LastDispatch.Equal(at(80)) {
		t.Fatalf("alpha LastDispatch = %v, want %v", a.LastDispatch, at(80))
	}
	// a1 ok, a3 fail, a2 partial (stale: totals only), a4 policy skip, a5 lost.
	if a.TotalRuns != 5 || a.TotalSuccess != 1 || a.TotalFailures != 3 || a.ConsecutiveFails != 2 {
		t.Fatalf("alpha counters: %+v", a)
	}
	if !sameTime(a.LastSuccess, tp(at(1))) || !sameTime(a.LastFailed, tp(at(130))) {
		t.Fatalf("alpha timestamps: %+v", a)
	}
	b := rebuilt["beta"]
	if b.LastRunID != "run_b2" || b.LastStatus != StatusRunning || b.LastDispatch == nil || !b.LastDispatch.Equal(at(20)) {
		t.Fatalf("beta in flight: %+v", b)
	}
	if b.TotalRuns != 1 || b.TotalSuccess != 1 {
		t.Fatalf("beta counters: %+v", b)
	}
}

// TestTouchCronIgnoresOlderRecord: a stuck run reconciled partial after a newer
// run succeeded must not take over the entry. It counts once in the totals, but
// LastRunID, LastStatus, LastSuccess, LastFailed and ConsecutiveFails keep
// describing the newer run.
func TestTouchCronIgnoresOlderRecord(t *testing.T) {
	s := New(t.TempDir())
	live := cronLife{t: t, s: s}
	base := time.Date(2020, 1, 2, 8, 0, 0, 0, time.UTC)
	yes, no := true, false

	old := &Record{ID: "run_old", Skill: "digest", CreatedAt: base}
	live.touch(old, StatusDispatched, base)
	live.touch(old, StatusRunning, base)

	newer := &Record{ID: "run_new", Skill: "digest", CreatedAt: base.Add(time.Hour)}
	live.touch(newer, StatusDispatched, base.Add(time.Hour))
	newer.SkillSuccess = &yes
	live.touch(newer, StatusCompleted, base.Add(time.Hour+time.Minute))

	old.SkillSuccess = &no
	live.touch(old, StatusPartial, base.Add(2*time.Hour))
	live.touch(old, StatusPartial, base.Add(2*time.Hour)) // re-touch must not double count

	m, _ := s.LoadCron()
	e := m["digest"]
	if e.LastRunID != "run_new" || e.LastStatus != StatusCompleted {
		t.Fatalf("older record took over the entry: %+v", e)
	}
	if e.ConsecutiveFails != 0 || e.LastFailed != nil {
		t.Fatalf("older record moved failure state: %+v", e)
	}
	if !sameTime(e.LastSuccess, tp(base.Add(time.Hour+time.Minute))) {
		t.Fatalf("LastSuccess moved: %+v", e)
	}
	if !sameTime(e.LastDispatch, tp(base.Add(time.Hour))) {
		t.Fatalf("LastDispatch moved: %+v", e)
	}
	if e.TotalRuns != 2 || e.TotalSuccess != 1 || e.TotalFailures != 1 {
		t.Fatalf("totals: %+v", e)
	}
}

// TestByIdempotencyPartialKeepsSlot: a partial run (died mid-engine) occupies
// its slot so the scheduler never replays it; a lost run (never entered the
// engine) does not, so reconciliation can re-dispatch it.
func TestByIdempotencyPartialKeepsSlot(t *testing.T) {
	s := New(t.TempDir())
	now := time.Now().UTC()
	no := false
	lost := &Record{ID: "run_lost", Skill: "digest", Status: StatusLost, SkillSuccess: &no, IdempotencyKey: "digest|lost", CreatedAt: now}
	partial := &Record{ID: "run_partial", Skill: "digest", Status: StatusPartial, SkillSuccess: &no, IdempotencyKey: "digest|partial", CreatedAt: now}
	for _, r := range []*Record{lost, partial} {
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.ByIdempotency("digest|lost"); err != nil || got != nil {
		t.Fatalf("lost must not occupy its slot: %+v %v", got, err)
	}
	got, err := s.ByIdempotency("digest|partial")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.ID != "run_partial" {
		t.Fatalf("partial must occupy its slot, got %+v", got)
	}
}
