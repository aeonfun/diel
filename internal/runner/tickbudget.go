package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// JobDeadlineEnv names when an Actions tick's skills must be done (RFC 3339 or
// Unix seconds). The workflow sets it to the job's start plus its timeout, less
// a margin for the steps that publish after the run. Unset (a local run) means
// no tick budget.
const JobDeadlineEnv = "AEON_JOB_DEADLINE"

// postRunReserve is what a run needs after omp exits, inside the job deadline:
// scoring, notifying, committing and pushing.
const postRunReserve = 3 * time.Minute

// MaxSkillTimeout caps a skill's run budget from aeon.toml or skill.toml. Only
// an explicit --timeout goes past it.
const MaxSkillTimeout = 120 * time.Minute

// MinRunTimeout is the shortest --timeout a run takes: omp's --max-time
// counts whole seconds, so anything shorter reached it as an invalid "0s"
// and the run failed on a raw omp usage error.
const MinRunTimeout = time.Second

// ParseRunTimeout reads a --timeout value: a Go duration of at least
// MinRunTimeout. The error is the plain message the CLI and TUI print.
func ParseRunTimeout(val string) (time.Duration, error) {
	d, err := time.ParseDuration(val)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("--timeout %q: want a positive duration (e.g. 90m, 10h)", val)
	}
	if d < MinRunTimeout {
		return 0, fmt.Errorf("--timeout %q: too short, the shortest is %s (e.g. 30s, 90m)", val, MinRunTimeout)
	}
	return d, nil
}

// Env a run's omp child gets with its own budget, so a skill sizes its work to
// the real limit rather than a number written into its SKILL.md: the deadline
// (RFC 3339, UTC) and the whole budget in minutes. Per-run values go in the env,
// never the prompt, so the system prompt stays byte-stable.
const (
	RunDeadlineEnv       = "AEON_RUN_DEADLINE"
	RunTimeoutMinutesEnv = "AEON_RUN_TIMEOUT_MINUTES"
)

// minRunBudget is the least time a run is started with. With less left, the
// skill waits for the next tick instead of starting to be cut off at once.
const minRunBudget = 2 * time.Minute

// JobDeadline reads JobDeadlineEnv; ok is false when it is unset or unreadable.
func JobDeadline() (time.Time, bool) {
	v := strings.TrimSpace(os.Getenv(JobDeadlineEnv))
	if v == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, true
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
		return time.Unix(n, 0).UTC(), true
	}
	return time.Time{}, false
}

// SkillTimeout is the run budget for sk: the --timeout flag, else the
// [skills.<name>] override, else skill.toml, else the default, capped at
// MaxSkillTimeout.
func SkillTimeout(cfg *config.File, sk *skill.Skill, flag time.Duration) time.Duration {
	if flag > 0 {
		return flag
	}
	var t time.Duration
	if ov := cfg.Skill(sk.Name).TimeoutMinutes; ov > 0 {
		t = time.Duration(ov) * time.Minute
	} else if sk.TimeoutMinutes > 0 {
		t = time.Duration(sk.TimeoutMinutes) * time.Minute
	} else {
		t = 10 * time.Minute
		if sk.Model == "small" {
			t = 5 * time.Minute
		}
	}
	return min(t, MaxSkillTimeout)
}

// capToJob shrinks a run's budget so the run, and the work after it, ends
// before the job deadline. capped is false when the budget was left alone.
func capToJob(maxTime time.Duration, now time.Time) (time.Duration, bool) {
	dl, ok := JobDeadline()
	if !ok {
		return maxTime, false
	}
	left := max(dl.Sub(now)-postRunReserve, minRunBudget)
	if left >= maxTime {
		return maxTime, false
	}
	return left.Truncate(time.Second), true
}

// TickBudget decides whether the named skill may start in this Actions job,
// given how many skills the tick already started. It returns "" to start it,
// or why it waits for the next tick. The first skill of a tick always starts
// while the job has minRunBudget to give it (its timeout is then capped to what
// is left), so a skill longer than the whole budget still runs. A later one
// starts only when its whole timeout fits.
func TickBudget(cfg *config.File, name string, started int, now time.Time) string {
	dl, ok := JobDeadline()
	if !ok {
		return ""
	}
	left := dl.Sub(now) - postRunReserve
	if left < minRunBudget {
		return fmt.Sprintf("%s deferred to the next tick: %s left in this Actions job", ledger.TickBudgetPrefix, max(dl.Sub(now), 0).Round(time.Second))
	}
	if started == 0 {
		return ""
	}
	sk, err := skill.Load(cfg.WorkspaceDir, name, cfg.Skill(name))
	if err != nil {
		// Run reports the load error itself.
		return ""
	}
	if t := SkillTimeout(cfg, sk, 0); t > left {
		return fmt.Sprintf("%s deferred to the next tick: its %s timeout does not fit the %s left in this Actions job", ledger.TickBudgetPrefix, t, left.Round(time.Second))
	}
	return ""
}

// DeferForBudget records that a due skill was not started because the tick ran
// out of time (reason from TickBudget). The record is a policy skip that the
// cron rollup ignores, so the skill stays due for the next tick and nothing
// counts against it. It is committed so the next tick's checkout has it; the
// workflow's publish step pushes it.
func DeferForBudget(cfg *config.File, opts Options, deps Deps, name, reason string) (*ledger.Record, error) {
	deps = deps.withDefaults()
	if !skill.ValidName(name) {
		return nil, fmt.Errorf("invalid skill name %q", name)
	}
	now := deps.Now()
	store := ledger.New(cfg.WorkspaceDir)
	kind := "manual"
	if opts.Scheduled {
		kind = "schedule"
	}
	rec := &ledger.Record{
		ID:           ledger.NewID(name, now),
		Skill:        name,
		Status:       ledger.StatusCompleted,
		Executor:     Executor(),
		TriggerKind:  kind,
		Provider:     auth.CanonicalProvider(cfg.OMP.Provider),
		SkillSuccess: ledger.Bool(false),
		Publish:      ledger.PublishSkipped,
		Notify:       ledger.NotifySkipped,
		ScoreStatus:  ledger.ScoreSkipped,
		Error:        reason,
		CreatedAt:    now,
		CompletedAt:  &now,
	}
	rec.ActionsRunID, rec.ActionsRunAttempt = actionsRun()
	if err := store.Save(rec); err != nil {
		return rec, err
	}
	if !opts.NoGit {
		if _, err := deps.Git.Commit(cfg.WorkspaceDir, []string{filepath.Join("memory", "events", rec.ID+".json")}, fmt.Sprintf("aeon: defer %s %s", name, rec.ID)); err != nil {
			return rec, err
		}
	}
	return rec, nil
}

// actionsRun is the Actions run and attempt this process belongs to, or zeros
// off Actions.
func actionsRun() (id int64, attempt int) {
	if !onActions() {
		return 0, 0
	}
	id, _ = strconv.ParseInt(strings.TrimSpace(os.Getenv("GITHUB_RUN_ID")), 10, 64)
	attempt, _ = strconv.Atoi(strings.TrimSpace(os.Getenv("GITHUB_RUN_ATTEMPT")))
	return id, attempt
}
