package runner

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/daemon"
	"github.com/aeonfun/aeon-next/internal/due"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/providerpause"
	"github.com/aeonfun/aeon-next/internal/remedy"
)

// providerRecovered lifts a provider's pause and forgets its alerts once an
// attempt on it succeeds: the next failure on it is news again.
func providerRecovered(workspace, provider string, now time.Time) {
	p := auth.CanonicalProvider(provider)
	if p == "" || p == "auto" {
		return
	}
	if err := providerpause.Clear(workspace, p, now); err != nil {
		fmt.Fprintf(os.Stderr, "provider pause: %v\n", err)
	}
	if err := providerpause.ClearAlerts(workspace, p); err != nil {
		fmt.Fprintf(os.Stderr, "provider alerts: %v\n", err)
	}
}

// failedAttempts lists the attempts a provider failure ended, in order, with
// the pause each left. A limit stop is the run's own budget, not a provider's.
func failedAttempts(workspace string, rec *ledger.Record, now time.Time) []remedy.Failure {
	var out []remedy.Failure
	for _, a := range rec.AttemptLog {
		if a.Reason == "" || a.Reason == "limit" {
			continue
		}
		p := auth.CanonicalProvider(a.Provider)
		f := remedy.Failure{Class: a.Reason, Provider: p, Model: a.Model, ModelFlag: rec.ModelOverride}
		if p == "openai-codex" {
			// The access program extension adds it to every codex request
			// of the run, so each codex attempt carried it.
			f.AccessProgram = rec.CyberAccessProgram
		}
		if e, ok := providerpause.Check(workspace, p, now); ok {
			f.Until = e.Until
		}
		out = append(out, f)
	}
	return out
}

// failureRemedy is what the operator should do about the provider failures a
// run hit: every attempt with its remedy when the run failed on more than one
// provider, else the one actionable failure. A run that succeeded on a
// fallback still carries the remedy for the provider it left. "" when nothing
// needs doing.
func failureRemedy(workspace string, rec *ledger.Record, failed bool, now time.Time) string {
	fs := failedAttempts(workspace, rec, now)
	if failed && len(fs) > 1 {
		return remedy.AllFailed(fs, remedy.Current())
	}
	var parts []string
	for _, f := range fs {
		if !remedy.Actionable(f.Class) && !failed {
			continue
		}
		if r := remedy.For(f, remedy.Current()); r != "" {
			parts = append(parts, r)
		}
	}
	return strings.Join(parts, "; ")
}

