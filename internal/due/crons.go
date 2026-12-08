package due

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// Actions workflow schedule. GitHub bills every tick of the instance
// workflow (at least two jobs, a whole minute each) even when nothing is
// due, so the workflow ticks only near the slots the enabled skills use
// rather than every few minutes. ActionsCrons is what `aeon secrets
// workflow` writes between the workflow's schedule markers.
const (
	// TickDelayMinutes puts each skill tick a few minutes after the slot, so
	// the slot has passed when run-due looks, and off the top of the hour,
	// when GitHub's cron queue is busiest and starts runs latest.
	TickDelayMinutes = 4
	// CatchUpHours is the longest planned gap between ticks. The catch-up
	// ticks pick up what no skill slot does: Telegram approvals, outbox sends,
	// lost-run retries, reactive `when` skills and run_latest_only catch-up,
	// and they are what still runs a skill whose own slot tick GitHub dropped.
	// It is hourly: GitHub drops or delays many cron ticks (a 3h grid plus
	// slot ticks on one instance fired about 1 tick in 3, hours late, while
	// its hourly `4 * * * *` fired every hour), and run-due runs any slot
	// missed within [scheduler] catch_up_hours on the next tick that arrives.
	CatchUpHours = 1
	// MaxTicksPerDay caps the generated schedule. Denser skill slots than
	// this get the old fixed quarter-hour tick, which run-due catches up from.
	MaxTicksPerDay = 96
)

// CatchUpCron is the schedule with no skill slots: only the catch-up ticks.
var CatchUpCron = catchUpCron()

func catchUpCron() string {
	if CatchUpHours == 1 {
		return fmt.Sprintf("%d * * * *", TickDelayMinutes)
	}
	return fmt.Sprintf("%d */%d * * *", TickDelayMinutes, CatchUpHours)
}

// denseCron is the schedule when the skill slots need more than
// MaxTicksPerDay ticks.
const denseCron = "*/15 * * * *"

// slotSampleDays is how far ahead each schedule is walked: a year, so a slot
// in a zone with daylight saving time is seen on both sides of the change.
// slotSampleMax bounds the walk for a schedule that fires every few minutes;
// its slots repeat daily, so the first ones already cover each minute of the
// day it uses.
const (
	slotSampleDays = 366
	slotSampleMax  = 20000
)

// ActionsCrons returns the GitHub cron lines (UTC) for the instance
// workflow: one tick TickDelayMinutes after each time of day an enabled skill
// that Actions schedules (RunsOn) is due, in [scheduler] timezone, plus a
// tick every CatchUpHours. A slot on some days only (a weekly skill, odd days)
// still gets a daily tick: run-due skips it on the other days. Skills with no
// cron schedule (on demand, reactive `when`, events) add nothing. now only
// anchors the walk; the result is the same on any day.
func ActionsCrons(cfg *config.File, skills []*skill.Skill, now time.Time) ([]string, error) {
	loc, err := time.LoadLocation(cfg.Scheduler.Timezone)
	if err != nil {
		return nil, fmt.Errorf("timezone %s: %w", cfg.Scheduler.Timezone, err)
	}
	owner, _ := Owner(cfg)
	ticks := map[int]bool{}
	for h := 0; h < 24; h += CatchUpHours {
		ticks[h*60+TickDelayMinutes] = true
	}
	start := now.In(loc).Truncate(time.Minute)
	end := start.AddDate(0, 0, slotSampleDays)
	for _, s := range skills {
		if !s.Enabled || s.When != "" || !RunsOn(s, "actions", owner) {
			continue
		}
		if s.Schedule == "" || s.Schedule == "workflow_dispatch" {
			continue
		}
		sched, err := scheduleParser.Parse(s.Schedule)
		if err != nil {
			// doctor reports it (ScheduleError); it is never due either.
			continue
		}
		t := start
		for i := 0; i < slotSampleMax; i++ {
			t = sched.Next(t)
			if t.IsZero() || t.After(end) {
				break
			}
			u := t.UTC()
			ticks[(u.Hour()*60+u.Minute()+TickDelayMinutes)%(24*60)] = true
		}
	}
	if len(ticks) > MaxTicksPerDay {
		return []string{denseCron}, nil
	}
	return cronLines(ticks), nil
}

