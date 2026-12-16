package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/aeonfun/diel/internal/channels"
	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/configtrust"
	"github.com/aeonfun/diel/internal/daemon"
	"github.com/aeonfun/diel/internal/gitpub"
	"github.com/aeonfun/diel/internal/ledger"
	"github.com/aeonfun/diel/internal/statesync"
)

// syncConflictPrefix starts the outbox id of a sync conflict alert, and
// outboundConflictPrefix that of a conflicting outbound decision alert.
const (
	syncConflictPrefix     = "sync-conflict-"
	outboundConflictPrefix = "outbound-conflict-"
)

// PullWorkspace rebases the workspace onto origin and never pushes. Every
// conflict is settled by a statesync.Resolver (derived rollups rebuilt, JSON
// state merged, anything else kept as upstream with the local side saved under
// memory/conflicts/), so the checkout never stays diverged; a batch that fell
// back to upstream is reported once through the alert path. The caller holds
// the run lock. No origin is a no-op.
func PullWorkspace(ctx context.Context, cfg *config.File, deps Deps) error {
	deps = deps.withDefaults().withChannels(cfg)
	if p, ok := deps.Git.(gitpub.ResolvingPuller); ok {
		r := &statesync.Resolver{Now: deps.Now}
		err := p.PullResolving(cfg.WorkspaceDir, r.Resolve)
		settleSyncConflicts(ctx, cfg, deps, r, "pull")
		if err == nil {
			daemon.ClearWorkspaceSync(cfg.WorkspaceDir)
		}
		return err
	}
	if p, ok := deps.Git.(gitpub.Puller); ok {
		return p.Pull(cfg.WorkspaceDir)
	}
	return nil
}

// PushWorkspace pulls, settling conflicts as PullWorkspace does, and pushes.
// It falls back to a plain push, or a no-op when the publisher cannot push at
// all (a test stub). In a deferred publish (PublishDeferred) it pushes nothing
// and returns ErrPublishDeferred.
func PushWorkspace(ctx context.Context, cfg *config.File, deps Deps) error {
	if PublishDeferred() {
		return ErrPublishDeferred
	}
	deps = deps.withDefaults().withChannels(cfg)
	if p, ok := deps.Git.(gitpub.ResolvingPusher); ok {
		r := &statesync.Resolver{Now: deps.Now}
		err := p.PushResolving(cfg.WorkspaceDir, r.Resolve)
		settleSyncConflicts(ctx, cfg, deps, r, "push")
		if err == nil {
			daemon.ClearWorkspaceSync(cfg.WorkspaceDir)
		}
		return err
	}
	if p, ok := deps.Git.(gitpub.Pusher); ok {
		return p.Push(cfg.WorkspaceDir)
	}
	return nil
}

// SyncWorkspace is `diel sync`: PushWorkspace, then SettlePushed, so a run
// whose commit that push carried no longer shows as publish pending. Only the
// first push decides the result: once it landed, the work is on origin, and a
// failed settle (its commit or its second push) is a warning the next sync or
// reconcile retries. On Actions the settle step is skipped: the workflow's
// publish step runs `diel sync`, reads a failure as publication pending and
// uploads a bundle, and the next tick's reconcile settles the records there.
func SyncWorkspace(ctx context.Context, cfg *config.File, deps Deps) error {
	if err := PushWorkspace(ctx, cfg, deps); err != nil {
		return err
	}
	if onActions() {
		return nil
	}
	if _, err := SettlePushed(ctx, cfg, deps); err != nil {
		fmt.Fprintf(os.Stderr, "sync: pushed, but settling the published runs failed (the next sync or reconcile retries): %v\n", err)
	}
	return nil
}

// SettlePushed marks published the pending records whose run commit is now on
// origin (settlePublished), commits them and pushes that commit, so the
// settled records do not wait for a reconcile and its unpushed commit. It
// returns how many it settled. A workspace with no origin settles nothing.
func SettlePushed(ctx context.Context, cfg *config.File, deps Deps) (int, error) {
	deps = deps.withDefaults()
	n := settlePublished(cfg, ledger.New(cfg.WorkspaceDir), deps.Git)
	if n == 0 {
		return 0, nil
	}
	if _, err := deps.Git.Commit(cfg.WorkspaceDir, []string{"memory/events"}, "diel: settle published"); err != nil {
		return n, err
	}
	if !canPush(deps.Git, cfg.WorkspaceDir) {
		return n, nil
	}
	return n, PushWorkspace(ctx, cfg, deps)
}

