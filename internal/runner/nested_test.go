package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/langfuse"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/nested"
	"github.com/aeonfun/aeon-next/internal/omp"
)

func loadInstance(t *testing.T) *config.File {
	t.Helper()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func envValue(env []string, key string) string {
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			return v
		}
	}
	return ""
}

// scanner-recall's shape: the parent skill's shell runs a whole `aeon run`
// in a throwaway sub-workspace. The nested run reports to the parent, so its
// spend lands in the parent's usage (cost_usd, the caps) and its stream in the
// parent's trace, and it is never handed more than the parent's cost bound.
func TestNestedRunRollsIntoItsParent(t *testing.T) {
	parent := loadInstance(t)
	parent.Scheduler.MaxRunCostUSD = 20
	sub := loadInstance(t)
	childStream := []byte(`{"type":"turn_start"}` + "\n" +
		`{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-5","stopReason":"stop","content":[{"type":"text","text":"HEARTBEAT_OK"}],"usage":{"input":10,"output":5,"cost":{"total":2.5}}}}` + "\n")
	var child *ledger.Record
	var childLimits omp.Limits
	childOMP := &fakeOMP{text: "HEARTBEAT_OK", cost: 2.5, rawJSONL: childStream}
	parentOMP := &fakeOMP{text: "HEARTBEAT_OK", cost: 0.25, inspect: func(req omp.Request) error {
		file := envValue(req.ExtraEnv, nested.EnvFile)
		if !filepath.IsAbs(file) || !strings.HasPrefix(file, parent.WorkspaceDir) {
			t.Fatalf("report file = %q, want an absolute path in the parent's run dir", file)
		}
		if got := envValue(req.ExtraEnv, nested.EnvMaxCost); got != "20" {
			t.Fatalf("parent cost bound = %q, want 20", got)
		}
		if req.ExtraCost == nil || req.ExtraCost() != 0 {
			t.Fatal("the parent's meter must start with no nested spend")
		}
		// What the skill's shell does: run the engine in another workspace
		// with the env the parent handed it.
		t.Setenv(nested.EnvFile, file)
		t.Setenv(nested.EnvMaxCost, envValue(req.ExtraEnv, nested.EnvMaxCost))
		var err error
		child, err = Run(context.Background(), sub, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
			OMP: childOMP, Git: noopGit{}, Notify: skipNotify{},
			Now: func() time.Time { return time.Date(2026, 10, 16, 12, 5, 0, 0, time.UTC) },
		})
		childLimits = childOMP.last.Limits
		os.Unsetenv(nested.EnvFile)
		os.Unsetenv(nested.EnvMaxCost)
		if err != nil {
			t.Fatalf("nested run: %v", err)
		}
		if got := req.ExtraCost(); got != 2.5 {
			t.Fatalf("the parent's meter sees %v of nested spend, want 2.5", got)
		}
		return nil
	}}
	rec, err := Run(context.Background(), parent, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: parentOMP, Git: noopGit{}, Notify: skipNotify{},
		Now: func() time.Time { return time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if childLimits.MaxCostUSD != 20 {
		t.Fatalf("nested run cost bound = %v, want the parent's 20", childLimits.MaxCostUSD)
	}
	if len(rec.NestedRuns) != 1 || rec.NestedRuns[0].RunID != child.ID || rec.NestedRuns[0].Skill != "heartbeat" {
		t.Fatalf("nested runs = %+v, want the child %s", rec.NestedRuns, child.ID)
	}
	if got := rec.Usage.CostUSD; got < 2.75-1e-9 || got > 2.75+1e-9 {
		t.Fatalf("parent cost = %v, want 2.75 (0.25 own + 2.5 nested)", got)
	}
	if got := ledger.SpendSince([]*ledger.Record{rec}, rec.CreatedAt, ledger.CostList); got < 2.75-1e-9 {
		t.Fatalf("the daily cap reads %v for this run, want the nested spend in it", got)
	}
	// Saved for the trace, under the parent's run dir.
	ns := langfuse.ReadNested(parent.WorkspaceDir, rec.ID)
	if len(ns) != 1 || len(ns[0].Attempts) != 1 || !strings.Contains(string(ns[0].Attempts[0].Raw), "HEARTBEAT_OK") {
		t.Fatalf("nested trace input = %+v", ns)
	}
	spans := (&langfuse.Client{Environment: "test"}).BuildRun(langfuse.Run{Record: rec, Nested: ns})
	var agent bool
	for _, s := range spans {
		if s.Name == "nested run: heartbeat" {
			agent = true
		}
	}
	if !agent {
		t.Fatal("the parent's trace has no span for the nested run")
	}
	// The nested run's own workspace keeps nothing of the parent.
	if _, err := os.Stat(filepath.Join(sub.WorkspaceDir, ".aeon", child.ID, nested.FileName)); err == nil {
		t.Fatal("a nested run with no nested runs of its own wrote a report file")
	}
}

// A run in the parent's own workspace (a delegated child) is counted by that
// workspace's ledger already; reporting it too would count it twice.
func TestParentReportIgnoresTheSameWorkspace(t *testing.T) {
	cfg := loadInstance(t)
	runDir := filepath.Join(cfg.WorkspaceDir, ".aeon", "run_parent")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(nested.EnvFile, filepath.Join(runDir, nested.FileName))
	if got := parentReport(cfg); got != "" {
		t.Fatalf("report = %q, want none inside the run's own workspace", got)
	}
	other := t.TempDir()
	t.Setenv(nested.EnvFile, filepath.Join(other, nested.FileName))
	if got := parentReport(cfg); got == "" {
		t.Fatal("a parent in another workspace must be reported to")
	}
	t.Setenv(nested.EnvFile, "relative/"+nested.FileName)
	if got := parentReport(cfg); got != "" {
		t.Fatalf("report = %q, want a relative path refused", got)
	}
}

func TestNestedLimitsNeverExceedTheParents(t *testing.T) {
	t.Setenv(nested.EnvMaxCost, "5")
	if got := nestedLimits(omp.Limits{}, "/p/nested.jsonl").MaxCostUSD; got != 5 {
		t.Fatalf("unbounded child = %v, want the parent's 5", got)
	}
	if got := nestedLimits(omp.Limits{MaxCostUSD: 2}, "/p/nested.jsonl").MaxCostUSD; got != 2 {
		t.Fatalf("tighter child bound = %v, want its own 2", got)
	}
	if got := nestedLimits(omp.Limits{MaxCostUSD: 9}, "").MaxCostUSD; got != 9 {
		t.Fatalf("not nested = %v, want its own 9", got)
	}
	t.Setenv(nested.EnvMaxCost, "NaN")
	if got := nestedLimits(omp.Limits{MaxCostUSD: 9}, "/p/nested.jsonl").MaxCostUSD; got != 9 {
		t.Fatalf("bad parent bound = %v, want it ignored", got)
	}
}
