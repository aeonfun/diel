package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/runner"
)

const usageCmdUsage = "usage: aeon usage [--since 7d|24h|30d|2w] [--by skill|provider|model|day] [--json]"

// cmdUsage prints token, cost and subscription usage folded from the ledger:
// one row per skill (or provider, model, day) for runs completed in the window,
// with a totals row. It reads the run records only; nothing calls omp.
func cmdUsage(args []string) int {
	since := 7 * 24 * time.Hour
	by := "skill"
	asJSON := false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; a {
		case "--json":
			asJSON = true
		case "--since", "--by":
			if i+1 >= len(args) {
				fmt.Fprintf(os.Stderr, "%s needs a value\n%s\n", a, usageCmdUsage)
				return 2
			}
			i++
			if a == "--by" {
				by = args[i]
				continue
			}
			d, err := parseSince(args[i])
			if err != nil {
				fmt.Fprintf(os.Stderr, "%v\n%s\n", err, usageCmdUsage)
				return 2
			}
			since = d
		default:
			fmt.Fprintf(os.Stderr, "unknown flag %s\n%s\n", a, usageCmdUsage)
			return 2
		}
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	store := ledger.New(cfg.WorkspaceDir)
	recs, bad, err := store.ListWithErrors()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// On stderr, so --json stays one document.
	if w := store.BadRecordsWarning(bad); w != "" {
		fmt.Fprintln(os.Stderr, "warning: "+w+" (their usage is not counted)")
	}
	loc := runner.Zone(cfg.Scheduler.Timezone)
	rep, err := ledger.BuildUsageReport(recs, time.Now().In(loc).Add(-since), by, loc)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n%s\n", err, usageCmdUsage)
		return 2
	}
	if asJSON {
		raw, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Println(string(raw))
		return 0
	}
	fmt.Print(rep.Text())
	return 0
}

// parseSince reads a lookback window: a whole number of days ("7d") or weeks
// ("2w"), or any Go duration ("24h", "90m").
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
		return 0, fmt.Errorf("--since %q: want a window like 7d, 24h or 30d", s)
	}
	return d, nil
}
