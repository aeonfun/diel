package due

import (
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// tickDay runs one tick every step from `from` for n ticks against a single
// skill, records each due run as a success at that tick, and returns the slots
// it ran.
func tickDay(t *testing.T, tz, sched, onMissed string, last time.Time, from time.Time, step time.Duration, n int) []time.Time {
	t.Helper()
	cfg := &config.File{Scheduler: config.Scheduler{Timezone: tz, CatchUpHours: 12}}
	sk := []*skill.Skill{{Name: "x", Enabled: true, Schedule: sched, OnMissed: onMissed}}
	st := map[string]ledger.CronEntry{}
	if !last.IsZero() {
		l := last
		st["x"] = ledger.CronEntry{LastSuccess: &l, LastDispatch: &l}
	}
	var ran []time.Time
	for i := 0; i < n; i++ {
		now := from.Add(time.Duration(i) * step)
		items, err := itemsOn(cfg, sk, st, now, "local", "local")
		if err != nil {
			t.Fatal(err)
		}
		if len(items) == 0 {
			continue
		}
		ran = append(ran, *items[0].Slot)
		at := now
		st["x"] = ledger.CronEntry{LastSuccess: &at, LastDispatch: &at}
	}
	return ran
}

func ny(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("no tz database:", err)
	}
	return loc
}

// Fall back (2026-11-01 02:00 EDT -> 01:00 EST): 01:30 comes twice, the skill
// runs once.
func TestDSTFallBackRunsOnce(t *testing.T) {
	loc := ny(t)
	prev := time.Date(2026, 10, 31, 1, 30, 30, 0, loc)
	ran := tickDay(t, "America/New_York", "30 1 * * *", "", prev, time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC), 5*time.Minute, 30)
	if len(ran) != 1 {
		t.Fatalf("want one run on the fall-back day, got %v", ran)
	}
	if want := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC); !ran[0].Equal(want) {
		t.Fatalf("slot = %s, want the first 01:30 (%s)", ran[0].UTC(), want)
	}
}

// Spring forward (2026-03-08 02:00 EST -> 03:00 EDT): 02:30 never happens, the
// skill runs once at 03:30 instead of being lost for the day.
func TestDSTSpringForwardNotLost(t *testing.T) {
	loc := ny(t)
	prev := time.Date(2026, 3, 7, 2, 30, 30, 0, loc)
	ran := tickDay(t, "America/New_York", "30 2 * * *", "", prev, time.Date(2026, 3, 8, 6, 0, 0, 0, time.UTC), 10*time.Minute, 24)
	if len(ran) != 1 {
		t.Fatalf("want one run on the spring-forward day, got %v", ran)
	}
	if want := time.Date(2026, 3, 8, 7, 30, 0, 0, time.UTC); !ran[0].Equal(want) {
		t.Fatalf("slot = %s, want 03:30 EDT (%s)", ran[0].UTC(), want)
	}
	// The next day is back to 02:30 local.
	ran = tickDay(t, "America/New_York", "30 2 * * *", "", ran[0], time.Date(2026, 3, 9, 6, 0, 0, 0, time.UTC), 10*time.Minute, 12)
	if len(ran) != 1 || !ran[0].Equal(time.Date(2026, 3, 9, 6, 30, 0, 0, time.UTC)) {
		t.Fatalf("day after: got %v, want 02:30 EDT", ran)
	}
}

// Spring forward, asked from inside the shifted hour: a skill that last ran at
// 03:10 EDT on 2026-03-08 (a hand run) still has that night's 02:30 slot ahead
// of it, shifted to 03:30. The walk used to start at 03:10 wall time, pass the
// 02:30 wall slot and land on the next day.
func TestDSTSpringForwardFromShiftedHour(t *testing.T) {
	loc := ny(t)
	sched, err := parseSchedule("30 2 * * *")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ from, want time.Time }{
		{time.Date(2026, 3, 8, 3, 0, 0, 0, loc), time.Date(2026, 3, 8, 3, 30, 0, 0, loc)},
		{time.Date(2026, 3, 8, 3, 10, 0, 0, loc), time.Date(2026, 3, 8, 3, 30, 0, 0, loc)},
		{time.Date(2026, 3, 8, 3, 29, 59, 0, loc), time.Date(2026, 3, 8, 3, 30, 0, 0, loc)},
		{time.Date(2026, 3, 8, 3, 30, 0, 0, loc), time.Date(2026, 3, 9, 2, 30, 0, 0, loc)},
		{time.Date(2026, 3, 8, 1, 59, 0, 0, loc), time.Date(2026, 3, 8, 3, 30, 0, 0, loc)},
		{time.Date(2026, 3, 9, 2, 10, 0, 0, loc), time.Date(2026, 3, 9, 2, 30, 0, 0, loc)},
	} {
		if got := sched.Next(c.from); !got.Equal(c.want) {
			t.Errorf("Next(%s) = %s, want %s", c.from, got, c.want)
		}
	}
	last := time.Date(2026, 3, 8, 3, 10, 0, 0, loc)
	ran := tickDay(t, "America/New_York", "30 2 * * *", "", last, time.Date(2026, 3, 8, 7, 15, 0, 0, time.UTC), 10*time.Minute, 12)
	if len(ran) != 1 || !ran[0].Equal(time.Date(2026, 3, 8, 7, 30, 0, 0, time.UTC)) {
		t.Fatalf("after a 03:10 EDT run: got %v, want one run for the shifted 03:30 EDT slot", ran)
	}
}

// An hourly schedule keeps elapsed-time behavior: on the fall-back day it runs
// in both 01:00 hours.
func TestDSTHourlyKeepsRepeatedHour(t *testing.T) {
	loc := ny(t)
	prev := time.Date(2026, 11, 1, 0, 0, 30, 0, loc)
	ran := tickDay(t, "America/New_York", "0 * * * *", "", prev, time.Date(2026, 11, 1, 4, 5, 0, 0, time.UTC), time.Hour, 4)
	if len(ran) != 3 || !ran[0].Equal(time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC)) || !ran[1].Equal(time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC)) {
		t.Fatalf("hourly over the repeated hour: want 01:00 EDT, 01:00 EST, 02:00 EST, got %v", ran)
	}
}

// skip_stale after a gap longer than two intervals: the stale slots are
// dropped and the next fresh slot runs (it used to stay "not due" forever).
func TestSkipStaleResumesAfterGap(t *testing.T) {
	last := time.Date(2026, 6, 4, 10, 0, 30, 0, time.UTC)
	ran := tickDay(t, "UTC", "0 * * * *", "skip_stale", last, time.Date(2026, 6, 4, 13, 5, 0, 0, time.UTC), time.Hour, 16)
	if len(ran) != 16 {
		t.Fatalf("hourly skip_stale down 3h: want a run every tick after the gap, got %d: %v", len(ran), ran)
	}
	if want := time.Date(2026, 6, 4, 13, 0, 0, 0, time.UTC); !ran[0].Equal(want) {
		t.Fatalf("first slot after the gap = %s, want the fresh %s, not a stale one", ran[0], want)
	}
	last2 := time.Date(2026, 6, 4, 10, 0, 5, 0, time.UTC)
	ran = tickDay(t, "UTC", "* * * * *", "skip_stale", last2, time.Date(2026, 6, 4, 10, 4, 10, 0, time.UTC), time.Minute, 5)
	if len(ran) != 5 {
		t.Fatalf("every-minute skip_stale down 3 min: want 5 runs, got %v", ran)
	}
}
