package runner

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// TestRunDefersWhenSlotClaimed: if another dispatch already holds the slot claim
// for an idempotency key, a second Run for that key defers instead of creating a
// duplicate record - the compare-and-set guard that closes the resume race.
func TestRunDefersWhenSlotClaimed(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC)
	store := ledger.New(root)

	// A concurrent dispatch holds the claim for this key and has not released it.
	release, claimed, err := store.ClaimSlot("heartbeat|held", now, ledger.ClaimStale)
	if err != nil || !claimed {
		t.Fatalf("precondition claim failed: %v", err)
	}
	defer release()

	fake := &fakeOMP{writeOK: filepath.Join(root, "output", "heartbeat", "status.txt"), text: "HEARTBEAT_OK"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", IdempotencyKey: "heartbeat|held", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec != nil {
		t.Fatalf("a claimed slot must defer to nil, got record %s status %s", rec.ID, rec.Status)
	}
	if fake.calls != 0 {
		t.Fatalf("the model must not run for a deferred dispatch, calls=%d", fake.calls)
	}
	// No record should have been written for the deferred dispatch.
	list, _ := store.List()
	if len(list) != 0 {
		t.Fatalf("deferred dispatch must write no record, found %d", len(list))
	}
}

// TestRunPartialTwinKeepsSlot: a run reconciled partial (it died mid-engine, so
// a side effect may have landed) keeps its slot. A re-dispatch under the same
// key returns the partial twin instead of running the skill again; only an
// operator re-runs it by hand.
func TestRunPartialTwinKeepsSlot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC)
	store := ledger.New(root)
	partial := &ledger.Record{ID: "run_partial", Skill: "heartbeat", Status: ledger.StatusPartial, SkillSuccess: ledger.Bool(false), IdempotencyKey: "heartbeat|slot", CreatedAt: now.Add(-time.Hour)}
	if err := store.Save(partial); err != nil {
		t.Fatal(err)
	}

	fake := &fakeOMP{writeOK: filepath.Join(root, "output", "heartbeat", "status.txt"), text: "HEARTBEAT_OK"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", IdempotencyKey: "heartbeat|slot", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec == nil || rec.ID != "run_partial" {
		t.Fatalf("want the partial twin back, got %+v", rec)
	}
	if fake.calls != 0 {
		t.Fatalf("a partial slot must not run again, calls=%d", fake.calls)
	}
	if list, _ := store.List(); len(list) != 1 {
		t.Fatalf("no new record may be written, found %d", len(list))
	}
}