// alertProviderFailures sends the operator one Error alert for a provider
// failure that will not clear up by itself (a dead or missing credential, a
// used-up subscription or credit, a retired model), with what to do about it.
// Each provider and class is alerted once until that provider works again, so
// a dead key that every tick retries or skips is not reported every tick. The
// alert goes through the durable outbox like a run's own message.
//
// With queue (a child a skill started with aeon delegate, which holds no
// channel credentials) the alert is only queued; the parent run sends it
// (deliverChildNotifications).
func alertProviderFailures(ctx context.Context, cfg *config.File, deps Deps, rec *ledger.Record, exec string, now time.Time, queue bool) {
	fs := failedAttempts(cfg.WorkspaceDir, rec, now)
	var fresh []remedy.Failure
	for _, f := range fs {
		if remedy.Actionable(f.Class) && f.Provider != "auto" && !providerpause.Alerted(cfg.WorkspaceDir, f.Provider, f.Class) {
			fresh = append(fresh, f)
		}
	}
	if len(fresh) == 0 {
		return
	}
	var lines []string
	for _, f := range fresh {
		lines = append(lines, fmt.Sprintf("%s %s: %s", f.Provider, f.Class, remedy.For(f, remedy.Current())))
	}
	outcome := "it ran on " + rec.Provider + " instead"
	if rec.SkillSuccess == nil || !*rec.SkillSuccess {
		outcome = "it did not complete"
		if len(fs) > 1 {
			outcome += "; " + remedy.AllFailed(fs, remedy.Current())
		}
	}
	body := fmt.Sprintf("%s\n\nRun %s (%s): %s.", strings.Join(lines, "\n"), rec.ID, rec.Skill, outcome)
	fmt.Fprintln(os.Stderr, "provider failure: "+strings.Join(lines, "; "))
	want := cfg.FindGrant(config.GrantWant{Cap: "sends_notifications", Runtime: exec}, now)
	tg := cfg.Channels.Telegram.Enabled && want != ""
	sl := cfg.Channels.Slack.Enabled && want != ""
	if !tg && !sl {
		// Nothing is marked, so the alert goes out once a channel is set up.
		return
	}
	title := "provider failure: " + fresh[0].Provider + " " + fresh[0].Class
	if len(fresh) > 1 {
		title = fmt.Sprintf("provider failures: %d providers", len(fresh))
	}
	mask := alertMask(cfg)
	item := channels.OutboxItem{
		RunID:     rec.ID + providerAlertSuffix,
		Skill:     rec.Skill,
		Title:     redactSecrets(mask, withInstance(cfg, title)),
		Body:      redactSecrets(mask, body),
		Telegram:  tg,
		Slack:     sl,
		Severity:  channels.Error,
		ThreadKey: "provider-health",
	}
	if err := channels.SaveOutbox(cfg.WorkspaceDir, item); err != nil {
		fmt.Fprintf(os.Stderr, "provider failure: queue alert: %v\n", err)
		return
	}
	// Marked once queued: an undelivered alert stays in the outbox for
	// DrainOutbox, so it is not lost by being marked before it lands.
	for _, f := range fresh {
		if err := providerpause.MarkAlerted(cfg.WorkspaceDir, f.Provider, f.Class, now); err != nil {
			fmt.Fprintf(os.Stderr, "provider alerts: %v\n", err)
		}
	}
	if queue {
		return
	}
	res := deps.Notify.Send(ctx, item.Message(cfg.WorkspaceDir))
	settleOutbox(cfg.WorkspaceDir, &item, res)
	if res.Status == ledger.NotifyDelivered || res.Status == ledger.NotifyPartial {
		_ = config.IncrDaily(cfg.WorkspaceDir, want, now)
	}
}

// missingGrantsPrefix and unscopedGrantsPrefix start the error of an unattended
// run skipped for its grants (see runOnce); runFailureFix reads the
// capabilities after them.
const (
	missingGrantsPrefix  = "medium skill missing grants: "
	unscopedGrantsPrefix = "high skill needs narrowly-scoped grants: "
)

// criticalUnattendedSkip is the error of a critical skill started by a
// schedule, a delegate or an event: it runs only by hand with --confirm.
const criticalUnattendedSkip = "critical skill never runs unattended (schedule, delegate or event): run it by hand with aeon run <skill> --confirm"

// criticalConfirmSkip is the error of a critical skill run by hand without
// --confirm. ledger.IsPolicySkip lists it, so it is a skip, not a failure.
const criticalConfirmSkip = "critical skill requires --confirm"

