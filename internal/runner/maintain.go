package runner

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/checkpoint"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/due"
	"github.com/aeonfun/aeon-next/internal/health"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/providerpause"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// maxStuckAttempts bounds how many times reconciliation re-dispatches a stuck
// run. Counting the original death, a run is retried at most twice before it is
// left lost, so a skill that always dies stuck cannot loop forever.
const maxStuckAttempts = 3

// StuckRetry names a stuck run reconciliation should re-dispatch with the same
// idempotency key (§11).
type StuckRetry struct {
	Skill          string
	IdempotencyKey string
}

func Maintain(ctx context.Context, cfg *config.File, opts Options, deps Deps) (stuck, partial, retried, delivered int, err error) {
	deps = deps.withDefaults().withChannels(cfg)
	store := ledger.New(cfg.WorkspaceDir)
	stuckList, partialList, retries, rerr := ReconcileStuck(cfg, store, deps.Now(), time.Duration(cfg.Scheduler.StuckAfterMinutes)*time.Minute)
	stuck = stuckList
	partial = partialList
	if rerr != nil {
		return stuck, partial, 0, 0, rerr
	}
	// Re-dispatch each eligible stuck run with the SAME idempotency key. A twin
	// that has since completed or is running short-circuits inside Run; a lost
	// twin does not, so this retries genuinely dropped dispatches only.
	for _, r := range retries {
		rec, _ := Run(ctx, cfg, Options{Skill: r.Skill, Scheduled: true, IdempotencyKey: r.IdempotencyKey, NoGit: opts.NoGit}, deps)
		if rec != nil && rec.ID != "" {
			retried++
		}
	}
	delivered, err = DrainOutbox(ctx, cfg, store, deps)
	if err != nil {
		return stuck, partial, retried, delivered, err
	}
	// A run whose push failed is pending; once a later push carried its commit
	// (the workflow's publish step, a sync, the next run) it is published.
	if !opts.NoGit {
		settlePublished(cfg, store, deps.Git)
	}
	// Deferred tamper-refusal (§11). A run left PublishPending - its inline commit
	// or push failed - is the one artifact a later reconcile can still publish, and
	// unlike the inline path (which calls verifyResult before committing) that
	// deferred publish never re-checked the recorded hash. Re-verify each pending
	// run's canonical result here, exactly as the inline path does, and refuse a
	// mismatch by marking it skipped, so a corrupted or tampered artifact can never
	// ship through the deferred path either. verifyResult is a no-op for runs with
	// no recorded result, so healthy pending runs are left untouched.
	if pendingList, perr := store.List(); perr == nil {
		for _, rec := range pendingList {
			if rec.Publish != ledger.PublishPending {
				continue
			}
			if verr := verifyResult(cfg.WorkspaceDir, rec); verr != nil {
				rec.Publish = ledger.PublishSkipped
				rec.Error = appendErr(rec.Error, verr.Error())
				_ = store.Save(rec)
				_ = store.TouchCron(rec.Skill, rec)
			}
		}
	}
	_, _ = health.Refresh(cfg.WorkspaceDir)
	// Drop event dedupe keys past the window. Seen already treats them as
	// unseen, so this changes no dedupe decision; it only keeps memory/dedupe
	// from growing forever. Best-effort, like the health refresh above.
	_, _ = due.NewDedupeStore(cfg.WorkspaceDir).Prune(deps.Now(), 0)
	// Settled records past ledger.ArchiveAfter move to memory/events/archive,
	// so the ledger every gate lists stays bounded. Only the executor that owns
	// the schedule compacts: the other may still settle one of those records,
	// and a move there against an edit here would conflict on sync.
	if owner, _ := due.Owner(cfg); owner == Executor() {
		_, _ = store.Compact(deps.Now(), 0)
	}
	pruneRunDirs(cfg.WorkspaceDir, store, deps.Now())
	if !opts.NoGit {
		if _, err := deps.Git.Commit(cfg.WorkspaceDir, []string{
			"memory/events",
			"memory/outbox",
			"memory/cron-state.json",
			"memory/skill-health",
			"memory/grant-usage.json",
			"memory/intentions",
			"memory/next-wake.json",
			"memory/monolith",
			"memory/dedupe",
			// The outbox drain's reply-thread state, as a run's publish commits it.
			"memory/threads",
			providerpause.File,
			providerpause.AlertFile,
		}, "aeon: reconcile"); err != nil {
			return stuck, partial, retried, delivered, err
		}
	}
	return stuck, partial, retried, delivered, nil
}

