package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// followUpInstance is a two-skill instance: heartbeat (the parent, with the
// given delegate block) and worker (the child).
func followUpInstance(t *testing.T, delegate string) *config.File {
	t.Helper()
	root := t.TempDir()
	writeInstance(t, root)
	files := map[string]string{
		"skills/worker/skill.toml": "name = \"worker\"\nentrypoint = \"SKILL.md\"\nwrite_scope = \"own-memory\"\nmodel = \"small\"\ntools = [\"read\", \"write\"]\n",
		"skills/worker/SKILL.md":   "# worker\nDo the thing.\n",
	}
	for p, b := range files {
		path := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.OpenFile(filepath.Join(root, "aeon.toml"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("\n[skills.worker]\nenabled = true\nwrite_scope = \"own-memory\"\nmodel = \"small\"\n" + delegate + "\n")
	_ = f.Close()
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

const heartbeatDelegates = "[skills.heartbeat.delegate]\nskills = [\"worker\"]\nactions = [\"run\"]"

// skillsInvoker runs each skill's fake step by the SKILL.md it was given and
// records the order and prompts it saw.
type skillsInvoker struct {
	steps   map[string]func(req omp.Request) error
	ran     []string
	prompts map[string]string
}

func (s *skillsInvoker) Fake() {}

func (s *skillsInvoker) Run(_ context.Context, req omp.Request) (omp.Result, error) {
	name := filepath.Base(filepath.Dir(req.PromptFile))
	if req.NoTools && req.PromptFile == "" {
		return omp.Result{}, nil
	}
	s.ran = append(s.ran, name)
	if s.prompts == nil {
		s.prompts = map[string]string{}
	}
	s.prompts[name] = req.Prompt
	if step := s.steps[name]; step != nil {
		if err := step(req); err != nil {
			return omp.Result{}, err
		}
	}
	return omp.Result{Text: name + " done", Usage: omp.Usage{InputTokens: 1, OutputTokens: 1}}, nil
}

func writeFollowUp(body string) func(req omp.Request) error {
	return writeFollowUpFor("heartbeat", body)
}

// writeFollowUpFor is a fake step that writes parent's follow-up request.
func writeFollowUpFor(parent, body string) func(req omp.Request) error {
	return func(req omp.Request) error {
		path := filepath.Join(req.Workspace, FollowUpRel(parent))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		return os.WriteFile(path, []byte(body), 0o644)
	}
}

func childOf(t *testing.T, cfg *config.File, parent string) *ledger.Record {
	t.Helper()
	recs, err := ledger.New(cfg.WorkspaceDir).List()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.ParentRunID == parent {
			return r
		}
	}
	return nil
}

var fuQuiet = Options{NoGit: true, NoScore: true, NoNotify: true}

func TestFollowUpStartsChildAfterParent(t *testing.T) {
	t.Parallel()
	cfg := followUpInstance(t, heartbeatDelegates)
	inv := &skillsInvoker{steps: map[string]func(omp.Request) error{
		"heartbeat": writeFollowUp(`{"skill": "worker", "var": "draft the weekly report"}`),
	}}
	rec, err := runWith(t, cfg, inv, fuQuiet, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(inv.ran, ",") != "heartbeat,worker" {
		t.Fatalf("ran %v, want heartbeat then worker", inv.ran)
	}
	if rec.FollowUp == nil || rec.FollowUp.Skill != "worker" || rec.FollowUp.Error != "" {
		t.Fatalf("parent follow_up = %+v", rec.FollowUp)
	}
	child := childOf(t, cfg, rec.ID)
	if child == nil || child.Skill != "worker" || child.TriggerKind != "delegate" || child.Status != ledger.StatusCompleted {
		t.Fatalf("child record = %+v", child)
	}
	if !strings.Contains(inv.prompts["worker"], "draft the weekly report") {
		t.Fatalf("child prompt lacks the var: %q", inv.prompts["worker"])
	}
	if rec.Status != ledger.StatusCompleted {
		t.Fatalf("parent must finish before the child starts, status %q", rec.Status)
	}
}

func TestFollowUpRefusedWithoutDelegateRight(t *testing.T) {
	t.Parallel()
	cfg := followUpInstance(t, "[skills.heartbeat.delegate]\nskills = [\"digest\"]\nactions = [\"run\"]")
	inv := &skillsInvoker{steps: map[string]func(omp.Request) error{
		"heartbeat": writeFollowUp(`{"skill": "worker"}`),
	}}
	rec, err := runWith(t, cfg, inv, fuQuiet, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.ran) != 1 {
		t.Fatalf("ran %v, want only the parent", inv.ran)
	}
	if rec.FollowUp == nil || !strings.Contains(rec.FollowUp.Error, "may not delegate to worker") {
		t.Fatalf("follow_up = %+v, want the refusal recorded", rec.FollowUp)
	}
}

// TestFollowUpDisabledChildByOrigin: a scheduled run may not follow up with a
// skill the operator left disabled; the refusal is recorded and no child runs.
// A run started by hand may (issue #515).
func TestFollowUpDisabledChildByOrigin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		scheduled bool
		allowed   bool
	}{
		{"scheduled parent", true, false},
		{"hand-started parent", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := followUpInstance(t, heartbeatDelegates)
			w := cfg.Skill("worker")
			w.Enabled = false
			cfg.Skills["worker"] = w
			inv := &skillsInvoker{steps: map[string]func(omp.Request) error{
				"heartbeat": writeFollowUp(`{"skill": "worker"}`),
			}}
			opts := fuQuiet
			opts.Scheduled = tc.scheduled
			rec, err := runWith(t, cfg, inv, opts, nil)
			if err != nil {
				t.Fatal(err)
			}
			if rec.FollowUp == nil {
				t.Fatal("follow_up missing")
			}
			if !tc.allowed {
				if len(inv.ran) != 1 || childOf(t, cfg, rec.ID) != nil {
					t.Fatalf("ran %v, want only the parent and no child record", inv.ran)
				}
				if !strings.Contains(rec.FollowUp.Error, "skill worker is disabled; set [skills.worker] enabled = true to let heartbeat delegate to it") {
					t.Fatalf("follow_up = %+v, want the disabled refusal recorded", rec.FollowUp)
				}
				return
			}
			if strings.Join(inv.ran, ",") != "heartbeat,worker" || rec.FollowUp.Error != "" {
				t.Fatalf("ran %v follow_up %+v, want the child started", inv.ran, rec.FollowUp)
			}
		})
	}
}

func TestFollowUpIgnoresMalformedStaleAndUndeclared(t *testing.T) {
	t.Parallel()
	t.Run("malformed", func(t *testing.T) {
		cfg := followUpInstance(t, heartbeatDelegates)
		inv := &skillsInvoker{steps: map[string]func(omp.Request) error{
			"heartbeat": writeFollowUp(`{"skill": "worker", "action": "delete"}`),
		}}
		rec, _ := runWith(t, cfg, inv, fuQuiet, nil)
		if len(inv.ran) != 1 || rec.FollowUp == nil || rec.FollowUp.Error == "" {
			t.Fatalf("ran %v follow_up %+v, want an unknown field refused", inv.ran, rec.FollowUp)
		}
	})
	t.Run("stale", func(t *testing.T) {
		cfg := followUpInstance(t, heartbeatDelegates)
		if err := writeFollowUp(`{"skill": "worker"}`)(omp.Request{Workspace: cfg.WorkspaceDir}); err != nil {
			t.Fatal(err)
		}
		inv := &skillsInvoker{}
		rec, _ := runWith(t, cfg, inv, fuQuiet, nil)
		if len(inv.ran) != 1 || rec.FollowUp != nil {
			t.Fatalf("a request from an earlier run must not fire: ran %v follow_up %+v", inv.ran, rec.FollowUp)
		}
	})
	t.Run("no delegate block", func(t *testing.T) {
		cfg := followUpInstance(t, "")
		inv := &skillsInvoker{steps: map[string]func(omp.Request) error{
			"heartbeat": writeFollowUp(`{"skill": "worker"}`),
		}}
		rec, _ := runWith(t, cfg, inv, fuQuiet, nil)
		if len(inv.ran) != 1 || rec.FollowUp == nil || !strings.Contains(rec.FollowUp.Error, "declares no delegate targets") {
			t.Fatalf("ran %v follow_up %+v, want no child and the reason recorded", inv.ran, rec.FollowUp)
		}
	})
}

func TestFollowUpNeedsParentSuccess(t *testing.T) {
	t.Parallel()
	cfg := followUpInstance(t, heartbeatDelegates)
	inv := &skillsInvoker{steps: map[string]func(omp.Request) error{
		"heartbeat": func(req omp.Request) error {
			if err := writeFollowUp(`{"skill": "worker"}`)(req); err != nil {
				return err
			}
			return errors.New("provider exploded")
		},
	}}
	_, _ = runWith(t, cfg, inv, fuQuiet, nil)
	for _, r := range inv.ran {
		if r == "worker" {
			t.Fatalf("a failed parent must not start its follow-up: ran %v", inv.ran)
		}
	}
}

func TestFollowUpDoesNotChain(t *testing.T) {
	t.Parallel()
	cfg := followUpInstance(t, heartbeatDelegates+"\n\n[skills.worker.delegate]\nskills = [\"heartbeat\"]\nactions = [\"run\"]")
	inv := &skillsInvoker{steps: map[string]func(omp.Request) error{
		"heartbeat": writeFollowUp(`{"skill": "worker"}`),
		"worker": func(req omp.Request) error {
			path := filepath.Join(req.Workspace, FollowUpRel("worker"))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			return os.WriteFile(path, []byte(`{"skill": "heartbeat"}`), 0o644)
		},
	}}
	rec, err := runWith(t, cfg, inv, fuQuiet, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(inv.ran, ",") != "heartbeat,worker" {
		t.Fatalf("ran %v, want exactly one follow-up and no chain", inv.ran)
	}
	child := childOf(t, cfg, rec.ID)
	if child == nil || child.FollowUp == nil || !strings.Contains(child.FollowUp.Error, "only a top-level run") {
		t.Fatalf("child follow_up = %+v, want the refusal recorded", child)
	}
}

// TestFollowUpRepeatedRequestStartsAgain: a request with the same bytes as the
// last run's must still start a child. The file used to stay on disk, so an
// identical rewrite showed no change in the scope diff and was dropped with
// no child and no log.
func TestFollowUpRepeatedRequestStartsAgain(t *testing.T) {
	t.Parallel()
	cfg := followUpInstance(t, heartbeatDelegates)
	inv := &skillsInvoker{steps: map[string]func(omp.Request) error{
		"heartbeat": writeFollowUp(`{"skill": "worker", "var": "same"}`),
	}}
	for i := 0; i < 2; i++ {
		rec, err := runWith(t, cfg, inv, fuQuiet, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rec.FollowUp == nil || childOf(t, cfg, rec.ID) == nil {
			t.Fatalf("run %d: follow_up %+v, child %v; want the repeated request started", i+1, rec.FollowUp, childOf(t, cfg, rec.ID))
		}
	}
	if strings.Join(inv.ran, ",") != "heartbeat,worker,heartbeat,worker" {
		t.Fatalf("ran %v", inv.ran)
	}
	// A run that does not ask again leaves no request behind.
	inv.steps = nil
	rec, err := runWith(t, cfg, inv, fuQuiet, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rec.FollowUp != nil {
		t.Fatalf("a run that wrote no request recorded %+v", rec.FollowUp)
	}
	if _, err := os.Stat(filepath.Join(cfg.WorkspaceDir, FollowUpRel("heartbeat"))); !os.IsNotExist(err) {
		t.Fatalf("the earlier request is still on disk: %v", err)
	}
}

// TestFollowUpOutcomeNamesSkipsAndFailures: a follow-up child that was a policy
// skip or a failed skill also ends with status completed; the line printed for
// it must say which.
func TestFollowUpOutcomeNamesSkipsAndFailures(t *testing.T) {
	t.Parallel()
	no, yes := false, true
	for _, tc := range []struct {
		rec  ledger.Record
		want string
	}{
		{ledger.Record{Status: ledger.StatusCompleted, SkillSuccess: &yes}, "completed"},
		{ledger.Record{Status: ledger.StatusCompleted, SkillSuccess: &no, Error: "usage gate: anthropic 90% used, target 80% reserve 10%"}, "skipped: usage gate: anthropic 90% used, target 80% reserve 10%"},
		{ledger.Record{Status: ledger.StatusCompleted, SkillSuccess: &no, Error: "boom"}, "failed: boom"},
		{ledger.Record{Status: ledger.StatusPartial}, "partial"},
	} {
		if got := followUpOutcome(&tc.rec); got != tc.want {
			t.Fatalf("%+v: got %q, want %q", tc.rec, got, tc.want)
		}
	}
}