// alertRunFailure tells the operator about an unattended run that failed, or
// was skipped before omp started, which nothing else reports: a pre-flight skip
// (missing secrets, grants, auth) or an error that is not a provider's. Without
// it the record and the trace are the only trace, and nobody reads those from
// Telegram (issue #470).
//
// It is sent once per failure streak, read from the cron entry the run just
// updated: on the first failed run, and again when the streak opens the circuit
// breaker and the scheduler stops running the skill. A skill that fails on
// every tick is not reported on every tick. A policy skip is not a failure; a
// run whose own Error-severity message already went out says it itself; and a
// provider failure alertProviderFailures reports (a dead key, a used-up
// subscription) is not repeated, except when it opens the circuit. A run
// dispatched by hand on Actions (a workflow_dispatch with a skill) moves no
// streak (ledger.MovesCircuit) and has no terminal watching it, so each of its
// failures is reported. The alert goes through the durable outbox like a run's
// own message; with queue (a child a skill started) it is only queued and the
// parent run sends it.
//
// followUp is a child the engine started for its parent's followup.json. The
// parent's message already told the operator it would run, and nothing runs
// it again, so a policy skip of it (a provider refusal with nowhere to
// cascade, a usage gate) is reported too, each time: it moves no streak. Its
// failures follow the streak rule like any unattended run's. An operator's
// stop is never reported.
func alertRunFailure(ctx context.Context, cfg *config.File, deps Deps, rec *ledger.Record, exec string, now time.Time, queue, followUp bool) {
	if rec == nil || rec.Status != ledger.StatusCompleted || rec.SkillSuccess == nil || *rec.SkillSuccess {
		return
	}
	skipped := ledger.IsPolicySkip(rec.Error)
	if skipped && (!followUp || strings.HasPrefix(rec.Error, ledger.InterruptedPrefix)) {
		return
	}
	// A run failed by a check after its message went out (FailedAfterNotify)
	// sent its success card, which says nothing of the failure.
	switch rec.Notify {
	case ledger.NotifyDelivered, ledger.NotifyPartial, ledger.NotifyFailed:
		// The run's own message (Error severity) was sent or is queued.
		if !rec.FailedAfterNotify {
			return
		}
	case ledger.NotifyPending:
		// A child's own message queued for its parent run says it too.
		if queue && outboxQueued(cfg.WorkspaceDir, rec.ID) && !rec.FailedAfterNotify {
			return
		}
	}
	failN, pause := due.Circuit(cfg)
	var e ledger.CronEntry
	opened := false
	if ledger.MovesCircuit(rec) && !skipped {
		cron, err := ledger.New(cfg.WorkspaceDir).LoadCron()
		if err != nil {
			return
		}
		e = cron[rec.Skill]
		if e.LastRunID != rec.ID {
			return // a newer run already moved the streak on
		}
		covered := false
		for _, f := range failedAttempts(cfg.WorkspaceDir, rec, now) {
			if remedy.Actionable(f.Class) {
				covered = true
			}
		}
		opened = e.ConsecutiveFails == failN
		first := e.ConsecutiveFails == 1 && !covered
		if !opened && !first {
			return
		}
	}
	cause := strings.TrimSpace(rec.Error)
	switch {
	case cause == "" && len(rec.ScopeViolations) > 0:
		// A run that broke its write scope has no error text; its own message
		// says why it was rejected, but a NoNotify run (the heartbeat's
		// monolith) sends none, so the alert names the violations.
		cause = "the run broke its write scope and its result was rejected: " + strings.Join(rec.ScopeViolations, ", ")
	case cause == "":
		cause = "the run produced no output"
	}
	fix := runFailureFix(rec, exec)
	what := "failed"
	switch {
	case strings.HasPrefix(rec.Error, refusalSkipPrefix):
		what = "follow-up refused"
	case skipped:
		what = "follow-up skipped"
	case rec.Attempts == 0:
		what = "skipped"
	}
	title := fmt.Sprintf("%s: %s (%s)", rec.Skill, what, rec.ID)
	body := fmt.Sprintf("%s\n\nWhat to do: %s", cause, fix)
	if followUp {
		body = fmt.Sprintf("Run %s asked for this %s run as its follow-up; it did not complete.\n\n%s", rec.ParentRunID, rec.Skill, body)
	}
	if opened {
		title = fmt.Sprintf("%s: paused for %s", rec.Skill, hoursText(pause))
		body = fmt.Sprintf("%s is paused for %s after %d failed runs in a row; scheduled runs resume after that, after a manual run succeeds, or now with aeon circuit reset %s.\n\nLast error (%s): %s\n\nWhat to do: %s",
			rec.Skill, hoursText(pause), e.ConsecutiveFails, rec.Skill, rec.ID, cause, fix)
	}
	fmt.Fprintln(os.Stderr, "run failure: "+title)
	want := cfg.FindGrant(config.GrantWant{Cap: "sends_notifications", Runtime: exec}, now)
	tg := cfg.Channels.Telegram.Enabled && want != ""
	sl := cfg.Channels.Slack.Enabled && want != ""
	if !tg && !sl {
		return
	}
	mask := alertMask(cfg)
	item := channels.OutboxItem{
		RunID:     rec.ID + runFailureSuffix,
		Skill:     rec.Skill,
		Title:     redactSecrets(mask, withInstance(cfg, title)),
		Body:      redactSecrets(mask, body),
		Telegram:  tg,
		Slack:     sl,
		Severity:  channels.Error,
		ThreadKey: rec.Skill,
	}
	if err := channels.SaveOutbox(cfg.WorkspaceDir, item); err != nil {
		fmt.Fprintf(os.Stderr, "run failure: queue alert: %v\n", err)
		return
	}
	if queue {
		return
	}
	res := deps.Notify.Send(ctx, item.Message(cfg.WorkspaceDir))
	settleOutbox(cfg.WorkspaceDir, &item, res)
	if res.Status == ledger.NotifyDelivered || res.Status == ledger.NotifyPartial {
		_ = config.IncrDaily(cfg.WorkspaceDir, want, now)
	}
}