// ReconcileStuck resolves runs that have sat in a pre-completed state past the
// stuck window, classifying each by replay safety (§11 Phase A):
//
//   - A run still in planned/dispatched/acknowledged never entered the engine, so
//     no side effect can have landed. It is marked lost and, if it carried an
//     idempotency key that has not already died maxStuckAttempts times, queued for
//     re-dispatch under the SAME key. A run with a model override is never queued:
//     a scheduled re-dispatch cannot carry the override, so it would run the
//     configured model instead.
//   - A run that died in running may have already produced a side effect. Replaying
//     it could duplicate that effect, so it is marked partial (terminal), never
//     re-dispatched, and left for an operator to resolve. This fails closed by
//     default rather than silently re-running a half-applied run.
func ReconcileStuck(cfg *config.File, store *ledger.Store, now time.Time, after time.Duration) (lost, partial int, retries []StuckRetry, err error) {
	if after <= 0 {
		after = 45 * time.Minute
	}
	list, err := store.List()
	if err != nil {
		return 0, 0, nil, err
	}
	// Count how many runs per idempotency key are already lost before this pass,
	// so the retry budget spans reconciliation runs, not just this one.
	lostByKey := map[string]int{}
	for _, rec := range list {
		if rec.Status == ledger.StatusLost && rec.IdempotencyKey != "" {
			lostByKey[rec.IdempotencyKey]++
		}
	}
	for _, rec := range list {
		switch rec.Status {
		case ledger.StatusPlanned, ledger.StatusDispatched, ledger.StatusAcknowledged, ledger.StatusRunning:
		default:
			continue
		}
		stamp := rec.UpdatedAt
		if stamp.IsZero() {
			stamp = rec.CreatedAt
		}
		if now.Sub(stamp) < after {
			continue
		}
		old := rec.Status
		replayUnsafe := old == ledger.StatusRunning
		if replayUnsafe {
			rec.Status = ledger.StatusPartial
			rec.Error = "reconciled: torn tail while running (replay unsafe, operator retry required)"
			// Advertise a resume only for a checkpoint that passes the same scope
			// check Resume applies: it can be written straight to .aeon/, and
			// pointing an operator at a forged one would have them resume from it.
			if state := reconcileCheckpoint(cfg, rec); state != nil {
				rec.Error = fmt.Sprintf("reconciled: torn tail while running; checkpoint %d (%s) available, inspect it then run aeon resume %s", state.Sequence, state.Stage, rec.ID)
			}
		} else {
			rec.Status = ledger.StatusLost
			rec.Error = "reconciled: stuck in " + old
			if rec.ModelOverride {
				rec.Error += "; override run not re-dispatched"
			}
		}
		rec.SkillSuccess = ledger.Bool(false)
		rec.Notify = ledger.NotifySkipped
		rec.ScoreStatus = ledger.ScoreSkipped
		if rec.Publish == ledger.PublishPending {
			rec.Publish = ledger.PublishSkipped
		}
		done := now
		rec.CompletedAt = &done
		if err := store.Save(rec); err != nil {
			return lost, partial, retries, err
		}
		_ = store.TouchCron(rec.Skill, rec)
		if replayUnsafe {
			partial++
			continue
		}
		lost++
		if rec.IdempotencyKey != "" {
			lostByKey[rec.IdempotencyKey]++
			if lostByKey[rec.IdempotencyKey] < maxStuckAttempts && !rec.ModelOverride {
				retries = append(retries, StuckRetry{Skill: rec.Skill, IdempotencyKey: rec.IdempotencyKey})
			}
		}
	}
	return lost, partial, retries, nil
}

// RetryOutbox sends the queued outbox items this executor drains, as Maintain
// does on a scheduler tick, and commits what it settled (the outbox files and
// the records whose notify status changed). A run started by hand or by an
// event (aeon run, run-event; on Actions a workflow_dispatch that names a
// skill) runs no tick, so without it a message that failed to send waited for
// the next scheduled tick, which an instance with nothing scheduled never runs.
func RetryOutbox(ctx context.Context, cfg *config.File, deps Deps, noGit bool) (int, error) {
	deps = deps.withDefaults().withChannels(cfg)
	n, err := DrainOutbox(ctx, cfg, ledger.New(cfg.WorkspaceDir), deps)
	if err != nil {
		return n, err
	}
	if !noGit {
		if _, err := deps.Git.Commit(cfg.WorkspaceDir, []string{"memory/events", "memory/outbox", "memory/threads"}, "aeon: outbox retry"); err != nil {
			return n, err
		}
	}
	return n, nil
}

