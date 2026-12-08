package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// GrantUsageFile is the workspace-relative path of the per-grant daily action
// counters that gate max_daily_actions: a flat JSON object mapping
// "<grant>:<YYYY-MM-DD UTC>" to the number of actions taken that day.
const GrantUsageFile = "memory/grant-usage.json"

func grantUsagePath(workspace string) string {
	return filepath.Join(workspace, filepath.FromSlash(GrantUsageFile))
}

func DailyUsed(workspace, grant string, now time.Time) int {
	if workspace == "" || grant == "" {
		return 0
	}
	raw, err := os.ReadFile(grantUsagePath(workspace))
	if err != nil {
		return 0
	}
	var m map[string]int
	if json.Unmarshal(raw, &m) != nil {
		return 0
	}
	return m[grant+":"+now.UTC().Format("2006-01-02")]
}

func IncrDaily(workspace, grant string, now time.Time) error {
	if workspace == "" || grant == "" {
		return nil
	}
	path := grantUsagePath(workspace)
	m := map[string]int{}
	if raw, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(raw, &m); err != nil {
			// Corrupt counter file: the stored counts are unrecoverable. Reset to a
			// fresh map so the daily cap re-establishes from this run. Refusing to
			// rewrite would leave the file poisoned and disable the cap for good.
			m = map[string]int{}
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("read grant-usage.json: %w", err)
	}
	key := grant + ":" + now.UTC().Format("2006-01-02")
	m[key]++
	return writeUsage(workspace, m)
}

// MergeDailyUsage writes the merge of two versions of the grant counters, as a
// git conflict on them leaves them (a local daemon and an Actions run each used
// a grant from the same base). base is the common ancestor's copy, nil when
// there is none (both sides created the record, so nothing on either side
// predates the fork). For each counter the merge is base plus each side's
// increment over base, so an action counted on either side still counts
// against max_daily_actions. An increment below zero (a side lost counts: it
// deleted the record, or IncrDaily reset a corrupt one) counts as zero, which
// keeps every counter at or above both sides: over-counting only throttles a
// grant, under-counting would let it run past its cap. A copy that is missing
// or does not parse counts as empty, as DailyUsed reads it. The record has no
// pruning and no fields besides the counters, so every key on any side is
// kept.
func MergeDailyUsage(workspace string, base, ours, theirs []byte) error {
	b, o, t := parseUsage(base), parseUsage(ours), parseUsage(theirs)
	m := map[string]int{}
	for _, side := range []map[string]int{b, o, t} {
		for k := range side {
			m[k] = b[k] + max(0, o[k]-b[k]) + max(0, t[k]-b[k])
		}
	}
	return writeUsage(workspace, m)
}

// parseUsage reads one copy of the counters; a copy that is missing or does
// not parse is empty.
func parseUsage(raw []byte) map[string]int {
	m := map[string]int{}
	if json.Unmarshal(raw, &m) != nil {
		return map[string]int{}
	}
	return m
}

// writeUsage stores the counters: indented JSON with a trailing newline,
// atomically, so an interrupted write never leaves a corrupt record that the
// next IncrDaily would reset to zero.
func writeUsage(workspace string, m map[string]int) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return ledger.WriteFileAtomic(grantUsagePath(workspace), append(raw, '\n'), 0o644)
}

func NearRenewal(sub Subscription, now time.Time, window time.Duration) bool {
	if strings.TrimSpace(sub.RenewalDate) == "" {
		return false
	}
	// Interpret the renewal wall-clock in the subscription's own zone (§4): a
	// renewal at 00:00 America/Toronto is not 00:00 UTC. Fall back to UTC only if
	// the zone is unset or unloadable (Load validates a configured one).
	loc := time.UTC
	if tz := strings.TrimSpace(sub.Timezone); tz != "" {
		if l, err := time.LoadLocation(tz); err == nil {
			loc = l
		}
	}
	day, err := time.ParseInLocation("2006-01-02", sub.RenewalDate, loc)
	if err != nil {
		return false
	}
	hm := "00:00"
	if strings.TrimSpace(sub.RenewalTime) != "" {
		hm = sub.RenewalTime
	}
	tod, err := time.Parse("15:04", hm)
	if err != nil {
		tod, err = time.Parse("15:04:05", hm)
	}
	when := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, loc)
	if err == nil {
		when = time.Date(day.Year(), day.Month(), day.Day(), tod.Hour(), tod.Minute(), tod.Second(), 0, loc)
	}
	if when.Before(now) {
		return false
	}
	if window <= 0 {
		window = 72 * time.Hour
	}
	return when.Sub(now) <= window
}
