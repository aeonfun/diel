package providerpause

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	// Claude's subscription error carries the window's reset as a unix time
	// after a bar: "Claude AI usage limit reached|1759856400".
	barEpoch = regexp.MustCompile(`\|(\d{10})(?:\D|$)`)
	// Codex's usage_limit_reached body: "resets_at": 1759856400 or
	// "resets_in_seconds": 3600.
	jsonEpoch   = regexp.MustCompile(`resets?_at"?\s*[:=]\s*"?(\d{10})(?:\D|$)`)
	jsonSeconds = regexp.MustCompile(`resets?_in_seconds"?\s*[:=]\s*"?(\d+)(?:\D|$)`)
	// omp, when the provider's wait is longer than it retries for: "Provider
	// requested 1800000ms wait, exceeds retry.maxDelayMs".
	requestedWait = regexp.MustCompile(`requested (\d+)ms wait`)
	// "resets at 2026-10-07T15:00:00Z".
	isoReset = regexp.MustCompile(`(?i)resets?\s+(?:at\s+|on\s+)?(\d{4}-\d{2}-\d{2}[t ]\d{2}:\d{2}(?::\d{2})?(?:\.\d+)?(?:z|[+-]\d{2}:?\d{2})?)`)
	// Claude Code: "Your limit will reset at 3pm (America/New_York)" and
	// "5-hour limit reached - resets 3:30pm".
	clockReset = regexp.MustCompile(`(?i)resets?\s+(?:at\s+)?(\d{1,2})(?::(\d{2}))?\s*(am|pm)\b(?:\s*\(([A-Za-z_]+(?:/[A-Za-z_+-]+)*)\))?`)
)

// Until is when a pause for a failure of class should end: the reset time the
// error text names when it names one in the future (a subscription window's
// end), else now plus RetryAfter. It is never more than maxPause away; a
// credential failure always takes the class default.
func Until(errText, class string, now time.Time) time.Time {
	if class != AuthInvalid && class != AuthMissing {
		if t, ok := resetAt(errText, now); ok {
			if d := t.Sub(now); d < minPause {
				return now.Add(minPause)
			} else if d > maxPause {
				return now.Add(maxPause)
			}
			return t
		}
	}
	return now.Add(RetryAfter(errText, class))
}

// resetAt reads a reset time from a provider error, if it names one after now.
func resetAt(s string, now time.Time) (time.Time, bool) {
	epoch := func(v string) (time.Time, bool) {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return time.Time{}, false
		}
		return time.Unix(n, 0).UTC(), true
	}
	var t time.Time
	var ok bool
	if m := barEpoch.FindStringSubmatch(s); m != nil {
		t, ok = epoch(m[1])
	} else if m := jsonEpoch.FindStringSubmatch(s); m != nil {
		t, ok = epoch(m[1])
	} else if m := jsonSeconds.FindStringSubmatch(s); m != nil {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil && n < int64(maxPause/time.Second)*2 {
			t, ok = now.Add(time.Duration(n)*time.Second), true
		}
	} else if m := requestedWait.FindStringSubmatch(s); m != nil {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil && n < int64(maxPause/time.Millisecond)*2 {
			t, ok = now.Add(time.Duration(n)*time.Millisecond), true
		}
	} else if m := isoReset.FindStringSubmatch(s); m != nil {
		t, ok = parseISO(m[1])
	} else if m := clockReset.FindStringSubmatch(s); m != nil {
		t, ok = nextClock(m[1], m[2], m[3], m[4], now)
	}
	if !ok || !t.After(now) {
		return time.Time{}, false
	}
	return t, true
}

func parseISO(v string) (time.Time, bool) {
	v = strings.ToUpper(strings.Replace(v, " ", "T", 1))
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05Z0700", "2006-01-02T15:04Z07:00", "2006-01-02T15:04:05", "2006-01-02T15:04"} {
		if t, err := time.Parse(layout, v); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// nextClock is the next time the wall clock in zone (UTC when none is named or
// it is unknown) reads hour:minute am/pm after now.
func nextClock(hour, minute, ampm, zone string, now time.Time) (time.Time, bool) {
	h, err := strconv.Atoi(hour)
	if err != nil || h < 1 || h > 12 {
		return time.Time{}, false
	}
	m := 0
	if minute != "" {
		if m, err = strconv.Atoi(minute); err != nil || m > 59 {
			return time.Time{}, false
		}
	}
	h %= 12
	if strings.EqualFold(ampm, "pm") {
		h += 12
	}
	loc := time.UTC
	if zone != "" {
		if l, err := time.LoadLocation(zone); err == nil {
			loc = l
		}
	}
	local := now.In(loc)
	t := time.Date(local.Year(), local.Month(), local.Day(), h, m, 0, 0, loc)
	if !t.After(now) {
		t = t.AddDate(0, 0, 1)
	}
	return t.UTC(), true
}
