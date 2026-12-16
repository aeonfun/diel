package due

import (
	"time"

	"github.com/robfig/cron/v3"
)

// allHours is the Hour bit set of a schedule that fires every hour.
const allHours = uint64(1)<<24 - 1

// parseSchedule parses a 5-field cron line for the scheduler. A schedule that
// names fixed hours (like "30 1 * * *") is read as wall-clock times, once per
// day across daylight saving changes: on the night the clock goes back, the
// repeated hour runs it once (the first time that hour comes), and on the night
// the clock goes forward, a slot in the skipped hour runs at the same minutes
// one hour later instead of being lost. A schedule with every hour (like
// "0 * * * *" or "*/5 * * * *") follows real elapsed time, so it keeps running
// through the repeated hour.
func parseSchedule(spec string) (cron.Schedule, error) {
	sched, err := scheduleParser.Parse(spec)
	if err != nil {
		return nil, err
	}
	if s, ok := sched.(*cron.SpecSchedule); ok && s.Hour&allHours != allHours {
		return wallClock{spec: s}, nil
	}
	return sched, nil
}

// wallClock runs a fixed-hour cron spec on wall-clock time in the location of
// the time it is asked about.
type wallClock struct{ spec *cron.SpecSchedule }

func (w wallClock) Next(t time.Time) time.Time {
	loc := t.Location()
	// Walk the spec on a clock with no daylight saving (UTC carrying the same
	// wall-clock fields), then put each wall time back in loc. time.Date picks
	// the first of a repeated wall time, so the repeat maps to a time at or
	// before t and is passed over. The walk starts one hour before t's wall
	// time: on the night the clock goes forward, a slot in the skipped hour
	// (02:30) runs at 03:30, so asked from 03:10 the 02:30 wall slot is still
	// ahead; starting at 03:10 would pass it and land on the next day. Slots
	// that come out at or before t are passed over by the r.After(t) check.
	naive := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC).Add(-time.Hour)
	for i := 0; i < 1000; i++ {
		naive = w.spec.Next(naive)
		if naive.IsZero() {
			return time.Time{}
		}
		r := time.Date(naive.Year(), naive.Month(), naive.Day(), naive.Hour(), naive.Minute(), 0, 0, loc)
		// A wall time in the hour the clock skips can come back earlier on
		// the clock than asked for (02:30 -> 01:30); move it past the gap so
		// it lands that much after (03:30).
		if wall := time.Date(r.Year(), r.Month(), r.Day(), r.Hour(), r.Minute(), 0, 0, time.UTC); wall.Before(naive) {
			r = r.Add(naive.Sub(wall))
		}
		if r.After(t) {
			return r
		}
	}
	return time.Time{}
}
