package due

import (
	"fmt"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/skill"
	"github.com/robfig/cron/v3"
)

type Item struct {
	Name   string
	Slot   *time.Time
	Reason string
	Policy string
}

// scheduleParser is the single cron grammar the scheduler recognises. Items and
// ScheduleError share it so a schedule doctor accepts can never be one Items
// then rejects.
var scheduleParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// ScheduleError reports why a skill's trigger cannot be scheduled - a malformed
// `when` condition or an unparseable cron `schedule`. Items drops such a skill
// (it can never be due) instead of failing the whole tick, so this is how the
// misconfiguration is surfaced: doctor calls it per enabled skill.
func ScheduleError(s *skill.Skill) error {
	if s.When != "" {
		if _, err := parseReactive(s.When); err != nil {
			return fmt.Errorf("when %q: %w", s.When, err)
		}
		return nil
	}
	if s.Schedule == "" || s.Schedule == "workflow_dispatch" {
		return nil
	}
	if _, err := scheduleParser.Parse(s.Schedule); err != nil {
		return fmt.Errorf("schedule %q: %w", s.Schedule, err)
	}
	return nil
}

func Skills(cfg *config.File, skills []*skill.Skill, cronState map[string]ledger.CronEntry, now time.Time) ([]string, error) {
	items, err := Items(cfg, skills, cronState, now)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(items))
	for _, item := range items {
		names = append(names, item.Name)
	}
	return names, nil
}

// Items returns the skills this executor's run-due should run now. A skill
// another executor schedules (see RunsOn and Owner) is never due here.
func Items(cfg *config.File, skills []*skill.Skill, cronState map[string]ledger.CronEntry, now time.Time) ([]Item, error) {
	owner, _ := Owner(cfg)
	return itemsOn(cfg, skills, cronState, now, ledger.CurrentExecutor(), owner)
}

func itemsOn(cfg *config.File, skills []*skill.Skill, cronState map[string]ledger.CronEntry, now time.Time, exec, owner string) ([]Item, error) {
	loc, err := time.LoadLocation(cfg.Scheduler.Timezone)
	if err != nil {
		return nil, fmt.Errorf("timezone %s: %w", cfg.Scheduler.Timezone, err)
	}
	now = now.In(loc)
	window := time.Duration(cfg.Scheduler.CatchUpHours) * time.Hour

	failN, pause := Circuit(cfg)

	var items []Item
	for _, s := range skills {
		if !s.Enabled || !RunsOn(s, exec, owner) {
			continue
		}
		entry := cronState[s.Name]
		if circuitOpen(entry, failN, pause, now) {
			continue
		}
		if s.When != "" {
			ok, err := reactiveDue(s, cronState)
			if err != nil {
				// A malformed `when` means this skill can never fire; skip it
				// rather than aborting the tick for every other skill. doctor
				// reports it via ScheduleError.
				continue
			}
			if ok {
				items = append(items, Item{Name: s.Name, Reason: "condition", Policy: policyName(s)})
			}
			continue
		}
		if s.Schedule == "" || s.Schedule == "workflow_dispatch" {
			continue
		}
		sched, err := parseSchedule(s.Schedule)
		if err != nil {
			// An unparseable cron string can never match; skip this skill so one
			// typo in aeon.toml does not stop the whole run-due tick.
			continue
		}
		if s.OnMissed == "run_latest_only" {
			slot := LastSlot(sched, now)
			if slot.IsZero() {
				continue
			}
			if entry.LastSuccess != nil && !entry.LastSuccess.Before(slot) {
				continue
			}
			// A policy skip (spend cap, usage gate) uses up the slot too, the
			// same as the default mode, which anchors on LastDispatch.
			if entry.LastPolicySkip != nil && !entry.LastPolicySkip.Before(slot) {
				continue
			}
			items = append(items, scheduledItem(s, slot, now))
			continue
		}
		anchor := now.Add(-window)
		if entry.LastDispatch != nil && entry.LastDispatch.After(anchor) {
			anchor = entry.LastDispatch.In(loc)
		}
		if entry.LastSuccess != nil && entry.LastSuccess.After(anchor) {
			anchor = entry.LastSuccess.In(loc)
		}
		next := sched.Next(anchor)
		if next.After(now) {
			continue
		}
		// The slot to run is the latest one; it is at most catch_up_hours old
		// (next is inside the window), so look back that far when the window
		// is set wider than LastSlot's 48 hours.
		slot := lastSlotWithin(sched, now, slotLookback(window))
		// skip_stale judges the slot it would run, the latest one: missed
		// slots before it are dropped, and once a fresh slot comes the skill
		// runs it. Judging the oldest missed slot instead never moved the
		// anchor (nothing ran, nothing was recorded), so after any gap longer
		// than two intervals the same stale slot was found on every tick and
		// the skill never ran again.
		if s.OnMissed == "skip_stale" && (slot.IsZero() || now.Sub(slot) > 2*intervalGuess(sched, slot)) {
			continue
		}
		items = append(items, scheduledItem(s, slot, now))
	}
	return requiresFirst(items, skills), nil
}

