package due

import (
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/skill"
)

func daily(onMissed string, catchUpHours int) (*config.File, []*skill.Skill) {
	cfg := &config.File{Scheduler: config.Scheduler{Timezone: "UTC", CatchUpHours: catchUpHours}}
	return cfg, []*skill.Skill{{Name: "digest", Enabled: true, Schedule: "0 8 * * *", OnMissed: onMissed}}
}

// TestCatchUpRunsMissedSlot: with catch_up, a slot that fired since the last run
// (within the window) is due even though the skill ran on a previous day (§11).
func TestCatchUpRunsMissedSlot(t *testing.T) {
	cfg, skills := daily("catch_up", 12)
	now := time.Date(2026, 6, 4, 15, 0, 0, 0, time.UTC)
	twoDaysAgo := time.Date(2026, 6, 2, 8, 0, 0, 0, time.UTC) // older than the 12h window
	state := map[string]ledger.CronEntry{"digest": {LastSuccess: &twoDaysAgo, LastDispatch: &twoDaysAgo}}
	got, err := Skills(cfg, skills, state, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("catch_up should run the missed 08:00 slot, got %v", got)
	}
}

// TestSkipStaleSkipsOldSlotButRunsFresh: skip_stale drops slots far older than
// their interval and runs the latest one when it is fresh (§11).
func TestSkipStaleSkipsOldSlotButRunsFresh(t *testing.T) {
	// Never run, a wide catch-up window exposes a slot ~55h behind now, past
	// 2x the daily interval: that slot is dropped, and today's 08:00 (7h ago,
	// fresh) runs instead.
	cfg, skills := daily("skip_stale", 72)
	now := time.Date(2026, 6, 4, 15, 0, 0, 0, time.UTC)
	items, err := Items(cfg, skills, map[string]ledger.CronEntry{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || !items[0].Slot.Equal(time.Date(2026, 6, 4, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("skip_stale should drop the ~55h-old slot and run today's fresh one, got %+v", items)
	}

	// A slot that only comes far apart (yearly) and was missed by more than
	// the lookback is stale and has no fresh slot to run: not due.
	yearly := []*skill.Skill{{Name: "yearly", Enabled: true, Schedule: "0 8 1 1 *", OnMissed: "skip_stale"}}
	got, err := Skills(cfg, yearly, map[string]ledger.CronEntry{}, time.Date(2026, 1, 4, 15, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("skip_stale should drop a yearly slot missed by 3 days, got %v", got)
	}

	// Fresh: a recent dispatch anchors the next slot just hours behind now.
	recent := time.Date(2026, 6, 4, 7, 0, 0, 0, time.UTC)
	state := map[string]ledger.CronEntry{"digest": {LastDispatch: &recent}}
	got, err = Skills(cfg, skills, state, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("skip_stale should still run a fresh missed slot, got %v", got)
	}
}

// TestCircuitBreakerResumesAfterPause: after N consecutive fails the skill is
// paused, then becomes due again once the pause window elapses (§10).
func TestCircuitBreakerResumesAfterPause(t *testing.T) {
	cfg := &config.File{Scheduler: config.Scheduler{Timezone: "UTC", CatchUpHours: 12, CircuitFails: 3, CircuitPauseHours: 6}}
	skills := []*skill.Skill{{Name: "digest", Enabled: true, Schedule: "0 8 * * *", OnMissed: "catch_up"}}
	now := time.Date(2026, 6, 4, 15, 0, 0, 0, time.UTC)

	// Still inside the pause window -> circuit open -> skipped.
	within := now.Add(-2 * time.Hour)
	paused := map[string]ledger.CronEntry{"digest": {ConsecutiveFails: 3, LastFailed: &within}}
	if got, _ := Skills(cfg, skills, paused, now); len(got) != 0 {
		t.Fatalf("circuit should be open within the pause, got %v", got)
	}

	// Past the 6h pause -> circuit closed -> due again.
	before := now.Add(-7 * time.Hour)
	resumed := map[string]ledger.CronEntry{"digest": {ConsecutiveFails: 3, LastFailed: &before}}
	if got, _ := Skills(cfg, skills, resumed, now); len(got) != 1 {
		t.Fatalf("circuit should resume after the pause, got %v", got)
	}
}

// TestDueRequiresRunFirst: a due skill another due skill requires is ordered
// before it, so the dependent's score gate sees this tick's score.
func TestDueRequiresRunFirst(t *testing.T) {
	cfg := &config.File{Scheduler: config.Scheduler{Timezone: "UTC", CatchUpHours: 12}}
	skills := []*skill.Skill{
		{Name: "alpha", Enabled: true, Schedule: "0 3 * * *"},
		{Name: "evolve", Enabled: true, Schedule: "0 3 * * *", Requires: []string{"skill-health"}},
		{Name: "skill-health", Enabled: true, Schedule: "0 3 * * *"},
		{Name: "zeta", Enabled: true, Schedule: "0 3 * * *", Requires: []string{"alpha"}},
	}
	got, err := Skills(cfg, skills, map[string]ledger.CronEntry{}, time.Date(2026, 6, 4, 3, 5, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"alpha", "skill-health", "evolve", "zeta"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}
