package tui

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/due"
	"github.com/aeonfun/aeon-next/internal/health"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/runner"
	"github.com/aeonfun/aeon-next/internal/skill"
)

func Screen(cfg *config.File) (string, error) {
	store := ledger.New(cfg.WorkspaceDir)
	list, err := store.List()
	if err != nil {
		return "", err
	}
	skills, err := skill.List(cfg.WorkspaceDir, cfg)
	if err != nil {
		return "", err
	}
	cron, _ := store.LoadCron()
	names, _ := due.Skills(cfg, skills, cron, time.Now().UTC())
	var b strings.Builder
	b.WriteString("Aeon Next\n")
	b.WriteString("due: ")
	if len(names) == 0 {
		b.WriteString("(none)")
	} else {
		b.WriteString(strings.Join(names, ", "))
	}
	b.WriteByte('\n')
	on := 0
	for _, s := range skills {
		if s.Enabled {
			on++
		}
	}
	b.WriteString(fmt.Sprintf("skills %d enabled / %d  provider %s\n", on, len(skills), cfg.OMP.Provider))
	b.WriteString("recent:\n")
	recent := list[:min(len(list), 8)]
	// The full id, so it can be pasted into trace, logs or react.
	idW := 0
	for _, r := range recent {
		idW = max(idW, len(r.ID))
	}
	n := 0
	for _, r := range recent {
		ok := "-"
		if r.SkillSuccess != nil && *r.SkillSuccess {
			ok = "ok"
		} else if r.SkillSuccess != nil {
			ok = "no"
		}
		b.WriteString(fmt.Sprintf("  %-*s %-16s %-12s %s\n", idW, r.ID, r.Skill, r.Status, ok))
		n++
	}
	if n == 0 {
		b.WriteString("  (no runs)\n")
	}
	// Rank, not Refresh: a redraw only reads. The ranking files are rewritten
	// on the explicit [h]ealth key, as the full TUI reads health without writing.
	rows := health.Rank(list, cron)
	if len(rows) > 0 {
		b.WriteString("health: " + strings.TrimSpace(strings.Split(health.Markdown(rows), "\n")[0]) + "\n")
	}
	b.WriteString("r <skill> run  ·  d/s redraw  ·  l last run  ·  h health  ·  q quit\n")
	return b.String(), nil
}

func Loop(cfg *config.File, in io.Reader, out io.Writer) error {
	sc := bufio.NewScanner(in)
	for {
		screen, err := Screen(cfg)
		if err != nil {
			return err
		}
		fmt.Fprint(out, screen)
		fmt.Fprint(out, "> ")
		if !sc.Scan() {
			return sc.Err()
		}
		line := strings.TrimSpace(sc.Text())
		cmd, arg, _ := strings.Cut(line, " ")
		cmd = strings.ToLower(cmd)
		arg = strings.TrimSpace(arg)
		switch cmd {
		case "q", "quit", "exit":
			return nil
		case "d", "due":
			continue
		case "s", "status":
			continue
		case "h", "health":
			// ranking.* is saved only under the run lock: a run in flight
			// would fail its scope check for files it never wrote.
			var rows []health.Row
			_, release, ok, err := runner.AcquireRunLockToken(cfg.WorkspaceDir, time.Now())
			if err == nil && ok {
				rows, err = health.Refresh(cfg.WorkspaceDir)
				release()
			} else if err == nil {
				rows, err = health.Compute(cfg.WorkspaceDir)
			}
			if err != nil {
				fmt.Fprintln(out, err)
				continue
			}
			fmt.Fprint(out, health.Markdown(rows))
		case "l", "logs":
			list, err := ledger.New(cfg.WorkspaceDir).List()
			if err != nil || len(list) == 0 {
				fmt.Fprintln(out, "no runs")
				continue
			}
			fmt.Fprintln(out, list[0].ID, list[0].Skill, list[0].Status)
			if list[0].Error != "" {
				fmt.Fprintln(out, list[0].Error)
			}
		case "r", "run":
			if arg == "" {
				fmt.Fprintln(out, "usage: r <skill>")
				continue
			}
			lockToken, release, ok, err := runner.AcquireRunLockToken(cfg.WorkspaceDir, time.Now())
			if err != nil {
				fmt.Fprintln(out, err)
				continue
			}
			if !ok {
				fmt.Fprintln(out, "run lock held by another run; try again shortly")
				continue
			}
			stopRenew := runner.StartLockRenewal(cfg.WorkspaceDir, lockToken)
			rec, err := runner.Run(context.Background(), cfg, runner.Options{Skill: arg}, runner.Defaults())
			stopRenew()
			release()
			if rec != nil {
				fmt.Fprintf(out, "%s %s %s\n", rec.ID, rec.Status, rec.Error)
			}
			if err != nil {
				fmt.Fprintln(out, err)
			}
		case "":
		default:
			fmt.Fprintln(out, "unknown command")
		}
	}
}