// requiresFirst orders the due items so a skill named in another due skill's
// `requires` runs before it in the same tick: the score gate reads the
// required skill's latest score, so in the plain alphabetical order a
// dependent (evolve) met its dependency (skill-health) still unscored on
// every tick they shared. The order is otherwise kept; a requires cycle keeps
// its members where they were.
func requiresFirst(items []Item, skills []*skill.Skill) []Item {
	if len(items) < 2 {
		return items
	}
	requires := map[string][]string{}
	for _, s := range skills {
		requires[s.Name] = s.Requires
	}
	index := map[string]int{}
	for i, it := range items {
		index[it.Name] = i
	}
	out := make([]Item, 0, len(items))
	visiting := map[string]bool{}
	done := map[string]bool{}
	var visit func(i int)
	visit = func(i int) {
		name := items[i].Name
		if done[name] || visiting[name] {
			return
		}
		visiting[name] = true
		for _, req := range requires[name] {
			if j, ok := index[req]; ok {
				visit(j)
			}
		}
		done[name] = true
		out = append(out, items[i])
	}
	for i := range items {
		visit(i)
	}
	return out
}

func scheduledItem(s *skill.Skill, slot, now time.Time) Item {
	reason := "scheduled"
	if now.Sub(slot) >= time.Minute {
		reason = "catch-up"
	}
	return Item{Name: s.Name, Slot: &slot, Reason: reason, Policy: policyName(s)}
}

func policyName(s *skill.Skill) string {
	if s.When != "" {
		return "reactive"
	}
	if s.OnMissed == "" {
		return "default"
	}
	return s.OnMissed
}

// Circuit is the breaker [scheduler] sets: how many failed runs in a row stop a
// skill being scheduled, and for how long. Unset values are 3 and 6h.
func Circuit(cfg *config.File) (fails int, pause time.Duration) {
	fails = cfg.Scheduler.CircuitFails
	if fails <= 0 {
		fails = 3
	}
	pause = time.Duration(cfg.Scheduler.CircuitPauseHours) * time.Hour
	if pause <= 0 {
		pause = 6 * time.Hour
	}
	return fails, pause
}

// CircuitOpen reports whether the breaker has paused the skill whose cron
// entry is e, and until when. The scheduler leaves such a skill off its due
// list; an event-triggered run checks it before it starts.
func CircuitOpen(cfg *config.File, e ledger.CronEntry, now time.Time) (time.Time, bool) {
	failN, pause := Circuit(cfg)
	if !circuitOpen(e, failN, pause, now) {
		return time.Time{}, false
	}
	return e.LastFailed.Add(pause), true
}

func circuitOpen(e ledger.CronEntry, failN int, pause time.Duration, now time.Time) bool {
	if e.ConsecutiveFails < failN || e.LastFailed == nil {
		return false
	}
	return now.Sub(*e.LastFailed) < pause
}

// LastSlot returns the latest slot of sched at or before now, looking back
// 48 hours (zero when none came in that window).
func LastSlot(sched cron.Schedule, now time.Time) time.Time {
	return lastSlotWithin(sched, now, 48*time.Hour)
}

// slotLookback is how far back a catch_up or skip_stale slot can be: the
// catch-up window, never less than LastSlot's 48 hours.
func slotLookback(window time.Duration) time.Duration {
	if window > 48*time.Hour {
		return window
	}
	return 48 * time.Hour
}

func lastSlotWithin(sched cron.Schedule, now time.Time, lookback time.Duration) time.Time {
	t := now.Add(-lookback)
	var last time.Time
	// Bound the walk by the minute-resolution slots the lookback can hold plus a
	// buffer, not a fixed step count: a sub-15-min cron (e.g. */5 = 576 slots in
	// 48h) overran the old 400-step cap and returned a slot ~14h short, so
	// run_latest_only saw LastSuccess as newer than that stale slot and never
	// fired. This bound covers down to a */1 cron (2880 slots) over the window.
	maxIter := int(lookback/time.Minute) + 16
	for i := 0; i < maxIter; i++ {
		n := sched.Next(t)
		if n.IsZero() || n.After(now) {
			break
		}
		last = n
		t = n
	}
	return last
}

// SlotFor is the slot a scheduled run of schedule at now belongs to, read in
// tz and looking back as far as Items does for a catch-up window of
// catchUpHours.
func SlotFor(schedule string, now time.Time, tz string, catchUpHours int) (time.Time, error) {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc = time.UTC
	}
	sched, err := parseSchedule(schedule)
	if err != nil {
		return time.Time{}, err
	}
	return lastSlotWithin(sched, now.In(loc), slotLookback(time.Duration(catchUpHours)*time.Hour)), nil
}

func intervalGuess(sched cron.Schedule, from time.Time) time.Duration {
	n := sched.Next(from)
	n2 := sched.Next(n)
	d := n2.Sub(n)
	if d <= 0 {
		return 24 * time.Hour
	}
	return d
}
