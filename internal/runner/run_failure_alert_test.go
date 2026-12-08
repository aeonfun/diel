package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// failureAlerts are the run failure alerts (alertRunFailure) among the
// messages sent: Error severity, threaded under the skill.
func (r *recordNotify) failureAlerts() []channels.Message {
	var out []channels.Message
	for _, m := range r.msgs {
		if m.ThreadKey == "heartbeat" && m.Severity == channels.Error {
			out = append(out, m)
		}
	}
	return out
}

// setHeartbeatManifest replaces the heartbeat skill's skill.toml.
func setHeartbeatManifest(t *testing.T, cfg *config.File, extra string) {
	t.Helper()
	body := "name = \"heartbeat\"\nentrypoint = \"SKILL.md\"\nwrite_scope = \"own-memory\"\nmodel = \"small\"\ntools = [\"read\", \"write\"]\n" + extra
	if err := os.WriteFile(filepath.Join(cfg.WorkspaceDir, "skills", "heartbeat", "skill.toml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A scheduled run that starts and fails on a non-provider error alerts once,
// on the first failure of the streak, with the error and where to look. The
// next failures stay quiet until the streak opens the circuit breaker, which
// sends one more alert saying the skill is paused and for how long (#470).
func TestRunFailureAlertsOncePerStreakAndWhenTheCircuitOpens(t *testing.T) {
	cfg := failCfg(t, "anthropic", "anthropic")
	n := &recordNotify{}
	rec := runFail(t, cfg, fails("omp exit 1: boom"), n, pauseNow, true)
	if rec.SkillSuccess == nil || *rec.SkillSuccess || consecutiveFails(t, cfg) != 1 {
		t.Fatalf("want a counted failure: error=%q fails=%d", rec.Error, consecutiveFails(t, cfg))
	}
	a := n.failureAlerts()
	if len(a) != 1 {
		t.Fatalf("alerts after the first failure = %d, want 1", len(a))
	}
	wantContains(t, "title", a[0].Title, "heartbeat: failed ("+rec.ID+")")
	wantContains(t, "body", a[0].Body, "omp exit 1: boom", "aeon trace "+rec.ID, "aeon run heartbeat")

	runFail(t, cfg, fails("omp exit 1: boom"), n, pauseNow.Add(time.Hour), true)
	if got := len(n.failureAlerts()); got != 1 {
		t.Fatalf("alerts after the second failure = %d, want still 1", got)
	}
	rec = runFail(t, cfg, fails("omp exit 1: boom"), n, pauseNow.Add(2*time.Hour), true)
	a = n.failureAlerts()
	if len(a) != 2 {
		t.Fatalf("alerts once the circuit opens = %d, want 2", len(a))
	}
	wantContains(t, "title", a[1].Title, "heartbeat: paused for 6h")
	wantContains(t, "body", a[1].Body, "after 3 failed runs in a row", rec.ID, "omp exit 1: boom")

	// A fourth failure (the circuit closing and failing again) is not news.
	runFail(t, cfg, fails("omp exit 1: boom"), n, pauseNow.Add(9*time.Hour), true)
	if got := len(n.failureAlerts()); got != 2 {
		t.Fatalf("alerts after a fourth failure = %d, want still 2", got)
	}
	// A success ends the streak, so the next failure is news again.
	runFail(t, cfg, fails(), n, pauseNow.Add(10*time.Hour), true)
	runFail(t, cfg, fails("omp exit 1: boom"), n, pauseNow.Add(11*time.Hour), true)
	if got := len(n.failureAlerts()); got != 3 {
		t.Fatalf("alerts after a recovery and a new failure = %d, want 3", got)
	}
	if q, _ := channels.ListOutbox(cfg.WorkspaceDir); len(q) != 0 {
		t.Fatalf("delivered alerts must leave the outbox: %d queued", len(q))
	}
}

// A run skipped before omp starts (a missing secret) is a failure the operator
// must fix, and the alert says which secret and where it goes.
func TestPreflightSkipAlertsWithTheFix(t *testing.T) {
	cfg := failCfg(t, "anthropic", "anthropic")
	t.Setenv("ALERT_TEST_SECRET", "")
	setHeartbeatManifest(t, cfg, "secrets = [\"ALERT_TEST_SECRET\"]\n")
	n := &recordNotify{}
	o := fails()
	rec := runFail(t, cfg, o, n, pauseNow, true)
	if o.calls != 0 || !strings.HasPrefix(rec.Error, "missing required secrets:") {
		t.Fatalf("calls=%d error=%q, want a pre-flight skip", o.calls, rec.Error)
	}
	a := n.failureAlerts()
	if len(a) != 1 {
		t.Fatalf("alerts = %d, want 1", len(a))
	}
	wantContains(t, "title", a[0].Title, "heartbeat: skipped ("+rec.ID+")")
	wantContains(t, "body", a[0].Body, "ALERT_TEST_SECRET", ".aeon/daemon.env", "aeon run heartbeat")
}

// A medium-risk skill skipped for a missing grant names the capability and
// the grant to add.
func TestMissingGrantSkipNamesTheGrant(t *testing.T) {
	cfg := failCfg(t, "anthropic", "anthropic")
	setHeartbeatManifest(t, cfg, "risk = \"medium\"\ncapabilities = [\"external_api\"]\n")
	n := &recordNotify{}
	rec := runFail(t, cfg, fails(), n, pauseNow, true)
	if !strings.HasPrefix(rec.Error, missingGrantsPrefix) {
		t.Fatalf("error = %q, want a missing-grant skip", rec.Error)
	}
	a := n.failureAlerts()
	if len(a) != 1 {
		t.Fatalf("alerts = %d, want 1", len(a))
	}
	wantContains(t, "body", a[0].Body, "external_api", `[grants.heartbeat] capabilities = ["external_api"]`)
}

// A policy skip (here a provider rate limit) is not a skill failure and is not
// alerted; neither is a failed run the operator started at the terminal, or a
// scheduled one run with --no-notify.
func TestRunFailureAlertSkipsPolicySkipsAndAttendedRuns(t *testing.T) {
	cfg := failCfg(t, "openrouter", "openrouter")
	n := &recordNotify{}
	runFail(t, cfg, fails("429 Too Many Requests"), n, pauseNow, true)
	if got := len(n.failureAlerts()); got != 0 {
		t.Fatalf("a policy skip alerted: %d", got)
	}

	cfg = failCfg(t, "anthropic", "anthropic")
	runFail(t, cfg, fails("omp exit 1: boom"), n, pauseNow, false)
	if got := len(n.failureAlerts()); got != 0 {
		t.Fatalf("an operator's own run alerted: %d", got)
	}

	cfg = failCfg(t, "anthropic", "anthropic")
	rec, _ := Run(context.Background(), cfg, Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: fails("omp exit 1: boom"), Git: noopGit{}, Notify: n,
		Now:          func() time.Time { return pauseNow },
		PickSelector: func(provider, tier string) string { return provider + "/model" },
	})
	if rec == nil || consecutiveFails(t, cfg) != 1 {
		t.Fatal("want a counted failure")
	}
	if got := len(n.failureAlerts()); got != 0 {
		t.Fatalf("a --no-notify run alerted: %d", got)
	}
}

// A dead credential is the provider alert's to report; the run failure alert
// does not repeat it.
func TestRunFailureAlertLeavesProviderFailuresToTheProviderAlert(t *testing.T) {
	cfg := failCfg(t, "openrouter", "openrouter")
	n := &recordNotify{}
	runFail(t, cfg, fails("401 Incorrect API key provided"), n, pauseNow, true)
	if got := len(n.alerts()); got != 1 {
		t.Fatalf("provider alerts = %d, want 1", got)
	}
	if got := len(n.failureAlerts()); got != 0 {
		t.Fatalf("run failure alerts = %d, want 0", got)
	}
}

// --no-notify (any caller but the heartbeat loop) still silences both alerts:
// a scheduled run on a dead credential or with a scope break sends nothing.
func TestNoNotifyRunSendsNoFailureAlert(t *testing.T) {
	for name, o := range map[string]*seqOMP{
		"dead credential": fails("401 Incorrect API key provided"),
		"failed":          fails("omp exit 1: boom"),
	} {
		t.Run(name, func(t *testing.T) {
			cfg := failCfg(t, "openrouter", "openrouter")
			n := &recordNotify{}
			rec, _ := Run(context.Background(), cfg, Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoScore: true, NoNotify: true}, Deps{
				OMP: o, Git: noopGit{}, Notify: n,
				Now:          func() time.Time { return pauseNow },
				PickSelector: func(provider, tier string) string { return provider + "/model" },
			})
			if rec == nil || rec.SkillSuccess == nil || *rec.SkillSuccess {
				t.Fatal("want a failed run")
			}
			if len(n.msgs) != 0 {
				t.Fatalf("a --no-notify run sent %d messages", len(n.msgs))
			}
		})
	}
}

// A follow-up child of a --no-notify run inherits the silence: a child that
// failed sends no failure alert, and one that succeeded sends no result.
func TestNoNotifyRunFollowUpChildSendsNothing(t *testing.T) {
	for name, err := range map[string]error{
		"failed":    errors.New("omp exit 1: boom"),
		"succeeded": nil,
	} {
		t.Run(name, func(t *testing.T) {
			cfg := failCfg(t, "anthropic", "anthropic")
			addWorker(t, cfg, "heartbeat")
			inv := &skillsInvoker{steps: map[string]func(omp.Request) error{
				"heartbeat": writeFollowUp(`{"skill": "worker", "var": "go"}`),
				"worker":    func(omp.Request) error { return err },
			}}
			n := &recordNotify{}
			rec, _ := Run(context.Background(), cfg, Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoScore: true, NoNotify: true}, Deps{
				OMP: inv, Git: noopGit{}, Notify: n,
				Now:          func() time.Time { return pauseNow },
				PickSelector: func(provider, tier string) string { return provider + "/model" },
			})
			if rec == nil {
				t.Fatal("no record")
			}
			child := childOf(t, cfg, rec.ID)
			if child == nil || child.SkillSuccess == nil || *child.SkillSuccess != (err == nil) {
				t.Fatalf("want a %s follow-up child, got %+v", name, child)
			}
			if len(n.msgs) != 0 {
				t.Fatalf("a --no-notify run's child sent %d messages", len(n.msgs))
			}
			if items, _ := channels.ListOutbox(cfg.WorkspaceDir); len(items) != 0 {
				t.Fatalf("a --no-notify run's child queued %d items", len(items))
			}
		})
	}
}
