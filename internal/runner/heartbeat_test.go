package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// TestHeartbeatWiringMapsConfig: the exported wiring carries the loop's config
// slice across verbatim and binds every run primitive, so the CLI and the TUI
// tick the same loop. It never calls the primitives (that would invoke omp).
func TestHeartbeatWiringMapsConfig(t *testing.T) {
	t.Parallel()
	cfg := &config.File{WorkspaceDir: t.TempDir()}
	cfg.Heartbeat.DefaultWakeMinutes = 42
	cfg.Heartbeat.DailyCostCapUSD = 1.5
	cfg.Channels.Telegram.Enabled = true
	tc, deps := HeartbeatWiring(cfg)
	if tc.DefaultWakeMinutes != 42 || tc.DailyCostCapUSD != 1.5 || !tc.TelegramEnabled || tc.SlackEnabled {
		t.Fatalf("tick config = %+v, want it mapped from cfg", tc)
	}
	if deps.Now == nil || deps.Run == nil || deps.Delegate == nil || deps.Spend == nil {
		t.Fatal("every tick dependency should be bound")
	}
	if spend, err := deps.Spend(); err != nil || spend != 0 {
		t.Fatalf("Spend on an empty ledger = %v, %v; want 0, nil", spend, err)
	}
}

// TestHeartbeatMonolithRunDoesNotNotify: the loop's monolith run writes its
// decision JSON as output, which is an internal record, not a message. With a
// channel and a notify grant set up, a tick's run must queue and send nothing
// and spend no notify action; a `share` decision is the only thing the loop
// sends.
func TestHeartbeatMonolithRunDoesNotNotify(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	for name, body := range map[string]string{
		"skills/monolith/skill.toml": "name = \"monolith\"\nentrypoint = \"SKILL.md\"\nwrite_scope = \"own-memory\"\nmodel = \"small\"\ntools = [\"read\", \"write\"]\n",
		"skills/monolith/SKILL.md":   "# monolith\nDecide.\n",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := notifyCfg(t, root)
	cfg.Skills["monolith"] = config.SkillConfig{Enabled: true}
	now := time.Now().UTC()
	n := &channelNotify{}
	_, deps := heartbeatWiring(cfg, Deps{OMP: &fakeOMP{text: `{"decision":"idle","reason":"nothing to do"}`}, Git: noopGit{}, Notify: n, Now: func() time.Time { return now }})
	rec, err := deps.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != ledger.StatusCompleted {
		t.Fatalf("monolith run status = %q (%s)", rec.Status, rec.Error)
	}
	if len(n.sent) != 0 {
		t.Fatalf("a tick's own run must not send, sent %+v", n.sent)
	}
	if items, _ := channels.ListOutbox(root); len(items) != 0 {
		t.Fatalf("a tick's own run must not queue an outbox item, got %+v", items)
	}
	if used := config.DailyUsed(root, "notify", now); used != 0 {
		t.Fatalf("a tick's own run must not spend a notify action, used %d", used)
	}
}

// monolithCfg is failCfg (a Telegram channel and a notify grant) with the
// heartbeat loop's monolith skill installed and enabled.
func monolithCfg(t *testing.T) *config.File {
	t.Helper()
	cfg := failCfg(t, "anthropic", "anthropic")
	for name, body := range map[string]string{
		"skills/monolith/skill.toml": "name = \"monolith\"\nentrypoint = \"SKILL.md\"\nwrite_scope = \"own-memory\"\nmodel = \"small\"\ntools = [\"read\", \"write\"]\n",
		"skills/monolith/SKILL.md":   "# monolith\nDecide.\n",
	} {
		mustWrite(t, filepath.Join(cfg.WorkspaceDir, name), body)
	}
	cfg.Skills["monolith"] = config.SkillConfig{Enabled: true}
	return cfg
}

// monolithTick runs one heartbeat tick's monolith run through the real wiring.
func monolithTick(t *testing.T, cfg *config.File, o omp.Invoker, n channels.Notifier, at time.Time) *ledger.Record {
	t.Helper()
	_, deps := heartbeatWiring(cfg, Deps{
		OMP: o, Git: noopGit{}, Notify: n,
		Now:          func() time.Time { return at },
		PickSelector: func(provider, tier string) string { return provider + "/model" },
	})
	rec, _ := deps.Run(context.Background())
	if rec == nil {
		t.Fatal("no record")
	}
	return rec
}

// monolithAlerts are the run failure alerts sent for the monolith skill.
func (r *recordNotify) monolithAlerts() []channels.Message {
	var out []channels.Message
	for _, m := range r.msgs {
		if m.ThreadKey == "monolith" && m.Severity == channels.Error {
			out = append(out, m)
		}
	}
	return out
}

// A tick's monolith run is quiet about its output, not about its failure: a
// run that failed or broke its write scope (so the loop skips the tick) still
// sends the operator the run failure alert, and a dead credential the provider
// alert. Before, NoNotify silenced both and the skipped tick only showed in the
// daemon log, the CLI and the TUI (#673).
func TestHeartbeatMonolithFailureStillAlerts(t *testing.T) {
	t.Run("failed", func(t *testing.T) {
		cfg := monolithCfg(t)
		n := &recordNotify{}
		rec := monolithTick(t, cfg, fails("omp exit 1: boom"), n, pauseNow)
		if rec.SkillSuccess == nil || *rec.SkillSuccess {
			t.Fatalf("want a failed run: %q", rec.Error)
		}
		a := n.monolithAlerts()
		if len(a) != 1 || len(n.msgs) != 1 {
			t.Fatalf("alerts = %d of %d sent, want the one failure alert", len(a), len(n.msgs))
		}
		wantContains(t, "title", a[0].Title, "monolith: failed ("+rec.ID+")")
		wantContains(t, "body", a[0].Body, "omp exit 1: boom")
	})
	t.Run("scope rejected", func(t *testing.T) {
		cfg := monolithCfg(t)
		n := &recordNotify{}
		o := &fakeOMP{text: `{"decision":"idle","reason":"nothing to do"}`, writeBad: filepath.Join(cfg.WorkspaceDir, "aeon.toml")}
		rec := monolithTick(t, cfg, o, n, pauseNow)
		wantViolations(t, rec, "modified:aeon.toml")
		a := n.monolithAlerts()
		if len(a) != 1 || len(n.msgs) != 1 {
			t.Fatalf("alerts = %d of %d sent, want the one failure alert", len(a), len(n.msgs))
		}
		wantContains(t, "title", a[0].Title, "monolith: failed ("+rec.ID+")")
		wantContains(t, "body", a[0].Body, "broke its write scope", "modified:aeon.toml")
	})
	t.Run("dead credential", func(t *testing.T) {
		cfg := failCfg(t, "openrouter", "openrouter")
		mc := monolithCfg(t)
		mc.OMP, mc.Cascade = cfg.OMP, cfg.Cascade
		n := &recordNotify{}
		monolithTick(t, mc, fails("401 Incorrect API key provided"), n, pauseNow)
		if got := len(n.alerts()); got != 1 {
			t.Fatalf("provider alerts = %d, want 1", got)
		}
	})
	t.Run("circuit opens", func(t *testing.T) {
		cfg := monolithCfg(t)
		n := &recordNotify{}
		for i := range 3 {
			monolithTick(t, cfg, fails("omp exit 1: boom"), n, pauseNow.Add(time.Duration(i)*time.Hour))
		}
		a := n.monolithAlerts()
		if len(a) != 2 {
			t.Fatalf("alerts = %d, want the first failure and the circuit opening", len(a))
		}
		wantContains(t, "title", a[1].Title, "monolith: paused for")
	})
	t.Run("no channel", func(t *testing.T) {
		cfg := monolithCfg(t)
		cfg.Channels.Telegram.Enabled = false
		n := &recordNotify{}
		monolithTick(t, cfg, fails("omp exit 1: boom"), n, pauseNow)
		if len(n.msgs) != 0 {
			t.Fatalf("an instance with no channel sent %d messages", len(n.msgs))
		}
		if items, _ := channels.ListOutbox(cfg.WorkspaceDir); len(items) != 0 {
			t.Fatalf("an instance with no channel queued %d alerts", len(items))
		}
	})
}

// addWorker installs an enabled worker skill that parent may start as a
// follow-up child.
func addWorker(t *testing.T, cfg *config.File, parent string) {
	t.Helper()
	for name, body := range map[string]string{
		"skills/worker/skill.toml": "name = \"worker\"\nentrypoint = \"SKILL.md\"\nwrite_scope = \"own-memory\"\nmodel = \"small\"\ntools = [\"read\", \"write\"]\n",
		"skills/worker/SKILL.md":   "# worker\nDo the thing.\n",
	} {
		mustWrite(t, filepath.Join(cfg.WorkspaceDir, name), body)
	}
	cfg.Skills["worker"] = config.SkillConfig{Enabled: true}
	sc := cfg.Skills[parent]
	sc.Delegate = config.SkillDelegate{Skills: []string{"worker"}, Actions: []string{"run"}}
	cfg.Skills[parent] = sc
}

// thread are the messages sent under one thread key, split into errors (the
// failure alerts) and the rest (a run's own result).
func (r *recordNotify) thread(key string) (errs, rest []channels.Message) {
	for _, m := range r.msgs {
		switch {
		case m.ThreadKey != key:
		case m.Severity == channels.Error:
			errs = append(errs, m)
		default:
			rest = append(rest, m)
		}
	}
	return errs, rest
}

// workerStep is a monolith tick that asks for a worker follow-up, and the
// worker run that answers it with err (nil succeeds).
func workerStep(err error) *skillsInvoker {
	return &skillsInvoker{steps: map[string]func(omp.Request) error{
		"monolith": writeFollowUpFor("monolith", `{"skill": "worker", "var": "go"}`),
		"worker":   func(omp.Request) error { return err },
	}}
}

// A follow-up child the tick's monolith run asks for through
// output/monolith/followup.json is a worker like the loop's act child, so it
// notifies the same way: a failure sends the run failure alert, a dead
// credential the provider alert, a failure streak the circuit-open alert, and
// a success its own result. Before, it inherited the monolith's NoNotify and
// all of it was silent. The monolith's own run still sends nothing.
func TestHeartbeatFollowUpChildNotifies(t *testing.T) {
	t.Run("failed", func(t *testing.T) {
		cfg := monolithCfg(t)
		addWorker(t, cfg, "monolith")
		n := &recordNotify{}
		rec := monolithTick(t, cfg, workerStep(errors.New("omp exit 1: boom")), n, pauseNow)
		child := childOf(t, cfg, rec.ID)
		if child == nil || child.SkillSuccess == nil || *child.SkillSuccess {
			t.Fatalf("want a failed follow-up child, got %+v", child)
		}
		errs, rest := n.thread("worker")
		if len(errs) != 1 || len(rest) != 0 || len(n.msgs) != 1 {
			t.Fatalf("worker alerts = %d, results = %d, of %d sent; want the one failure alert", len(errs), len(rest), len(n.msgs))
		}
		wantContains(t, "title", errs[0].Title, "worker: failed ("+child.ID+")")
		wantContains(t, "body", errs[0].Body, "omp exit 1: boom")
	})
	t.Run("dead credential", func(t *testing.T) {
		cfg := failCfg(t, "openrouter", "openrouter")
		mc := monolithCfg(t)
		mc.OMP, mc.Cascade = cfg.OMP, cfg.Cascade
		addWorker(t, mc, "monolith")
		n := &recordNotify{}
		rec := monolithTick(t, mc, workerStep(errors.New("401 Incorrect API key provided")), n, pauseNow)
		if childOf(t, mc, rec.ID) == nil {
			t.Fatal("the follow-up child did not run")
		}
		if got := len(n.alerts()); got != 1 {
			t.Fatalf("provider alerts = %d, want 1", got)
		}
	})
	t.Run("circuit opens", func(t *testing.T) {
		cfg := monolithCfg(t)
		addWorker(t, cfg, "monolith")
		n := &recordNotify{}
		for i := range 3 {
			monolithTick(t, cfg, workerStep(errors.New("omp exit 1: boom")), n, pauseNow.Add(time.Duration(i)*time.Hour))
		}
		errs, _ := n.thread("worker")
		if len(errs) != 2 {
			t.Fatalf("worker alerts = %d, want the first failure and the circuit opening", len(errs))
		}
		wantContains(t, "title", errs[1].Title, "worker: paused for")
	})
	t.Run("succeeded", func(t *testing.T) {
		cfg := monolithCfg(t)
		addWorker(t, cfg, "monolith")
		n := &recordNotify{}
		rec := monolithTick(t, cfg, workerStep(nil), n, pauseNow)
		child := childOf(t, cfg, rec.ID)
		if child == nil || child.SkillSuccess == nil || !*child.SkillSuccess {
			t.Fatalf("want a successful follow-up child, got %+v", child)
		}
		errs, rest := n.thread("worker")
		if len(errs) != 0 || len(rest) != 1 || len(n.msgs) != 1 {
			t.Fatalf("worker alerts = %d, results = %d, of %d sent; want only the worker's result", len(errs), len(rest), len(n.msgs))
		}
		if mErrs, mRest := n.thread("monolith"); len(mErrs)+len(mRest) != 0 {
			t.Fatal("the monolith's own run must stay silent")
		}
	})
	t.Run("no channel", func(t *testing.T) {
		cfg := monolithCfg(t)
		cfg.Channels.Telegram.Enabled = false
		addWorker(t, cfg, "monolith")
		n := &recordNotify{}
		rec := monolithTick(t, cfg, workerStep(errors.New("omp exit 1: boom")), n, pauseNow)
		if childOf(t, cfg, rec.ID) == nil {
			t.Fatal("the follow-up child did not run")
		}
		if len(n.msgs) != 0 {
			t.Fatalf("an instance with no channel sent %d messages", len(n.msgs))
		}
		if items, _ := channels.ListOutbox(cfg.WorkspaceDir); len(items) != 0 {
			t.Fatalf("an instance with no channel queued %d items", len(items))
		}
	})
}