// PushPending pushes engine commits a tick left unpushed (Maintain's reconcile
// commit when no skill published after it). Off Actions only: there the
// workflow's sync step owns the push. It reports whether there was anything
// to push.
func PushPending(ctx context.Context, cfg *config.File, deps Deps) (bool, error) {
	if onActions() {
		return false, nil
	}
	ahead, _, err := gitpub.AheadBehind(cfg.WorkspaceDir)
	if err != nil || ahead == 0 {
		return false, err
	}
	return true, PushWorkspace(ctx, cfg, deps)
}

// PushCommitted pushes after an operator command committed (reconcile,
// outbox retry): only when HEAD moved past before, so a command that changed
// nothing never pushes the operator's own unpushed commits. A push sends every
// commit ahead of origin, so it returns that count for the caller to report.
// Off Actions only (the workflow's sync step pushes there), and a workspace
// with no origin pushes nothing.
func PushCommitted(ctx context.Context, cfg *config.File, deps Deps, before string) (int, error) {
	if onActions() || gitpub.OriginURL(cfg.WorkspaceDir) == "" {
		return 0, nil
	}
	head, err := (gitpub.Git{}).HeadSHA(cfg.WorkspaceDir)
	if err != nil || head == before {
		return 0, nil
	}
	ahead, _, err := gitpub.AheadBehind(cfg.WorkspaceDir)
	if err != nil || ahead == 0 {
		return 0, err
	}
	return ahead, PushWorkspace(ctx, cfg, deps)
}

// PublishRequeue commits what an outbox retry moved (memory/outbox) and, like
// PushCommitted, pushes it when the workspace has an origin, so the executor
// that drains a requeued item (Actions for one it queued) sees it: a requeue
// left on this disk never reaches it. before is HEAD from before the retry.
// It returns how many commits went to origin.
func PublishRequeue(ctx context.Context, cfg *config.File, deps Deps, before string) (int, error) {
	if _, err := (gitpub.Git{}).CommitPaths(cfg.WorkspaceDir, []string{"memory/outbox"}, "diel: outbox retry (requeue)"); err != nil {
		return 0, fmt.Errorf("requeued, not committed: %w", err)
	}
	n, err := PushCommitted(ctx, cfg, deps, before)
	if err != nil {
		return 0, fmt.Errorf("requeue committed, not pushed (run diel sync): %w", err)
	}
	return n, nil
}

// settleSyncConflicts reports what a sync's resolver did: JSON files it merged
// on stderr, and the batch it settled by keeping upstream as one Error alert.
// A batch whose manifest is not on disk was undone by an aborted rebase and is
// not reported.
func settleSyncConflicts(ctx context.Context, cfg *config.File, deps Deps, r *statesync.Resolver, op string) {
	if m := r.Merged(); len(m) > 0 {
		fmt.Fprintf(os.Stderr, "%s: merged conflicting JSON state: %s\n", op, strings.Join(m, ", "))
	}
	if n := r.Notes(); len(n) > 0 {
		alertOutboundConflicts(ctx, cfg, deps, n, op, deps.Now())
	}
	b, ok := r.Batch()
	if !ok {
		return
	}
	if _, err := os.Stat(filepath.Join(cfg.WorkspaceDir, filepath.FromSlash(b.Manifest()))); err != nil {
		return
	}
	alertSyncConflicts(ctx, cfg, deps, b, op, deps.Now())
}

// alertSyncConflicts tells the operator that a sync kept upstream's version of
// files both sides changed, and where the local versions were saved. One alert
// per batch, through the durable outbox like the other engine alerts.
func alertSyncConflicts(ctx context.Context, cfg *config.File, deps Deps, b statesync.Batch, op string, now time.Time) {
	title := fmt.Sprintf("sync conflict: kept origin's version of %d file(s)", len(b.Paths))
	body := fmt.Sprintf("The %s found these files changed both here and on origin, and could not merge them:\n%s\n\nOrigin's version was kept. The local versions are saved, and committed, under %s/ (list in %s).\n\nWhat to do: compare them and copy back anything you need, then remove the batch (`git rm -r -q %s %s`, commit, `diel sync`); diel doctor warns until it is gone.",
		op, "- "+strings.Join(b.Paths, "\n- "), b.Dir, b.Manifest(), b.Dir, b.Manifest())
	fmt.Fprintf(os.Stderr, "%s: conflict on %s; kept origin's version, local saved under %s\n", op, strings.Join(b.Paths, ", "), b.Dir)
	sendSyncAlert(ctx, cfg, deps, syncConflictPrefix+path.Base(b.Dir), title, body, now)
}