func DrainOutbox(ctx context.Context, cfg *config.File, store *ledger.Store, deps Deps) (int, error) {
	items, err := channels.ListOutbox(cfg.WorkspaceDir)
	if err != nil {
		return 0, err
	}
	exec := Executor()
	owner, _ := due.Owner(cfg)
	n := 0
	for _, item := range items {
		if !item.DrainsOn(exec, owner) {
			// The other executor queued it and retries it; sending it here too
			// would deliver it twice and race its record.
			continue
		}
		if item.Attempts >= channels.MaxOutboxAttempts {
			// Already at the cap: dead-letter instead of dropping, so a poison
			// notification is retained for operator retry rather than lost.
			_ = channels.DeadLetter(cfg.WorkspaceDir, item)
			continue
		}
		msg := item.Message(cfg.WorkspaceDir)
		if item.Approval != nil {
			// A queued approval card is rebuilt from its run's record, and
			// dropped once that approval is decided: an old card must not
			// offer buttons for a decision already made.
			rec, err := store.Load(strings.TrimSuffix(item.RunID, approvalCardSuffix))
			if err != nil || rec.Skill != item.Skill || rec.Approval == nil || rec.Approval.State != ledger.ApprovalPending {
				_ = channels.RemoveOutbox(cfg.WorkspaceDir, item.RunID)
				continue
			}
			msg = approvalCardMessage(cfg, rec.Skill, rec, msg.Telegram, msg.Slack)
		}
		res := deps.Notify.Send(ctx, msg)
		if settleOutbox(cfg.WorkspaceDir, &item, res) {
			if rec, err := store.Load(item.RunID); err == nil {
				rec.Notify = res.Status
				if len(item.Delivered) > 0 {
					// The last pending channel landed: every channel the item
					// asked for now has it, whatever this attempt alone reports.
					rec.Notify = ledger.NotifyDelivered
				}
				_ = store.Save(rec)
			}
			n++
		}
	}
	return n, nil
}

// settleOutbox records one delivery attempt of a queued item and settles it in
// the outbox. It reports whether the item is done (every requested channel has
// accepted it, or there was nothing to send), in which case it is removed.
// Otherwise the attempt counts, the channels that did accept it are remembered
// so a retry does not resend to them, and the item stays queued for DrainOutbox
// with the failure recorded; an item that just spent its last attempt is
// dead-lettered instead of lost. Every send of a queued item (a run's fresh
// notification, a tick alert, the outbox drain) goes through here.
func settleOutbox(workspace string, item *channels.OutboxItem, res channels.Result) bool {
	if item.Record(res) {
		_ = channels.RemoveOutbox(workspace, item.RunID)
		return true
	}
	item.Attempts++
	item.LastErr = firstErr(res.Errors)
	fmt.Fprintf(os.Stderr, "notify %s: %s pending (attempt %d/%d): %s\n",
		item.RunID, strings.Join(item.Pending(), ","), item.Attempts, channels.MaxOutboxAttempts, item.LastErr)
	if item.Attempts >= channels.MaxOutboxAttempts {
		// This attempt exhausted the budget: dead-letter now rather than leave a
		// spent item to be reaped on the next drain.
		_ = channels.DeadLetter(workspace, *item)
		return false
	}
	_ = channels.SaveOutbox(workspace, *item)
	return false
}

// firstErr renders one channel error for the outbox's last_error, picking the
// first channel by name so the recorded error is stable across attempts.
func firstErr(errs map[string]string) string {
	keys := make([]string, 0, len(errs))
	for k := range errs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		return k + ": " + errs[k]
	}
	return "notify failed"
}

// usageSkipMessage says why the usage gate skipped a run on provider, with the
// target and reserve OverTarget actually applied (defaults included), and only
// the reserve near renewal, when the target is relaxed.
func usageSkipMessage(provider string, percent float64, sub config.Subscription, now time.Time) string {
	who := ""
	if p := strings.TrimSpace(provider); p != "" && p != "auto" {
		who = p + " "
	}
	target, reserve := sub.Limits()
	if config.NearRenewal(sub, now, auth.RenewalWindow) {
		return fmt.Sprintf("usage gate: %s%.0f%% used, near renewal so only the reserve %d%% applies", who, percent, reserve)
	}
	return fmt.Sprintf("usage gate: %s%.0f%% used, target %d%% reserve %d%%", who, percent, target, reserve)
}

// reconcileCheckpoint returns rec's checkpoint when Resume would accept it, or
// nil. The skill comes from the run ID, not the record the run could rewrite.
func reconcileCheckpoint(cfg *config.File, rec *ledger.Record) *checkpoint.State {
	if cfg == nil {
		return nil
	}
	name, ok := ledger.SkillFromID(rec.ID)
	if !ok || name != rec.Skill {
		return nil
	}
	sk, err := skill.Load(cfg.WorkspaceDir, name, cfg.Skill(name))
	if err != nil {
		return nil
	}
	state, err := usableCheckpoint(cfg, rec, sk)
	if err != nil {
		return nil
	}
	return state
}
