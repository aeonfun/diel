package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/sandbox"
	"github.com/aeonfun/aeon-next/internal/scope"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// resolveTrigger derives the causal trigger recorded on a run. A caller may set
// TriggerKind/TriggerRef explicitly (delegate, event); otherwise it is inferred
// from how the run was requested so every ledger record is walkable by trace.
func resolveTrigger(opts Options, sk *skill.Skill, idem string) (kind, ref string) {
	kind = opts.TriggerKind
	ref = opts.TriggerRef
	if kind == "" {
		switch {
		case opts.ParentRunID != "":
			kind = "delegate"
		case opts.Scheduled && sk.When != "" && sk.Schedule == "":
			kind = "reactive"
		case opts.Scheduled:
			kind = "schedule"
		default:
			kind = "manual"
		}
	}
	if ref == "" {
		switch kind {
		case "delegate":
			ref = opts.ParentRunID
		case "reactive":
			ref = sk.When
		case "schedule":
			ref = idem
		}
	}
	return kind, ref
}

// DelegateOptions is the input carried across one delegation edge. Var remains
// the backwards-compatible free-form input; Handoff is the versioned JSON
// contract for workflows that need a machine-bindable stage result.
type DelegateOptions struct {
	Action  string
	Var     string
	Handoff *ledger.Handoff
	// CallerRunID is the run asking to delegate, read from RunIDEnv in the
	// skill's environment. When set, the parent must be that run.
	CallerRunID string
	// EngineParent marks an in-process engine caller (the heartbeat loop)
	// delegating for a run it produced itself and has just finished. Only such a
	// caller may name a parent that is no longer in flight. Never set it from
	// input a skill or operator controls.
	EngineParent bool
	// FollowUp marks the child an engine parent starts for the parent's
	// followup.json (startFollowUp): a policy skip of it alerts too, since the
	// parent's message already said it would run. Only honored with
	// EngineParent.
	FollowUp bool
	// NoGit, NoNotify and NoScore carry an engine caller's run flags to the
	// child, so a follow-up of a --no-git run does not publish on its own
	// (a follow-up's NoNotify is Options.childNoNotify).
	NoGit, NoNotify, NoScore bool
}

// RunIDEnv carries a run's own id into its omp child, so a `aeon delegate`
// issued from inside the run can be checked against the run that issued it.
const RunIDEnv = "AEON_RUN_ID"

