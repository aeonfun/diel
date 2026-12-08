package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/aeonfun/aeon-next/internal/due"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/skill"
)

const circuitUsage = "usage: aeon circuit [status] | aeon circuit reset <skill> [--no-git]"

// cmdCircuit shows the skills with a failure streak, and which of them the
// circuit breaker has paused, and ends one streak once the operator fixed its
// cause, so the skill's next due slot runs instead of waiting out the pause.
func cmdCircuit(args []string) int {
	status := len(args) == 0 || (args[0] == "status" && len(args) == 1)
	var pos []string
	var set map[string]bool
	if !status {
		var err error
		if pos, set, err = splitArgs(args[1:], "--no-git"); err != nil || args[0] != "reset" || len(pos) != 1 {
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
			}
			fmt.Fprintln(os.Stderr, circuitUsage)
			return 2
		}
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	now := time.Now().UTC()
	store := ledger.New(cfg.WorkspaceDir)
	failN, pause := due.Circuit(cfg)
	if status {
		cron, err := store.LoadCron()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		names := make([]string, 0, len(cron))
		for name, e := range cron {
			if e.ConsecutiveFails > 0 {
				names = append(names, name)
			}
		}
		if len(names) == 0 {
			fmt.Println("no skill has a failure streak")
			return 0
		}
		sort.Strings(names)
		for _, name := range names {
			e := cron[name]
			state := fmt.Sprintf("opens at %d", failN)
			if e.ConsecutiveFails >= failN && e.LastFailed != nil {
				state = "pause over"
				if until := e.LastFailed.Add(pause); now.Before(until) {
					state = "paused until " + until.Format("2006-01-02 15:04 MST")
				}
			}
			fmt.Printf("%s: %d failed in a row, %s\n", name, e.ConsecutiveFails, state)
		}
		return 0
	}
	name := pos[0]
	if !skill.ValidName(name) {
		fmt.Fprintf(os.Stderr, "invalid skill name %q\n", name)
		return 2
	}
	noGit := set["--no-git"]
	// A run rewrites cron-state when it ends, and the run guard restores it
	// around every omp call: hold the run lock so the reset is not undone.
	return underRunLock(cfg.WorkspaceDir, "circuit", 1, func() int {
		cron, err := store.LoadCron()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if cron[name].ConsecutiveFails == 0 {
			// A removed skill can still hold a streak to clear; with none,
			// a name no skill folder has is a typo.
			if _, err := os.Stat(filepath.Join(cfg.WorkspaceDir, "skills", name)); err != nil {
				fmt.Fprintf(os.Stderr, "unknown skill %q (aeon skills lists them)\n", name)
				return 1
			}
			fmt.Printf("%s has no failure streak\n", name)
			return 0
		}
		paths, err := store.ResetCircuit(name, now)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Printf("%s circuit reset; its next due slot runs\n", name)
		if noGit {
			return 0
		}
		committed, err := (gitpub.Git{}).Commit(cfg.WorkspaceDir, paths, "aeon: circuit reset "+name)
		if err != nil {
			fmt.Fprintln(os.Stderr, "commit:", err)
			return 1
		}
		if committed {
			fmt.Println("committed; run `aeon sync` so an Actions runner sees it")
		}
		return 0
	})
}