// runFailureFix is what the operator should do about a failed or skipped run:
// the grant or secret it lacked, the provider remedy the run recorded, or
// where to look. A pre-flight skip that names its own fix keeps it in the
// error, so the fallback only points at it.
func runFailureFix(rec *ledger.Record, exec string) string {
	rerun := "then: aeon run " + rec.Skill
	switch {
	case strings.HasPrefix(rec.Error, missingGrantsPrefix):
		caps := splitList(strings.TrimPrefix(rec.Error, missingGrantsPrefix))
		return fmt.Sprintf("add a grant for %s to aeon.toml, e.g. [grants.%s] capabilities = [\"%s\"], %s",
			strings.Join(caps, ", "), rec.Skill, strings.Join(caps, "\", \""), rerun)
	case strings.HasPrefix(rec.Error, unscopedGrantsPrefix):
		caps := splitList(strings.TrimPrefix(rec.Error, unscopedGrantsPrefix))
		return fmt.Sprintf("a high-risk skill runs unattended only with grants for %s that list exact targets: set targets = [\"owner/repo\"] on those [grants.<name>] in aeon.toml, %s",
			strings.Join(caps, ", "), rerun)
	case strings.HasPrefix(rec.Error, "missing required secrets: "):
		names := strings.Join(splitList(strings.TrimPrefix(rec.Error, "missing required secrets: ")), ", ")
		if exec == "actions" {
			return fmt.Sprintf("add %s to the repository's Actions secrets, %s", names, rerun)
		}
		return fmt.Sprintf("add %s to .aeon/daemon.env (or export it where the daemon runs), %s", names, rerun)
	case rec.Remedy != "":
		return rec.Remedy
	case rec.Attempts > 0:
		return "see aeon trace " + rec.ID + ", " + rerun
	}
	return "fix the cause above, " + rerun
}

// splitList splits a comma-separated list from a skip message.
func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// hoursText is a pause as the operator reads it: "6h", "90m".
func hoursText(d time.Duration) string {
	if d%time.Hour == 0 {
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}
	return d.Round(time.Minute).String()
}

// Outbox ids of the messages a run sends besides its own result: the provider
// failure alert, the run failure alert and the approval card. A child a skill
// started queues them under these ids for its parent (deliverChildNotifications).
const (
	providerAlertSuffix = "-provider"
	runFailureSuffix    = "-failure"
	approvalCardSuffix  = "-approval"
)

// alertMask is what an engine alert masks before it is queued or sent: every
// credential the engine holds (env provider keys, the GitHub token, the
// profile vault) and every value in the operator's daemon.env. An alert can
// quote a run's error, and an error can quote a secret.
func alertMask(cfg *config.File) []string {
	return unionSecrets(omp.RedactionValues(os.Environ(), omp.EnvSpec{GitHub: true}), daemon.SecretValues(cfg.WorkspaceDir, os.Environ()))
}

// outboxQueued reports whether the outbox holds an item under id.
func outboxQueued(workspace, id string) bool {
	items, err := channels.ListOutbox(workspace)
	if err != nil {
		return false
	}
	for _, it := range items {
		if it.RunID == id {
			return true
		}
	}
	return false
}