// Delegate runs child on behalf of a parent run (§5). It loads the parent
// record, checks the parent's declared delegate targets and actions, then runs
// the child with the parent-run edge recorded on the child's ledger record so
// the whole causal chain is walkable by trace. The child inherits the same
// strategy, soul, and safety gates as any scheduled run.
//
// The parent decides which delegate rights apply, so it must be the run that is
// actually asking (see checkDelegateParent). Otherwise a skill could name an old
// run of a skill with broad delegate rights and borrow them.
func Delegate(ctx context.Context, cfg *config.File, parentRunID, child string, in DelegateOptions, deps Deps) (*ledger.Record, error) {
	if !skill.ValidName(child) {
		return nil, fmt.Errorf("invalid child skill %q", child)
	}
	if err := in.Handoff.Validate(); err != nil {
		return nil, err
	}
	store := ledger.New(cfg.WorkspaceDir)
	parent, err := store.Load(parentRunID)
	if os.IsNotExist(err) {
		return nil, fmt.Errorf("parent run %s: no such run (list runs: aeon status)", parentRunID)
	}
	if err != nil {
		return nil, fmt.Errorf("parent run %s: %w", parentRunID, err)
	}
	if parent.Shadow {
		return nil, fmt.Errorf("parent run %s is a shadow investigation and starts no child runs", parentRunID)
	}
	if !in.EngineParent {
		if err := checkDelegateParent(store, parent, in.CallerRunID, deps.withDefaults().Now()); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(in.Action) == "" {
		in.Action = "run"
	}
	// The parent's origin, not the child's, decides whether a disabled child
	// takes the hand-off: every delegated child runs unattended (issue #515).
	if ok, reason := cfg.CanDelegateFrom(parent.Skill, child, in.Action, chainStartedByHand(store, parent)); !ok {
		return nil, fmt.Errorf("delegate denied: %s", reason)
	}
	if in.Action != "run" {
		return nil, fmt.Errorf("delegate action %q is declarative only; only \"run\" dispatches a child (read outputs under output/%s)", in.Action, child)
	}
	opts := Options{
		Skill:        child,
		Var:          in.Var,
		VarSet:       true, // a delegate's var is an explicit override, never the child's config default (issue #166)
		ParentRunID:  parentRunID,
		DelegatePerm: in.Action,
		Handoff:      in.Handoff,
		TriggerKind:  "delegate",
		TriggerRef:   parentRunID,
		NoGit:        in.NoGit,
		NoNotify:     in.NoNotify,
		NoScore:      in.NoScore,
		// A child a skill starts runs in the skill's process tree, which holds
		// no channel credentials (and, sandboxed, cannot read daemon.env). It
		// queues its notification and the parent engine sends it.
		QueueNotify: !in.EngineParent,
		followUp:    in.EngineParent && in.FollowUp,
	}
	// checkDelegateParent proved the parent is the live calling run, so this
	// child is in the parent's process tree and, if the parent was sandboxed,
	// inside that sandbox already.
	if !in.EngineParent && strings.TrimSpace(in.CallerRunID) == parent.ID && parent.Sandbox == sandbox.ModeMacOS {
		opts.parentSandbox = parent.ID
	}
	return Run(ctx, cfg, opts, deps)
}

// deliverChildNotifications sends what the runs delegated from parent
// queued (Options.QueueNotify): a child's own result while its record is still
// pending, its provider and run failure alerts, and its approval card. A run
// that is itself a delegated child cannot send, so what its own children queued
// is sent here too, by the run that holds the credentials. Only items keyed by
// a run delegated from this parent (one delegatedRuns accepts) and naming that
// run's skill are sent. An approval card is rebuilt from the child's ledger
// record, so its buttons carry the child's run id (the approval poller
// resolves the tap to that run) and a card whose approval is no longer pending
// is dropped.
// Delivery is settled like any outbox item, so a failed channel stays queued
// for DrainOutbox. It returns the ledger paths of the child records it
// updated, for the parent's commit.
func deliverChildNotifications(ctx context.Context, cfg *config.File, store *ledger.Store, deps Deps, parent *ledger.Record, exec string, now time.Time) []string {
	runs, _ := delegatedRuns(cfg, store, parent)
	children := map[string]*ledger.Record{}
	for _, r := range runs {
		children[r.ID] = r.Record
	}
	if len(children) == 0 {
		return nil
	}
	items, err := channels.ListOutbox(cfg.WorkspaceDir)
	if err != nil {
		return nil
	}
	deps = deps.withDefaults()
	want := cfg.FindGrant(config.GrantWant{Cap: "sends_notifications", Runtime: exec}, now)
	var paths []string
	for _, item := range items {
		id, kind := item.RunID, ""
		for _, suffix := range []string{providerAlertSuffix, runFailureSuffix, approvalCardSuffix} {
			if base, ok := strings.CutSuffix(item.RunID, suffix); ok && children[base] != nil {
				id, kind = base, suffix
			}
		}
		r := children[id]
		if r == nil || item.Skill != r.Skill {
			continue
		}
		if kind == "" && r.Notify != ledger.NotifyPending {
			continue
		}
		msg := item.Message(cfg.WorkspaceDir)
		if kind == approvalCardSuffix {
			if r.Approval == nil || r.Approval.State != ledger.ApprovalPending {
				_ = channels.RemoveOutbox(cfg.WorkspaceDir, item.RunID)
				continue
			}
			msg = approvalCardMessage(cfg, r.Skill, r, msg.Telegram, msg.Slack)
		}
		res := deps.Notify.Send(ctx, msg)
		done := settleOutbox(cfg.WorkspaceDir, &item, res)
		if kind != approvalCardSuffix && (res.Status == ledger.NotifyDelivered || res.Status == ledger.NotifyPartial) && want != "" {
			_ = config.IncrDaily(cfg.WorkspaceDir, want, now)
		}
		if kind != "" {
			continue
		}
		switch {
		case done && len(item.Delivered) > 0:
			r.Notify = ledger.NotifyDelivered
		case res.Status != "":
			r.Notify = res.Status
		}
		if store.Save(r) == nil {
			paths = append(paths, filepath.Join("memory", "events", r.ID+".json"))
		}
	}
	return paths
}

// maxDelegateChain bounds the walk up a delegation chain, so a ledger with a
// parent cycle cannot hang a delegation.
const maxDelegateChain = 64

// chainStartedByHand reports whether the operator started rec's delegation
// chain by hand. A delegated run walks up to the run that started its chain;
// a manual run or a resume (the operator started that run itself, whatever its
// parent) is hand-started, and a schedule, event or heartbeat root is not. A
// parent it cannot load, or a chain too long to walk, counts as unattended.
func chainStartedByHand(store *ledger.Store, rec *ledger.Record) bool {
	for range maxDelegateChain {
		if rec == nil {
			return false
		}
		if ledger.StartedByHand(rec) {
			return true
		}
		if rec.TriggerKind != "delegate" || rec.ParentRunID == "" {
			return false
		}
		next, err := store.Load(rec.ParentRunID)
		if err != nil {
			return false
		}
		rec = next
	}
	return false
}

// checkDelegateParent refuses a parent that is not the live run asking to
// delegate. The parent must be in flight (running and inside its deadline);
// when the caller's run id is known it must be that run; and it must be the
// innermost run of its chain (no delegated child of it still in flight), so a
// running child cannot name its waiting parent to borrow the parent's rights.
func checkDelegateParent(store *ledger.Store, parent *ledger.Record, callerRunID string, now time.Time) error {
	if callerRunID = strings.TrimSpace(callerRunID); callerRunID != "" && callerRunID != parent.ID {
		return fmt.Errorf("delegate denied: parent run %s is not the calling run %s", parent.ID, callerRunID)
	}
	if parent.Status != ledger.StatusRunning {
		return fmt.Errorf("delegate denied: parent run %s is %s; only a run in flight can delegate", parent.ID, parent.Status)
	}
	if parent.Deadline != nil && now.After(*parent.Deadline) {
		return fmt.Errorf("delegate denied: parent run %s is past its deadline", parent.ID)
	}
	recs, err := store.List()
	if err != nil {
		return fmt.Errorf("delegate: list runs: %w", err)
	}
	for _, r := range recs {
		if r == nil || r.ParentRunID != parent.ID {
			continue
		}
		switch r.Status {
		case ledger.StatusPlanned, ledger.StatusDispatched, ledger.StatusAcknowledged, ledger.StatusRunning:
			return fmt.Errorf("delegate denied: parent run %s is waiting on its child %s; delegate from the innermost run", parent.ID, r.ID)
		}
	}
	return nil
}

// descendantRuns returns every run delegated from rootID, directly or through a
// chain of delegations, in the order recs lists them. A run delegated by a
// delegated run is part of the same delegation: it ran inside the root's omp
// call, so its ledger record, outputs and counters are the delegation's too. A
// parent cycle among unrelated records cannot be walked into, and loops end.
func descendantRuns(recs []*ledger.Record, rootID string) []*ledger.Record {
	children := map[string][]string{}
	for _, r := range recs {
		if r != nil && r.ParentRunID != "" {
			children[r.ParentRunID] = append(children[r.ParentRunID], r.ID)
		}
	}
	in := map[string]bool{rootID: true}
	for queue := []string{rootID}; len(queue) > 0; {
		id := queue[0]
		queue = queue[1:]
		for _, c := range children[id] {
			if !in[c] {
				in[c] = true
				queue = append(queue, c)
			}
		}
	}
	var out []*ledger.Record
	for _, r := range recs {
		if r != nil && r.ID != rootID && in[r.ID] {
			out = append(out, r)
		}
	}
	return out
}

// delegatedRun is a run delegated from a parent run that delegatedRuns
// accepted, with the write scope its skill is configured with.
type delegatedRun struct {
	*ledger.Record
	// WriteScope is the child skill's configured write_scope (aeon.toml, then
	// skill.toml), never the one its record states.
	WriteScope string
}

// delegatedRuns returns the runs delegated from root, directly or through a
// chain (descendantRuns), whose records the engine accepts, and why it ignored
// each other one. A delegated child runs as an engine process in the skill's
// own process tree, so the skill can write a record that looks like a child's;
// nothing a record claims is trusted on its own. A record is accepted only
// when its id is one the engine issues for its skill (ledger.NewID), it was
// dispatched with the "run" action, and the run it names as parent (root, or a
// run accepted here) may delegate to its skill under aeon.toml, the same
// CanDelegateFrom check Delegate made. Its write scope is taken from the
// skill's own config, so a record cannot claim a wider one. root is the
// engine's in-memory record of the parent run, not the copy on disk the skill
// could rewrite. A run delegated from an ignored record is ignored too.
func delegatedRuns(cfg *config.File, store *ledger.Store, root *ledger.Record) ([]delegatedRun, []string) {
	if cfg == nil || store == nil || root == nil {
		return nil, nil
	}
	recs, err := store.List()
	if err != nil {
		return nil, nil
	}
	desc := descendantRuns(recs, root.ID)
	if len(desc) == 0 {
		return nil, nil
	}
	attended := chainStartedByHand(store, root)
	scopes := map[string]string{}
	scopeOf := func(name string) (string, error) {
		if s, ok := scopes[name]; ok {
			return s, nil
		}
		sk, err := skill.Load(cfg.WorkspaceDir, name, cfg.Skill(name))
		if err != nil {
			return "", err
		}
		scopes[name] = sk.WriteScope
		return sk.WriteScope, nil
	}
	accepted := map[string]string{root.ID: root.Skill} // run id -> skill
	decided := map[string]bool{}
	var notes []string
	check := func(r *ledger.Record, parentSkill string) (string, string) {
		if !skill.ValidName(r.Skill) {
			return "", "its skill name is not valid"
		}
		if name, ok := ledger.SkillFromID(r.ID); !ok || name != r.Skill {
			return "", fmt.Sprintf("its run id was not issued for skill %s", r.Skill)
		}
		if r.DelegatePerm != "run" {
			return "", "it was not dispatched by delegate"
		}
		if ok, reason := cfg.CanDelegateFrom(parentSkill, r.Skill, "run", attended); !ok {
			return "", reason
		}
		ws, err := scopeOf(r.Skill)
		if err != nil {
			return "", err.Error()
		}
		return ws, ""
	}
	var out []delegatedRun
	for changed := true; changed; {
		changed = false
		for _, r := range desc {
			parentSkill, ok := accepted[r.ParentRunID]
			if decided[r.ID] || !ok {
				continue
			}
			decided[r.ID], changed = true, true
			ws, why := check(r, parentSkill)
			if why != "" {
				notes = append(notes, fmt.Sprintf("ignored delegated run record %s: %s", r.ID, why))
				continue
			}
			if r.WriteScope != ws {
				notes = append(notes, fmt.Sprintf("delegated run record %s states write_scope %.32q, but skill %s is configured %q; used the configured scope", r.ID, r.WriteScope, r.Skill, ws))
			}
			accepted[r.ID] = r.Skill
			out = append(out, delegatedRun{Record: r, WriteScope: ws})
		}
	}
	for _, r := range desc {
		if !decided[r.ID] {
			notes = append(notes, fmt.Sprintf("ignored delegated run record %s: its parent run %s was ignored", r.ID, r.ParentRunID))
		}
	}
	return out, notes
}

// delegatedChildAllow returns scope allow-list entries covering the legitimate
// write surface of every run spawned by root through delegation (§5),
// children and the runs they delegated in turn, and why any record that only
// looks like one was ignored (delegatedRuns). Each child ran its own scope
// cycle against its own allow-list during the parent's run; without folding
// those surfaces into the parent's allow-list, the parent's post-run
// Diff/Revert treats the child's ledger record and outputs as illegal writes
// and deletes them, erasing the delegation edge from `aeon trace`.
// Mirrors the parent's own allow-list construction in Run: scope.Allowed for
// the child skill's configured write_scope, plus any delegated write grants.
// An ignored record adds nothing, so what the parent wrote under its cover
// fails the parent's scope check like any other stray write.
func delegatedChildAllow(cfg *config.File, store *ledger.Store, root *ledger.Record) ([]string, []string) {
	runs, notes := delegatedRuns(cfg, store, root)
	var out []string
	for _, r := range runs {
		out = append(out, scope.Allowed(r.WriteScope, r.Skill, r.ID)...)
		out = append(out, cleanRelPaths(cfg.Skill(r.Skill).Permissions.Write)...)
		// The child's own engine bookkeeping lands during the parent's omp call
		// too: its notify outbox items (its result, its provider and run
		// failure alerts, its approval card) and thread state (keyed by the child run
		// and skill, so the parent cannot use them to queue its own messages)
		// and the skill-health ranking the engine regenerates after every run.
		out = append(out,
			"memory/outbox/"+r.ID+".json",
			"memory/outbox/"+r.ID+providerAlertSuffix+".json",
			"memory/outbox/"+r.ID+runFailureSuffix+".json",
			"memory/outbox/"+r.ID+approvalCardSuffix+".json",
			"memory/threads/telegram_"+r.Skill+".json",
			"memory/threads/slack_"+r.Skill+".json",
			"memory/skill-health",
			ImproveInboxRel(r.ID),
		)
	}
	return out, notes
}

// delegatedChildRecordPaths is the workspace-relative ledger record path of
// every run delegated by root, directly or through a chain, that
// delegatedRuns accepts.
func delegatedChildRecordPaths(cfg *config.File, store *ledger.Store, root *ledger.Record) map[string]bool {
	runs, _ := delegatedRuns(cfg, store, root)
	out := map[string]bool{}
	for _, r := range runs {
		out["memory/events/"+r.ID+".json"] = true
	}
	return out
}

// cleanRelPaths normalizes delegated write paths to workspace-relative slash
// form and drops anything empty or escaping the workspace.
func cleanRelPaths(paths []string) []string {
	var out []string
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" || filepath.IsAbs(p) {
			continue
		}
		p = filepath.ToSlash(filepath.Clean(p))
		if p == ".." || strings.HasPrefix(p, "../") || p == "." {
			continue
		}
		out = append(out, p)
	}
	return out
}
