package runner

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/sandbox"
)

// delegateFixture is an instance where monolith may delegate a run to heartbeat.
func delegateFixture(t *testing.T) (*config.File, *ledger.Store, *fakeOMP, Deps, time.Time) {
	t.Helper()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["monolith"] = config.SkillConfig{
		Delegate: config.SkillDelegate{Skills: []string{"heartbeat"}, Actions: []string{"run"}},
	}
	now := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	deps := Deps{OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return now }}
	return cfg, ledger.New(root), fake, deps, now
}

// TestDelegateRefusesParentNotInFlight: a parent the caller merely names (an old
// finished run of a skill with broad delegate rights) cannot lend its rights.
// Only the engine, delegating for a run it just finished, may name one.
func TestDelegateRefusesParentNotInFlight(t *testing.T) {
	t.Parallel()
	cfg, store, fake, deps, now := delegateFixture(t)
	done := now.Add(-time.Hour)
	old := &ledger.Record{ID: "run_old", Skill: "monolith", Status: ledger.StatusCompleted, SkillSuccess: ledger.Bool(true), CreatedAt: done, CompletedAt: &done}
	if err := store.Save(old); err != nil {
		t.Fatal(err)
	}
	_, err := Delegate(context.Background(), cfg, "run_old", "heartbeat", DelegateOptions{Action: "run"}, deps)
	if err == nil || !strings.Contains(err.Error(), "in flight") {
		t.Fatalf("a finished parent must be refused, got %v", err)
	}
	if fake.calls != 0 {
		t.Fatalf("no child may run, calls=%d", fake.calls)
	}

	rec, err := Delegate(context.Background(), cfg, "run_old", "heartbeat", DelegateOptions{Action: "run", EngineParent: true}, deps)
	if err != nil {
		t.Fatalf("the engine delegating for its own finished run must pass: %v", err)
	}
	if rec == nil || rec.ParentRunID != "run_old" {
		t.Fatalf("child edge missing: %+v", rec)
	}
}

// TestDelegateRefusesForeignCaller: inside a run, the parent must be the run
// that asks (its id comes from RunIDEnv), even when the named one is running.
func TestDelegateRefusesForeignCaller(t *testing.T) {
	t.Parallel()
	cfg, store, fake, deps, now := delegateFixture(t)
	if err := store.Save(&ledger.Record{ID: "run_parent", Skill: "monolith", Status: ledger.StatusRunning, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	_, err := Delegate(context.Background(), cfg, "run_parent", "heartbeat", DelegateOptions{Action: "run", CallerRunID: "run_other"}, deps)
	if err == nil || !strings.Contains(err.Error(), "not the calling run") {
		t.Fatalf("a parent other than the caller must be refused, got %v", err)
	}
	if fake.calls != 0 {
		t.Fatalf("no child may run, calls=%d", fake.calls)
	}
	if _, err := Delegate(context.Background(), cfg, "run_parent", "heartbeat", DelegateOptions{Action: "run", CallerRunID: "run_parent"}, deps); err != nil {
		t.Fatalf("the calling run as parent must pass: %v", err)
	}
}

// TestDelegateRefusesParentWaitingOnChild: a running child cannot name its
// waiting parent (still running too) to borrow the parent's rights.
func TestDelegateRefusesParentWaitingOnChild(t *testing.T) {
	t.Parallel()
	cfg, store, fake, deps, now := delegateFixture(t)
	if err := store.Save(&ledger.Record{ID: "run_parent", Skill: "monolith", Status: ledger.StatusRunning, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(&ledger.Record{ID: "run_kid", Skill: "digest", Status: ledger.StatusRunning, ParentRunID: "run_parent", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	_, err := Delegate(context.Background(), cfg, "run_parent", "heartbeat", DelegateOptions{Action: "run"}, deps)
	if err == nil || !strings.Contains(err.Error(), "innermost") {
		t.Fatalf("a parent with a child in flight must be refused, got %v", err)
	}
	if fake.calls != 0 {
		t.Fatalf("no child may run, calls=%d", fake.calls)
	}
}

// TestDelegateRefusesParentPastDeadline: a run left "running" past its deadline
// (crashed, not yet reconciled) is not in flight.
func TestDelegateRefusesParentPastDeadline(t *testing.T) {
	t.Parallel()
	cfg, store, _, deps, now := delegateFixture(t)
	dead := now.Add(-time.Minute)
	if err := store.Save(&ledger.Record{ID: "run_parent", Skill: "monolith", Status: ledger.StatusRunning, CreatedAt: now.Add(-time.Hour), Deadline: &dead}); err != nil {
		t.Fatal(err)
	}
	_, err := Delegate(context.Background(), cfg, "run_parent", "heartbeat", DelegateOptions{Action: "run"}, deps)
	if err == nil || !strings.Contains(err.Error(), "deadline") {
		t.Fatalf("a parent past its deadline must be refused, got %v", err)
	}
}

// TestRunExportsRunIDToChild: the omp child gets its own run id, which is what
// `aeon delegate` inside the run checks the parent against.
func TestRunExportsRunIDToChild(t *testing.T) {
	t.Parallel()
	cfg, _, fake, deps, _ := delegateFixture(t)
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if want := RunIDEnv + "=" + rec.ID; !slices.Contains(fake.last.ExtraEnv, want) {
		t.Fatalf("omp env %v lacks %s", fake.last.ExtraEnv, want)
	}
}

// TestDelegateInheritsParentSandbox: a child the live, sandboxed calling run
// starts runs in that sandbox instead of nesting a second one (macOS refuses
// it), and says so on its record. A parent the caller only names, an
// unsandboxed parent, or a process the probe finds unsandboxed applies its own.
func TestDelegateInheritsParentSandbox(t *testing.T) {
	pinned := sandbox.Nested
	t.Cleanup(func() { sandbox.Nested = pinned })
	cases := []struct {
		name          string
		parentSandbox string
		caller        string
		nested        bool
		inherit       bool
	}{
		{"sandboxed calling parent", "macos", "run_parent", true, true},
		{"caller outside the run", "macos", "", true, false},
		{"unsandboxed parent", "", "run_parent", true, false},
		{"probe finds no sandbox", "macos", "run_parent", false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg, store, fake, deps, now := delegateFixture(t)
			sandbox.Nested = func() bool { return c.nested }
			var skillCall *omp.Request
			fake.inspect = func(r omp.Request) error {
				if skillCall == nil {
					skillCall = &r
				}
				return nil
			}
			if err := store.Save(&ledger.Record{ID: "run_parent", Skill: "monolith", Status: ledger.StatusRunning, Sandbox: c.parentSandbox, CreatedAt: now}); err != nil {
				t.Fatal(err)
			}
			rec, err := Delegate(context.Background(), cfg, "run_parent", "heartbeat", DelegateOptions{Action: "run", CallerRunID: c.caller}, deps)
			if err != nil {
				t.Fatal(err)
			}
			inherited := rec.Sandbox == "inherited from parent run run_parent"
			if inherited != c.inherit {
				t.Fatalf("inherited = %v, want %v (record sandbox %q)", inherited, c.inherit, rec.Sandbox)
			}
			if c.inherit && (skillCall == nil || skillCall.SandboxProfile != "" || !strings.Contains(skillCall.AppendSys, "inside a macOS sandbox")) {
				t.Fatalf("an inherited sandbox launches omp bare and still tells the skill: %+v", skillCall)
			}
		})
	}
}