// alertOutboundConflicts tells the operator that a sync met an outbound draft
// approved on one machine and declined on the other, and what it kept (a
// decline wins unless the owner had already sent). One alert per sync.
func alertOutboundConflicts(ctx context.Context, cfg *config.File, deps Deps, notes []string, op string, now time.Time) {
	title := fmt.Sprintf("outbound: conflicting decisions on %d draft(s)", len(notes))
	body := fmt.Sprintf("The %s found disclosure drafts decided differently here and on origin:\n- %s\n\nA decline wins over an approval, so nothing more is sent for them. Check `diel outbound list`; approve again if you meant to send.",
		op, strings.Join(notes, "\n- "))
	fmt.Fprintf(os.Stderr, "%s: %s\n", op, strings.Join(notes, "; "))
	// The id is the outbox file name: a random suffix keeps two alerts in
	// one second from overwriting each other.
	var suffix [4]byte
	_, _ = rand.Read(suffix[:])
	sendSyncAlert(ctx, cfg, deps, outboundConflictPrefix+now.UTC().Format("20060102T150405Z")+"-"+hex.EncodeToString(suffix[:]), title, body, now)
}

// alertConfigHeld tells the operator that a diel.toml edit made during a run
// was reverted and held (holdConfigEdit), and the one command that applies
// it. Status and doctor list it too until it is applied or dropped.
func alertConfigHeld(ctx context.Context, cfg *config.File, deps Deps, runID, note string, now time.Time) {
	title := "diel.toml edit held (not applied)"
	body := note + "\n\nNothing changed in diel.toml: it was restored as the run started. Review the held file, then `" + configtrust.HeldCommand + "` to apply it, or `diel daemon trust-config --drop-held` to discard it."
	sendSyncAlert(ctx, cfg, deps, "config-held-"+runID, title, body, now)
}

// sendSyncAlert queues and sends one sync alert through the durable outbox,
// charging the notification grant when it lands.
func sendSyncAlert(ctx context.Context, cfg *config.File, deps Deps, id, title, body string, now time.Time) {
	exec := Executor()
	want := cfg.FindGrant(config.GrantWant{Cap: "sends_notifications", Runtime: exec}, now)
	tg := cfg.Channels.Telegram.Enabled && want != ""
	sl := cfg.Channels.Slack.Enabled && want != ""
	if !tg && !sl {
		return
	}
	mask := alertMask(cfg)
	item := channels.OutboxItem{
		RunID:     id,
		Skill:     "sync",
		Title:     redactSecrets(mask, withInstance(cfg, title)),
		Body:      redactSecrets(mask, body),
		Telegram:  tg,
		Slack:     sl,
		Severity:  channels.Error,
		ThreadKey: "sync",
	}
	if err := channels.SaveOutbox(cfg.WorkspaceDir, item); err != nil {
		fmt.Fprintf(os.Stderr, "sync alert: queue: %v\n", err)
		return
	}
	res := deps.Notify.Send(ctx, item.Message(cfg.WorkspaceDir))
	settleOutbox(cfg.WorkspaceDir, &item, res)
	if res.Status == ledger.NotifyDelivered || res.Status == ledger.NotifyPartial {
		_ = config.IncrDaily(cfg.WorkspaceDir, want, now)
	}
}

// KeepOwnerCurrent brings the operator workspace a daemon checkout was cloned
// for up to origin after a tick, so the operator's own clone has what the
// daemon and Actions published without a manual pull. It only fast-forwards a
// clean tree on the same branch with no local commits (gitpub.FastForward),
// under that workspace's run lock so it never lands mid-run; a run in progress
// there skips it until the next tick. Whatever it found is recorded for status
// and doctor (daemon.WorkspaceSync). ok is false when checkout is not a daemon
// checkout or the workspace was busy.
func KeepOwnerCurrent(checkout string, now time.Time) (s daemon.WorkspaceSync, ok bool) {
	owner := daemon.OwnerWorkspace(checkout)
	if owner == filepath.Clean(checkout) {
		return s, false
	}
	if _, err := os.Stat(filepath.Join(owner, "diel.toml")); err != nil {
		return s, false
	}
	release, held, err := AcquireRunLock(owner, now)
	if err != nil || !held {
		return s, false
	}
	defer release()
	res, err := gitpub.FastForward(owner)
	s = daemon.WorkspaceSync{CheckedAt: now.UTC(), Branch: res.Branch, Behind: res.Behind, Ahead: res.Ahead, Dirty: res.Dirty, Updated: res.Moved}
	if err != nil {
		s.Error = err.Error()
	}
	if serr := daemon.SaveWorkspaceSync(owner, s); serr != nil {
		fmt.Fprintf(os.Stderr, "workspace sync: %v\n", serr)
	}
	return s, true
}
