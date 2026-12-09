package runner

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/due"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/skill"
)

func budgetInstance(t *testing.T, timeoutMinutes int) *config.File {
	t.Helper()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	sc := cfg.Skills["heartbeat"]
	sc.Schedule = "*/15 * * * *"
	sc.TimeoutMinutes = timeoutMinutes
	cfg.Skills["heartbeat"] = sc
	return cfg
}

func TestTickBudget(t *testing.T) {
	cfg := budgetInstance(t, 30)
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)

	t.Setenv(JobDeadlineEnv, "")
	if why := TickBudget(cfg, "heartbeat", 3, now); why != "" {
		t.Fatalf("no deadline (a local run) never defers, got %q", why)
	}

	t.Setenv(JobDeadlineEnv, now.Add(20*time.Minute).Format(time.RFC3339))
	if why := TickBudget(cfg, "heartbeat", 0, now); why != "" {
		t.Fatalf("the first skill of a tick starts with what is left, got %q", why)
	}
	why := TickBudget(cfg, "heartbeat", 1, now)
	if !strings.HasPrefix(why, ledger.TickBudgetPrefix) || !strings.Contains(why, "30m0s timeout") {
		t.Fatalf("a later skill whose 30m timeout does not fit 17m must wait, got %q", why)
	}
	t.Setenv(JobDeadlineEnv, now.Add(40*time.Minute).Format(time.RFC3339))
	if why := TickBudget(cfg, "heartbeat", 1, now); why != "" {
		t.Fatalf("a skill that fits starts, got %q", why)
	}
	// Unix seconds work too; with under minRunBudget left even the first waits.
	t.Setenv(JobDeadlineEnv, "1791547320") // 2026-10-09T12:02:00Z
	if why := TickBudget(cfg, "heartbeat", 0, now); !strings.HasPrefix(why, ledger.TickBudgetPrefix) {
		t.Fatalf("2m left (less the post-run reserve) must defer the first skill too, got %q", why)
	}
}

func TestCapToJob(t *testing.T) {
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	t.Setenv(JobDeadlineEnv, "")
	if got, capped := capToJob(45*time.Minute, now); got != 45*time.Minute || capped {
		t.Fatalf("no deadline: %s %v", got, capped)
	}
	t.Setenv(JobDeadlineEnv, now.Add(20*time.Minute).Format(time.RFC3339))
	if got, capped := capToJob(45*time.Minute, now); got != 17*time.Minute || !capped {
		t.Fatalf("capped to %s (%v), want 17m: 20m left less the post-run reserve", got, capped)
	}
	if got, capped := capToJob(10*time.Minute, now); got != 10*time.Minute || capped {
		t.Fatalf("a budget that fits is left alone, got %s %v", got, capped)
	}
}

// A run started near the job deadline gets only what is left of the job.
func TestRunCapsTimeoutToJobDeadline(t *testing.T) {
	cfg := budgetInstance(t, 30)
	t.Setenv(JobDeadlineEnv, time.Now().Add(15*time.Minute).UTC().Format(time.RFC3339))
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: fake, Git: noopGit{}, Notify: skipNotify{},
	}); err != nil {
		t.Fatal(err)
	}
	if fake.last.MaxTime > 12*time.Minute || fake.last.MaxTime < 11*time.Minute {
		t.Fatalf("omp max time = %s, want about 12m (15m left less the post-run reserve)", fake.last.MaxTime)
	}
}

// A deferred skill is recorded as a policy skip and stays due for the next
// tick: the deferral moves no cron state.
func TestDeferForBudgetKeepsTheSkillDue(t *testing.T) {
	t.Parallel()
	cfg := budgetInstance(t, 30)
	now := time.Date(2026, 10, 9, 12, 1, 0, 0, time.UTC)
	dueNow := func() []string {
		list, err := skill.List(cfg.WorkspaceDir, cfg)
		if err != nil {
			t.Fatal(err)
		}
		st, err := ledger.New(cfg.WorkspaceDir).LoadCron()
		if err != nil {
			t.Fatal(err)
		}
		names, err := due.Skills(cfg, list, st, now)
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	if got := dueNow(); len(got) != 1 || got[0] != "heartbeat" {
		t.Fatalf("fixture: due = %v", got)
	}
	g := &pathCaptureGit{}
	rec, err := DeferForBudget(cfg, Options{Scheduled: true}, Deps{Git: g, Now: func() time.Time { return now }}, "heartbeat", ledger.TickBudgetPrefix+" deferred to the next tick: test")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != ledger.StatusCompleted || !ledger.IsPolicySkip(rec.Error) || rec.Publish != ledger.PublishSkipped {
		t.Fatalf("deferral record = %+v", rec)
	}
	if len(g.paths) != 1 || g.paths[0] != filepath.Join("memory", "events", rec.ID+".json") {
		t.Fatalf("the deferral record must be committed alone, staged %v", g.paths)
	}
	if got := dueNow(); len(got) != 1 || got[0] != "heartbeat" {
		t.Fatalf("a deferred skill must stay due, due = %v", got)
	}
}

// omp's --max-time counts whole seconds: a sub-second --timeout used to start
// the run and fail on omp's raw `Invalid --max-time value: "0s"`.
func TestParseRunTimeout(t *testing.T) {
	for _, bad := range []string{"900ms", "1ns", "0s", "-5m", "soon"} {
		if _, err := ParseRunTimeout(bad); err == nil {
			t.Fatalf("--timeout %s accepted", bad)
		}
	}
	if _, err := ParseRunTimeout("900ms"); err == nil || !strings.Contains(err.Error(), "shortest is 1s") {
		t.Fatalf("sub-second error = %v", err)
	}
	for in, want := range map[string]time.Duration{"1s": time.Second, "90m": 90 * time.Minute, "10h": 10 * time.Hour} {
		if d, err := ParseRunTimeout(in); err != nil || d != want {
			t.Fatalf("%s = %v, %v", in, d, err)
		}
	}
}
