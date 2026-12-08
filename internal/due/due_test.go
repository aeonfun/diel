package due

import (
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/skill"
	"github.com/robfig/cron/v3"
)

func TestDueWhenNeverRun(t *testing.T) {
	cfg := &config.File{Scheduler: config.Scheduler{Timezone: "UTC", CatchUpHours: 12}}
	skills := []*skill.Skill{{
		Name:     "heartbeat",
		Enabled:  true,
		Schedule: "0 8 * * *",
		OnMissed: "catch_up",
	}}
	now := time.Date(2026, 8, 31, 15, 0, 0, 0, time.UTC)
	got, err := Skills(cfg, skills, map[string]ledger.CronEntry{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "heartbeat" {
		t.Fatalf("got %v", got)
	}
}

// TestItemsSkipsBadScheduleKeepsRest: one skill with an unparseable cron string
// must not stop every other scheduled skill from being due. Before, Items
// returned (nil, err) on the first bad schedule and run-due ran nothing.
func TestItemsSkipsBadScheduleKeepsRest(t *testing.T) {
	cfg := &config.File{Scheduler: config.Scheduler{Timezone: "UTC", CatchUpHours: 12}}
	skills := []*skill.Skill{
		{Name: "before", Enabled: true, Schedule: "0 8 * * *", OnMissed: "catch_up"},
		{Name: "broken", Enabled: true, Schedule: "0 8 * *", OnMissed: "catch_up"}, // 4 fields
		{Name: "after", Enabled: true, Schedule: "0 9 * * *", OnMissed: "catch_up"},
	}
	now := time.Date(2026, 8, 31, 15, 0, 0, 0, time.UTC)
	got, err := Skills(cfg, skills, map[string]ledger.CronEntry{}, now)
	if err != nil {
		t.Fatalf("a bad schedule must not error the tick: %v", err)
	}
	if !contains(got, "before") || !contains(got, "after") {
		t.Fatalf("healthy skills must still be due, got %v", got)
	}
	if contains(got, "broken") {
		t.Fatalf("skill with an unparseable schedule must be skipped, got %v", got)
	}
}

func TestScheduleError(t *testing.T) {
	cases := []struct {
		name    string
		skill   skill.Skill
		wantErr bool
	}{
		{"valid cron", skill.Skill{Schedule: "*/5 * * * *"}, false},
		{"short cron", skill.Skill{Schedule: "0 8 * *"}, true},
		{"garbage cron", skill.Skill{Schedule: "every tuesday"}, true},
		{"empty", skill.Skill{Schedule: ""}, false},
		{"workflow_dispatch", skill.Skill{Schedule: "workflow_dispatch"}, false},
		{"valid when", skill.Skill{When: "consecutive_fails >= 3"}, false},
		{"garbage when", skill.Skill{When: "garbage"}, true},
	}
	for _, c := range cases {
		s := c.skill
		if got := ScheduleError(&s) != nil; got != c.wantErr {
			t.Errorf("%s: ScheduleError err=%v, want err=%v", c.name, got, c.wantErr)
		}
	}
}

func TestItemsExplainCatchUpSlotAndPolicy(t *testing.T) {
	cfg := &config.File{Scheduler: config.Scheduler{Timezone: "UTC", CatchUpHours: 12}}
	skills := []*skill.Skill{{
		Name:     "heartbeat",
		Enabled:  true,
		Schedule: "0 8 * * *",
		OnMissed: "catch_up",
	}}
	now := time.Date(2026, 8, 31, 15, 0, 0, 0, time.UTC)
	got, err := Items(cfg, skills, map[string]ledger.CronEntry{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %v", got)
	}
	wantSlot := time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC)
	if got[0].Name != "heartbeat" || got[0].Slot == nil || !got[0].Slot.Equal(wantSlot) || got[0].Reason != "catch-up" || got[0].Policy != "catch_up" {
		t.Fatalf("got %+v, want heartbeat slot=%s reason=catch-up policy=catch_up", got[0], wantSlot)
	}
}

func TestItemsExplainCurrentScheduledSlot(t *testing.T) {
	cfg := &config.File{Scheduler: config.Scheduler{Timezone: "UTC", CatchUpHours: 12}}
	skills := []*skill.Skill{{
		Name:     "heartbeat",
		Enabled:  true,
		Schedule: "0 8 * * *",
		OnMissed: "catch_up",
	}}
	now := time.Date(2026, 8, 31, 8, 0, 30, 0, time.UTC)
	got, err := Items(cfg, skills, map[string]ledger.CronEntry{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Reason != "scheduled" {
		t.Fatalf("got %+v, want current scheduled slot", got)
	}
}

func TestNotDueRightAfterSuccess(t *testing.T) {
	cfg := &config.File{Scheduler: config.Scheduler{Timezone: "UTC", CatchUpHours: 12}}
	skills := []*skill.Skill{{
		Name:     "heartbeat",
		Enabled:  true,
		Schedule: "0 8 * * *",
		OnMissed: "catch_up",
	}}
	now := time.Date(2026, 8, 31, 8, 5, 0, 0, time.UTC)
	last := time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC)
	state := map[string]ledger.CronEntry{"heartbeat": {LastSuccess: &last, LastDispatch: &last}}
	got, err := Skills(cfg, skills, state, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("expected not due, got %v", got)
	}
}

func TestRunLatestOnlySkipsIfSucceededThisSlot(t *testing.T) {
	cfg := &config.File{Scheduler: config.Scheduler{Timezone: "UTC", CatchUpHours: 12}}
	skills := []*skill.Skill{{
		Name:     "memory-flush",
		Enabled:  true,
		Schedule: "0 3 * * 0",
		OnMissed: "run_latest_only",
	}}
	now := time.Date(2026, 8, 30, 15, 0, 0, 0, time.UTC) // Sunday
	last := time.Date(2026, 8, 30, 3, 0, 0, 0, time.UTC)
	got, err := Skills(cfg, skills, map[string]ledger.CronEntry{"memory-flush": {LastSuccess: &last}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("already ran this slot, got %v", got)
	}
	old := time.Date(2026, 8, 23, 3, 0, 0, 0, time.UTC)
	got, err = Skills(cfg, skills, map[string]ledger.CronEntry{"memory-flush": {LastSuccess: &old}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("latest slot not yet run, got %v", got)
	}
}

// A policy skip uses up a run_latest_only slot, the same as the default mode
// (#539). Ticks every 10 minutes after the 12:00 slot, each due dispatch refused
// by the spend cap and folded into cron state through the ledger: the skill is
// due at 12:05 only, so the sequence leaves one record, not one per tick.
func TestRunLatestOnlyPolicySkipUsesSlot(t *testing.T) {
	cfg := &config.File{Scheduler: config.Scheduler{Timezone: "UTC", CatchUpHours: 12}}
	skills := []*skill.Skill{{
		Name:     "digest",
		Enabled:  true,
		Schedule: "0 12 * * *",
		OnMissed: "run_latest_only",
	}}
	store := ledger.New(t.TempDir())
	yesterday := time.Date(2026, 10, 1, 12, 3, 0, 0, time.UTC)
	ok := true
	prev := &ledger.Record{ID: "run_prev", Skill: "digest", TriggerKind: "schedule", Status: ledger.StatusCompleted, SkillSuccess: &ok, CreatedAt: yesterday, UpdatedAt: yesterday, CompletedAt: &yesterday}
	if err := store.TouchCron("digest", prev); err != nil {
		t.Fatal(err)
	}
	no := false
	dispatched := 0
	for _, c := range []struct {
		at  string
		due bool
	}{{"12:05", true}, {"12:15", false}, {"12:25", false}, {"12:35", false}} {
		now, err := time.Parse("2006-01-02 15:04", "2026-10-02 "+c.at)
		if err != nil {
			t.Fatal(err)
		}
		state, err := store.LoadCron()
		if err != nil {
			t.Fatal(err)
		}
		got, err := Skills(cfg, skills, state, now)
		if err != nil {
			t.Fatal(err)
		}
		if (len(got) == 1) != c.due {
			t.Errorf("%s: due = %v, want due %v", c.at, got, c.due)
		}
		if len(got) == 0 {
			continue
		}
		dispatched++
		done := now.Add(time.Second)
		rec := &ledger.Record{ID: "run_" + c.at, Skill: "digest", TriggerKind: "schedule", Status: ledger.StatusCompleted, Error: "spend cap: daily limit reached", SkillSuccess: &no, CreatedAt: now, UpdatedAt: done, CompletedAt: &done}
		if err := store.TouchCron("digest", rec); err != nil {
			t.Fatal(err)
		}
	}
	if dispatched != 1 {
		t.Fatalf("spend cap sequence dispatched %d runs, want 1", dispatched)
	}
}

// A high-frequency run_latest_only cron (*/5 = 576 slots over the 48h lookback)
// overran LastSlot's old fixed 400-step cap, so LastSlot returned a slot ~14h
// stale and a skill that had just succeeded was judged "not due" forever.
// LastSlot must return the real most-recent slot, and Skills must mark it due.
func TestRunLatestOnlyHighFrequencyCron(t *testing.T) {
	now := time.Date(2026, 9, 4, 3, 46, 54, 0, time.UTC)
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	sched, err := parser.Parse("*/5 * * * *")
	if err != nil {
		t.Fatal(err)
	}
	if slot := LastSlot(sched, now); !slot.Equal(time.Date(2026, 9, 4, 3, 45, 0, 0, time.UTC)) {
		t.Fatalf("LastSlot = %s, want 03:45 (400-cap regression)", slot)
	}

	cfg := &config.File{Scheduler: config.Scheduler{Timezone: "UTC", CatchUpHours: 12}}
	skills := []*skill.Skill{{
		Name:     "aeo-tracker",
		Enabled:  true,
		Schedule: "*/5 * * * *",
		OnMissed: "run_latest_only",
	}}
	last := time.Date(2026, 9, 4, 3, 24, 0, 0, time.UTC) // succeeded before the 03:45 slot
	got, err := Skills(cfg, skills, map[string]ledger.CronEntry{"aeo-tracker": {LastSuccess: &last}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "aeo-tracker" {
		t.Fatalf("high-freq run_latest_only not due, got %v", got)
	}
}

func TestCircuitSkipsDue(t *testing.T) {
	cfg := &config.File{Scheduler: config.Scheduler{Timezone: "UTC", CatchUpHours: 12, CircuitFails: 3, CircuitPauseHours: 6}}
	skills := []*skill.Skill{{
		Name:     "digest",
		Enabled:  true,
		Schedule: "0 14 * * *",
		OnMissed: "catch_up",
	}}
	now := time.Date(2026, 8, 31, 15, 0, 0, 0, time.UTC)
	failed := time.Date(2026, 8, 31, 14, 5, 0, 0, time.UTC)
	state := map[string]ledger.CronEntry{"digest": {ConsecutiveFails: 3, LastFailed: &failed}}
	got, err := Skills(cfg, skills, state, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("circuit should skip, got %v", got)
	}
	cooled := time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC)
	state["digest"] = ledger.CronEntry{ConsecutiveFails: 3, LastFailed: &cooled}
	got, err = Skills(cfg, skills, state, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("cooled circuit should run, got %v", got)
	}
}

// A policy skip from a run started off the schedule uses up no slot (#579,
// #585). A daily 09:00 skill whose tick came late: an event run at 10:00 is
// refused by the spend cap and folded into cron state through the ledger,
// then the next tick at 10:30 must still run the 09:00 slot, in both the
// run_latest_only mode (LastPolicySkip) and the default catch-up mode
// (LastDispatch). The same holds after a rebuild from the ledger.
func TestOffSchedulePolicySkipLeavesSlotDue(t *testing.T) {
	for _, mode := range []string{"run_latest_only", "catch_up"} {
		t.Run(mode, func(t *testing.T) {
			cfg := &config.File{Scheduler: config.Scheduler{Timezone: "UTC", CatchUpHours: 12}}
			skills := []*skill.Skill{{Name: "digest", Enabled: true, Schedule: "0 9 * * *", OnMissed: mode}}
			store := ledger.New(t.TempDir())
			yes, no := true, false
			yesterday := time.Date(2026, 10, 12, 9, 2, 0, 0, time.UTC)
			prev := &ledger.Record{ID: "run_prev", Skill: "digest", TriggerKind: "schedule", Status: ledger.StatusCompleted, SkillSuccess: &yes, CreatedAt: yesterday, UpdatedAt: yesterday, CompletedAt: &yesterday}
			if err := store.Save(prev); err != nil {
				t.Fatal(err)
			}
			if err := store.TouchCron("digest", prev); err != nil {
				t.Fatal(err)
			}
			at := time.Date(2026, 10, 13, 10, 0, 0, 0, time.UTC)
			skip := &ledger.Record{ID: "run_event", Skill: "digest", TriggerKind: "event", TriggerRef: "issues.opened", Status: ledger.StatusCompleted, Error: "spend cap: today $5.0000 >= daily cap $5.00", SkillSuccess: &no, CreatedAt: at, UpdatedAt: at, CompletedAt: &at}
			if err := store.Save(skip); err != nil {
				t.Fatal(err)
			}
			if err := store.TouchCron("digest", skip); err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 10, 13, 10, 30, 0, 0, time.UTC)
			for _, step := range []string{"live", "rebuilt"} {
				if step == "rebuilt" {
					if err := store.RebuildCron(); err != nil {
						t.Fatal(err)
					}
				}
				state, err := store.LoadCron()
				if err != nil {
					t.Fatal(err)
				}
				got, err := Skills(cfg, skills, state, now)
				if err != nil {
					t.Fatal(err)
				}
				if len(got) != 1 || got[0] != "digest" {
					t.Fatalf("%s: the 09:00 slot is not due after an event skip at 10:00, got %v (state %+v)", step, got, state["digest"])
				}
			}
		})
	}
}
