package runner

import (
	"context"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

const disabledHeartbeatRefusal = "skill heartbeat is disabled; set [skills.heartbeat] enabled = true to let monolith delegate to it"

// childRecords lists the runs delegated by parentRunID.
func childRecords(t *testing.T, store *ledger.Store, parentRunID string) []*ledger.Record {
	t.Helper()
	recs, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	var out []*ledger.Record
	for _, r := range recs {
		if r != nil && r.ParentRunID == parentRunID {
			out = append(out, r)
		}
	}
	return out
}

// TestDelegateDisabledChildByParentOrigin: a disabled child refuses a hand-off
// whose chain no operator started by hand (a schedule, an event, the heartbeat
// loop, or a delegated run under one), and creates no child record. A chain
// the operator started (`aeon run`, a resume) may still hand off to it,
// and an enabled child takes a hand-off from any parent (issue #515).
func TestDelegateDisabledChildByParentOrigin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		kind    string // the root run's trigger kind
		chained bool   // the parent is a delegated child of the root
		enabled bool
		allowed bool
	}{
		{"scheduled parent, disabled child", "schedule", false, false, false},
		{"event parent, disabled child", "event", false, false, false},
		{"reactive parent, disabled child", "reactive", false, false, false},
		{"heartbeat parent, disabled child", "heartbeat", false, false, false},
		{"unknown origin, disabled child", "", false, false, false},
		{"chain under a schedule, disabled child", "schedule", true, false, false},
		{"hand-started parent, disabled child", "manual", false, false, true},
		{"resumed parent, disabled child", "resume", false, false, true},
		{"chain under a hand-started run, disabled child", "manual", true, false, true},
		{"scheduled parent, enabled child", "schedule", false, true, true},
		{"hand-started parent, enabled child", "manual", false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, store, fake, deps, now := delegateFixture(t)
			hb := cfg.Skill("heartbeat")
			hb.Enabled = tc.enabled
			cfg.Skills["heartbeat"] = hb
			parent := &ledger.Record{ID: "run_parent", Skill: "monolith", Status: ledger.StatusRunning, TriggerKind: tc.kind, CreatedAt: now}
			if tc.chained {
				root := &ledger.Record{ID: "run_root", Skill: "router", Status: ledger.StatusRunning, TriggerKind: tc.kind, CreatedAt: now}
				if err := store.Save(root); err != nil {
					t.Fatal(err)
				}
				parent.TriggerKind, parent.TriggerRef, parent.ParentRunID = "delegate", root.ID, root.ID
			}
			if err := store.Save(parent); err != nil {
				t.Fatal(err)
			}
			rec, err := Delegate(context.Background(), cfg, parent.ID, "heartbeat", DelegateOptions{Action: "run", CallerRunID: parent.ID}, deps)
			kids := childRecords(t, store, parent.ID)
			if !tc.allowed {
				if err == nil || !strings.Contains(err.Error(), disabledHeartbeatRefusal) {
					t.Fatalf("delegation must be refused with %q, got rec=%v err=%v", disabledHeartbeatRefusal, rec, err)
				}
				if rec != nil || len(kids) != 0 || fake.calls != 0 {
					t.Fatalf("a refused delegation must create no child: rec=%v children=%d calls=%d", rec, len(kids), fake.calls)
				}
				return
			}
			if err != nil {
				t.Fatalf("delegation must pass: %v", err)
			}
			if rec == nil || rec.ParentRunID != parent.ID || len(kids) != 1 {
				t.Fatalf("child edge missing: rec=%+v children=%d", rec, len(kids))
			}
		})
	}
}

// TestHeartbeatDelegateRefusesDisabledChild: the heartbeat loop runs
// unattended, so its hand-off to a skill the operator left disabled is refused
// with the fix in the error, and no child record is written. Enabling the
// child lets the same hand-off through (issue #515).
func TestHeartbeatDelegateRefusesDisabledChild(t *testing.T) {
	t.Parallel()
	cfg, store, fake, deps, now := delegateFixture(t)
	m := cfg.Skill("monolith")
	m.Enabled = true
	cfg.Skills["monolith"] = m
	hb := cfg.Skill("heartbeat")
	hb.Enabled = false
	cfg.Skills["heartbeat"] = hb
	// The loop delegates for the monolith run it has just finished.
	done := now
	tick := &ledger.Record{ID: "run_tick", Skill: "monolith", Status: ledger.StatusCompleted, SkillSuccess: ledger.Bool(true), TriggerKind: "heartbeat", CreatedAt: now, CompletedAt: &done}
	if err := store.Save(tick); err != nil {
		t.Fatal(err)
	}
	_, tdeps := heartbeatWiring(cfg, deps)
	child, err := tdeps.Delegate(context.Background(), tick.ID, "heartbeat", "", nil)
	if err == nil || !strings.Contains(err.Error(), disabledHeartbeatRefusal) {
		t.Fatalf("the loop's hand-off to a disabled skill must be refused with %q, got %v", disabledHeartbeatRefusal, err)
	}
	if child != nil || fake.calls != 0 {
		t.Fatalf("no child may run: child=%v calls=%d", child, fake.calls)
	}
	if kids := childRecords(t, store, tick.ID); len(kids) != 0 {
		t.Fatalf("a refused hand-off must write no child record, got %d", len(kids))
	}

	hb.Enabled = true
	cfg.Skills["heartbeat"] = hb
	child, err = tdeps.Delegate(context.Background(), tick.ID, "heartbeat", "", nil)
	if err != nil {
		t.Fatalf("an enabled child must take the loop's hand-off: %v", err)
	}
	if child == nil || child.ParentRunID != tick.ID {
		t.Fatalf("child edge missing: %+v", child)
	}
}
