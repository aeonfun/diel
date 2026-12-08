package due

import (
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// TestMultiSkillReplayAfterDowntime covers what the single-skill catch-up /
// skip-stale tests (missed_test.go) and A9 (one policy per scenario) leave open:
// a MULTI-skill replay in ONE run-due tick after a multi-day downtime, where
// several skills with different on_missed_run policies and circuit states are all
// evaluated together. This is the deterministic analog of the real Actions replay
// proven live 2026-09-05 (a 4-day scheduler gap woke run-due, which dispatched
// digest + github-monitor + heartbeat in a single tick).
//
// After a 3-day gap, one Skills() call must return exactly the set that is
// genuinely due now: catch_up skills fire their latest in-window slot, a skip_stale
// skill fires only because its latest slot is fresh (not past 2x its interval), a
// circuit-open skill stays paused, and a run_latest_only skill that already ran
// this slot is deduped - all resolved in the same evaluation.
func TestMultiSkillReplayAfterDowntime(t *testing.T) {
	cfg := &config.File{Scheduler: config.Scheduler{
		Timezone:          "UTC",
		CatchUpHours:      12,
		CircuitFails:      3,
		CircuitPauseHours: 6,
	}}
	now := time.Date(2026, 6, 4, 15, 0, 0, 0, time.UTC)          // window reaches back to 03:00
	downtime := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)      // ~3 days of missed ticks
	within := now.Add(-2 * time.Hour)                            // inside the 6h circuit pause
	ranThisSlot := time.Date(2026, 6, 4, 12, 30, 0, 0, time.UTC) // after the 12:00 slot

	skills := []*skill.Skill{
		// catch_up: latest slot (08:00) is in the window and unrun since the gap -> due.
		{Name: "alpha", Enabled: true, Schedule: "0 8 * * *", OnMissed: "catch_up"},
		// catch_up: latest slot (14:00) is in the window and unrun since the gap -> due.
		{Name: "bravo", Enabled: true, Schedule: "0 14 * * *", OnMissed: "catch_up"},
		// skip_stale: latest slot (12:00) is only 3h old, well under 2x the daily
		// interval, so it is fresh -> due (skip_stale drops only slots far past their interval).
		{Name: "charlie", Enabled: true, Schedule: "0 12 * * *", OnMissed: "skip_stale"},
		// circuit open: 3 consecutive fails, last one inside the 6h pause -> skipped.
		{Name: "delta", Enabled: true, Schedule: "0 8 * * *", OnMissed: "catch_up"},
		// run_latest_only: already succeeded this slot -> deduped, not re-run.
		{Name: "echo", Enabled: true, Schedule: "0 12 * * *", OnMissed: "run_latest_only"},
		// disabled: never due regardless of downtime.
		{Name: "foxtrot", Enabled: false, Schedule: "0 8 * * *", OnMissed: "catch_up"},
	}
	state := map[string]ledger.CronEntry{
		"alpha":   {LastSuccess: &downtime, LastDispatch: &downtime},
		"bravo":   {LastSuccess: &downtime, LastDispatch: &downtime},
		"charlie": {LastSuccess: &downtime, LastDispatch: &downtime},
		"delta":   {LastSuccess: &downtime, LastDispatch: &downtime, ConsecutiveFails: 3, LastFailed: &within},
		"echo":    {LastSuccess: &ranThisSlot, LastDispatch: &ranThisSlot},
	}

	got, err := Skills(cfg, skills, state, now)
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]bool{"alpha": true, "bravo": true, "charlie": true}
	gotSet := map[string]bool{}
	for _, n := range got {
		gotSet[n] = true
	}
	if len(gotSet) != len(want) {
		t.Fatalf("one run-due after downtime should replay exactly %v, got %v", keys(want), got)
	}
	for n := range want {
		if !gotSet[n] {
			t.Errorf("expected %q due after downtime, missing from %v", n, got)
		}
	}
	for _, n := range []string{"delta", "echo", "foxtrot"} {
		if gotSet[n] {
			t.Errorf("%q must NOT be due (circuit-open / already-ran-this-slot / disabled), got %v", n, got)
		}
	}
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
