package runner

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// codexCyberRefusal is the Codex refusal a follow-up sc-audit child hit on
// an audit instance.
const codexCyberRefusal = "omp exit 1: Codex error event: This content was flagged for possible cybersecurity risk. If this seems wrong, try rephrasing your request. Otherwise, confirm that the access_programs.cyber parameter is set to the appropriate tier, and note that some cybersecurity requests are still limited, even when Daybreak is on. (code=cyber_policy)"

// followUpAlertCfg is followUpInstance with Telegram on, a notify grant and
// refusals opted into the cascade, as on the audit instance.
func followUpAlertCfg(t *testing.T) *config.File {
	t.Helper()
	t.Setenv("GITHUB_ACTIONS", "")
	cfg := followUpInstance(t, heartbeatDelegates)
	cfg.Channels.Telegram.Enabled = true
	cfg.Grants = map[string]config.Grant{"notify": {Capabilities: []string{"sends_notifications"}}}
	cfg.Cascade.On = []string{"unavailable", "rate_limited", "quota_exceeded", "timeout", "auth", "refusal"}
	return cfg
}

// followUpAlerts are the Error alerts about the worker child among the sent
// messages.
func followUpAlerts(n *recordNotify) []channels.Message {
	var out []channels.Message
	for _, m := range n.msgs {
		if m.ThreadKey == "worker" && m.Severity == channels.Error {
			out = append(out, m)
		}
	}
	return out
}

func runFollowUpParent(t *testing.T, cfg *config.File, child func(omp.Request) error, n *recordNotify) *ledger.Record {
	t.Helper()
	inv := &skillsInvoker{steps: map[string]func(omp.Request) error{
		"heartbeat": writeFollowUp(`{"skill": "worker", "var": "Transit-Finance/transit-core-v5"}`),
		"worker":    child,
	}}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true}, Deps{
		OMP: inv, Git: noopGit{}, Notify: n,
		Now:          func() time.Time { return time.Date(2026, 10, 22, 22, 10, 0, 0, time.UTC) },
		PickSelector: func(provider, tier string) string { return provider + "/model" },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.SkillSuccess == nil || !*rec.SkillSuccess {
		t.Fatalf("parent must succeed: %+v", rec)
	}
	return rec
}

// A follow-up child that every provider refused is a policy skip, which a
// scheduled run does not page about. The parent's card already said the child
// would run, so the child reports it, and Run hands the child back so the CLI
// can mark the job (otherwise the job goes green with only the "queued" card).
func TestFollowUpRefusedChildAlerts(t *testing.T) {
	cfg := followUpAlertCfg(t)
	n := &recordNotify{}
	rec := runFollowUpParent(t, cfg, func(omp.Request) error { return errors.New(codexCyberRefusal) }, n)

	child, outcome := FollowUpOutcome(rec)
	if child == nil {
		t.Fatalf("FollowUpOutcome found no failed child; follow_up = %+v", rec.FollowUp)
	}
	if !strings.HasPrefix(child.Error, refusalSkipPrefix) || !ledger.IsPolicySkip(child.Error) {
		t.Fatalf("child error = %q, want a refusal policy skip", child.Error)
	}
	wantContains(t, "outcome", outcome, "skipped: provider refused", "cyber_policy")

	a := followUpAlerts(n)
	if len(a) != 1 {
		t.Fatalf("follow-up alerts = %d, want 1: %+v", len(a), n.msgs)
	}
	wantContains(t, "alert title", a[0].Title, "worker: follow-up refused", child.ID)
	wantContains(t, "alert body", a[0].Body, rec.ID, "cyber_policy", "What to do:")
	if q, _ := channels.ListOutbox(cfg.WorkspaceDir); len(q) != 0 {
		t.Fatalf("delivered alert must leave the outbox: %+v", q)
	}
}

