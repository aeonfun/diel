package tui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/runner"
)

// usageWindow is how far back the /usage overlay looks by default, the CLI's.
const usageWindow = "7d"

const usageSlashUsage = "usage: /usage [skill|provider|model|day] [--since 7d|24h|2w]"

// parseUsageArgs reads `/usage [by] [--since W]`: the grouping (skill by
// default) and the lookback window, both checked here so a bad one is an error
// line instead of an overlay that only shows the error.
func parseUsageArgs(args []string) (by, since string, err error) {
	by, since = "skill", usageWindow
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--since":
			if i+1 >= len(args) {
				return "", "", fmt.Errorf("--since needs a window; %s", usageSlashUsage)
			}
			i++
			since = args[i]
		case strings.HasPrefix(a, "--since="):
			since = strings.TrimPrefix(a, "--since=")
		case a == "skill" || a == "provider" || a == "model" || a == "day":
			by = a
		default:
			return "", "", fmt.Errorf("unknown argument %s; %s", a, usageSlashUsage)
		}
	}
	if _, err := parseSince(since); err != nil {
		return "", "", fmt.Errorf("%v; %s", err, usageSlashUsage)
	}
	return by, since, nil
}

// parseSince reads a lookback window the way the CLI's usage --since does: a
// whole number of days ("7d") or weeks ("2w"), or any Go duration ("24h").
func parseSince(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	for suffix, unit := range map[string]time.Duration{"d": 24 * time.Hour, "w": 7 * 24 * time.Hour} {
		if n, ok := strings.CutSuffix(s, suffix); ok {
			v, err := strconv.Atoi(n)
			if err != nil || v <= 0 {
				return 0, fmt.Errorf("--since %q: want a positive count like 7d", s)
			}
			return time.Duration(v) * unit, nil
		}
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("--since %q: want a window like 7d, 24h or 2w", s)
	}
	return d, nil
}

// loadUsage renders the CLI's `usage` report for the window since (as
// parseSince reads it), grouped by skill, provider, model or day. It is a pure
// ledger read, so it is safe on the overlay goroutine.
func loadUsage(cfg *config.File, by, since string) string {
	if cfg == nil {
		return errStyle.Render("no config")
	}
	window, err := parseSince(since)
	if err != nil {
		return errStyle.Render(err.Error())
	}
	recs, err := ledger.New(cfg.WorkspaceDir).List()
	if err != nil {
		return errStyle.Render("list runs: " + err.Error())
	}
	loc := runner.Zone(cfg.Scheduler.Timezone)
	rep, err := ledger.BuildUsageReport(recs, time.Now().In(loc).Add(-window), by, loc)
	if err != nil {
		return errStyle.Render(err.Error())
	}
	return rep.Text()
}