// PlannedGap is the longest stretch between two ticks the cron lines plan,
// over the day after now (wrapping into the next day). Zero when the lines
// plan no tick at all. tickwatch caps its silence threshold with it, so ticks
// GitHub drops cannot raise the threshold along with the median gap.
func PlannedGap(crons []string, now time.Time) time.Duration {
	day := now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	var at []time.Time
	for _, c := range crons {
		sched, err := scheduleParser.Parse(c)
		if err != nil {
			continue
		}
		for t := sched.Next(day.Add(-time.Minute)); !t.IsZero() && t.Before(day.Add(24*time.Hour)); t = sched.Next(t) {
			at = append(at, t)
		}
	}
	if len(at) == 0 {
		return 0
	}
	sort.Slice(at, func(i, j int) bool { return at[i].Before(at[j]) })
	// the wrap: from the day's last tick to its first tick on the next day.
	longest := at[0].Add(24 * time.Hour).Sub(at[len(at)-1])
	for i := 1; i < len(at); i++ {
		if d := at[i].Sub(at[i-1]); d > longest {
			longest = d
		}
	}
	return longest
}

// TicksPerDay is how many times a day the cron lines fire together (a
// minute two lines share counts once), on the day after now. An unparseable
// line counts as none.
func TicksPerDay(crons []string, now time.Time) int {
	day := now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	seen := map[time.Time]bool{}
	for _, c := range crons {
		sched, err := scheduleParser.Parse(c)
		if err != nil {
			continue
		}
		for t := sched.Next(day.Add(-time.Minute)); !t.IsZero() && t.Before(day.Add(24*time.Hour)); t = sched.Next(t) {
			seen[t] = true
		}
	}
	return len(seen)
}

// cronLines writes minute-of-day ticks as few cron lines as it can: one per
// set of hours that share their minutes, ordered by first tick.
func cronLines(ticks map[int]bool) []string {
	hoursAt := map[int][]int{}
	for t := range ticks {
		hoursAt[t%60] = append(hoursAt[t%60], t/60)
	}
	type line struct {
		minutes, hours []int
	}
	byHours := map[string]*line{}
	for m, hs := range hoursAt {
		sort.Ints(hs)
		key := joinInts(hs)
		if byHours[key] == nil {
			byHours[key] = &line{hours: hs}
		}
		byHours[key].minutes = append(byHours[key].minutes, m)
	}
	lines := make([]*line, 0, len(byHours))
	for _, l := range byHours {
		sort.Ints(l.minutes)
		lines = append(lines, l)
	}
	sort.Slice(lines, func(a, b int) bool {
		ta := lines[a].hours[0]*60 + lines[a].minutes[0]
		tb := lines[b].hours[0]*60 + lines[b].minutes[0]
		return ta < tb
	})
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		out = append(out, joinInts(l.minutes)+" "+hourField(l.hours)+" * * *")
	}
	return out
}

// hourField is "*" for every hour, "*/n" for every nth hour from 0, else a
// list.
func hourField(hs []int) string {
	if len(hs) > 1 && hs[0] == 0 && 24%len(hs) == 0 {
		step := 24 / len(hs)
		every := true
		for i, h := range hs {
			if h != i*step {
				every = false
				break
			}
		}
		if every && step == 1 {
			return "*"
		}
		if every {
			return "*/" + strconv.Itoa(step)
		}
	}
	return joinInts(hs)
}

func joinInts(v []int) string {
	s := make([]string, len(v))
	for i, n := range v {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, ",")
}