// The same refusal on a child a skill started by hand with `aeon
// delegate` (not a follow-up) stays a quiet policy skip, as before.
func TestRefusedPolicySkipStaysQuietOutsideFollowUp(t *testing.T) {
	cfg := followUpAlertCfg(t)
	store := ledger.New(cfg.WorkspaceDir)
	rec := &ledger.Record{ID: "run_x_worker_000001", Skill: "worker", TriggerKind: "delegate", ParentRunID: "run_p",
		Status: ledger.StatusCompleted, SkillSuccess: ledger.Bool(false), Attempts: 2,
		Error: refusalSkipPrefix + codexCyberRefusal, CreatedAt: pauseNow}
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}
	if err := store.TouchCron("worker", rec); err != nil {
		t.Fatal(err)
	}
	n := &recordNotify{}
	alertRunFailure(context.Background(), cfg, Deps{Notify: n}, rec, "local", pauseNow, false, false)
	if len(n.msgs) != 0 {
		t.Fatalf("a non-follow-up refusal skip must not alert: %+v", n.msgs)
	}
	alertRunFailure(context.Background(), cfg, Deps{Notify: n}, rec, "local", pauseNow, false, true)
	if a := followUpAlerts(n); len(a) != 1 {
		t.Fatalf("follow-up alerts = %d, want 1: %+v", len(a), n.msgs)
	}
}

// A follow-up child that fails keeps the run failure alert's streak rule
// (TestHeartbeatFollowUpChildNotifies) and its body names the parent run that
// asked for it.
func TestFollowUpFailedChildAlertNamesParent(t *testing.T) {
	cfg := followUpAlertCfg(t)
	n := &recordNotify{}
	rec := runFollowUpParent(t, cfg, func(omp.Request) error { return errors.New("omp exit 1: boom") }, n)
	child, _ := FollowUpOutcome(rec)
	if child == nil || ledger.IsPolicySkip(child.Error) {
		t.Fatalf("child = %+v, want a failed child", child)
	}
	a := followUpAlerts(n)
	if len(a) != 1 {
		t.Fatalf("follow-up alerts = %d, want 1: %+v", len(a), n.msgs)
	}
	wantContains(t, "alert", a[0].Title, "worker: failed ("+child.ID+")")
	wantContains(t, "alert", a[0].Body, rec.ID, "boom")
}

// A child that succeeded is no outcome to report, and neither is a parent
// that started none.
func TestFollowUpOutcomeIgnoresSuccessAndNoChild(t *testing.T) {
	cfg := followUpAlertCfg(t)
	n := &recordNotify{}
	rec := runFollowUpParent(t, cfg, nil, n)
	if rec.FollowUp == nil || rec.FollowUp.Child == nil {
		t.Fatalf("Run must hand back the child it started: %+v", rec.FollowUp)
	}
	if child, outcome := FollowUpOutcome(rec); child != nil || outcome != "" {
		t.Fatalf("succeeded child reported: %+v %q", child, outcome)
	}
	if a := followUpAlerts(n); len(a) != 0 {
		t.Fatalf("succeeded child alerted: %+v", a)
	}
	if child, _ := FollowUpOutcome(&ledger.Record{ID: "run_p"}); child != nil {
		t.Fatal("a record without a follow-up has no child")
	}
}

// The remedy of the refused run cites the cyber access program its codex
// attempt sent, so the alert does not repeat Codex's "set
// access_programs.cyber" advice, while the anthropic attempt keeps the generic
// refusal remedy.
func TestRefusalRemedyNamesCodexAccessProgram(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	rec := &ledger.Record{ID: "run_r", Skill: "sc-audit", CyberAccessProgram: "daybreak_blue", AttemptLog: []ledger.Attempt{
		{Provider: "anthropic", Model: "anthropic/claude-opus-5-5", Reason: omp.ClassRefusal},
		{Provider: "openai-codex", Model: "openai-codex/gpt-6-sol", Reason: omp.ClassRefusal},
	}}
	got := failureRemedy(root, rec, true, pauseNow)
	wantContains(t, "remedy", got, "1) anthropic refusal: anthropic refused the work under its usage policy",
		"2) openai-codex refusal: openai-codex refused the work although the request carried the daybreak_blue cyber access program on openai-codex/gpt-6-sol")
}
