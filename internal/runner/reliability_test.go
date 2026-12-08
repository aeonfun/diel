package runner

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

type fakeNotify struct{ status string }

func (f fakeNotify) Send(ctx context.Context, m channels.Message) channels.Result {
	return channels.Result{
		Status:   f.status,
		Errors:   map[string]string{"telegram": "boom"},
		Rendered: channels.Delivery{Telegram: m.Body},
	}
}

func notifyCfg(t *testing.T, root string) *config.File {
	t.Helper()
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Channels.Telegram.Enabled = true
	cfg.Grants = map[string]config.Grant{"notify": {Capabilities: []string{"sends_notifications"}}}
	return cfg
}

func TestOutboxFirstOnFailure(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg := notifyCfg(t, root)
	deps := Deps{OMP: &fakeOMP{text: sentResult}, Git: noopGit{}, Notify: fakeNotify{status: "failed"}, Now: func() time.Time { return time.Now().UTC() }}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true}, deps)
	if err != nil {
		t.Fatal(err)
	}
	items, _ := channels.ListOutbox(root)
	if len(items) != 1 || items[0].RunID != rec.ID || items[0].Attempts != 1 {
		t.Fatalf("failed delivery must leave a queued outbox item, got %+v", items)
	}
}

func TestOutboxRemovedOnDelivery(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg := notifyCfg(t, root)
	deps := Deps{OMP: &fakeOMP{text: "HEARTBEAT_OK"}, Git: noopGit{}, Notify: fakeNotify{status: "delivered"}, Now: func() time.Time { return time.Now().UTC() }}
	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true}, deps); err != nil {
		t.Fatal(err)
	}
	items, _ := channels.ListOutbox(root)
	if len(items) != 0 {
		t.Fatalf("delivered run must leave no outbox item, got %+v", items)
	}
}

// TestDrainOutboxRetryCapAndBackoff covers the two DrainOutbox branches the
// happy-path drain tests leave open: a poison item that has exhausted its retry
// budget is dropped WITHOUT another send (so a wedged notification cannot retry
// forever and stall every maintenance tick), and a drain that fails again keeps
// the item queued with an incremented attempt count and the latest error.
func TestDrainOutboxRetryCapAndBackoff(t *testing.T) {
	t.Parallel()
	t.Run("poison item over the cap is dead-lettered without sending", func(t *testing.T) {
		root := t.TempDir()
		writeInstance(t, root)
		cfg := notifyCfg(t, root)
		store := ledger.New(root)
		if err := channels.SaveOutbox(root, channels.OutboxItem{
			RunID:    "poison",
			Skill:    "heartbeat",
			Title:    "t",
			Body:     "b",
			Telegram: true,
			Attempts: channels.MaxOutboxAttempts,
			Updated:  time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
		ok := &okNotify{}
		n, err := DrainOutbox(context.Background(), cfg, store, Deps{Notify: ok})
		if err != nil {
			t.Fatal(err)
		}
		if ok.n != 0 {
			t.Fatalf("a capped item must not be sent again, sends=%d", ok.n)
		}
		if n != 0 {
			t.Fatalf("delivered count = %d, want 0 (the item was dead-lettered, not delivered)", n)
		}
		if items, _ := channels.ListOutbox(root); len(items) != 0 {
			t.Fatalf("capped item must leave the active queue, got %+v", items)
		}
		// Retained for operator retry, not silently dropped.
		if dead, _ := channels.ListDead(root); len(dead) != 1 || dead[0].RunID != "poison" {
			t.Fatalf("capped item must be dead-lettered, got %+v", dead)
		}
	})

	t.Run("a send that fails into the cap is dead-lettered, not requeued", func(t *testing.T) {
		root := t.TempDir()
		writeInstance(t, root)
		cfg := notifyCfg(t, root)
		store := ledger.New(root)
		if err := channels.SaveOutbox(root, channels.OutboxItem{
			RunID:    "lastgasp",
			Skill:    "heartbeat",
			Title:    "t",
			Body:     "b",
			Telegram: true,
			Attempts: channels.MaxOutboxAttempts - 1,
			Updated:  time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
		n, err := DrainOutbox(context.Background(), cfg, store, Deps{Notify: failNotify{err: "http 500"}})
		if err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("a failed drain delivers nothing, n=%d", n)
		}
		if items, _ := channels.ListOutbox(root); len(items) != 0 {
			t.Fatalf("an item whose final attempt failed must not stay queued, got %+v", items)
		}
		dead, _ := channels.ListDead(root)
		if len(dead) != 1 || dead[0].RunID != "lastgasp" {
			t.Fatalf("item that exhausted its budget must be dead-lettered, got %+v", dead)
		}
		if dead[0].Attempts != channels.MaxOutboxAttempts || dead[0].LastErr == "" {
			t.Errorf("dead-letter should record the final attempt count and error, got %+v", dead[0])
		}
	})

	t.Run("repeated failure re-queues with a bumped attempt count", func(t *testing.T) {
		root := t.TempDir()
		writeInstance(t, root)
		cfg := notifyCfg(t, root)
		store := ledger.New(root)
		if err := channels.SaveOutbox(root, channels.OutboxItem{
			RunID:    "stubborn",
			Skill:    "heartbeat",
			Title:    "t",
			Body:     "b",
			Telegram: true,
			Attempts: 2,
			Updated:  time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
		n, err := DrainOutbox(context.Background(), cfg, store, Deps{Notify: failNotify{err: "http 500"}})
		if err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("a failed drain delivers nothing, n=%d", n)
		}
		items, _ := channels.ListOutbox(root)
		if len(items) != 1 || items[0].RunID != "stubborn" {
			t.Fatalf("a still-failing item must stay queued, got %+v", items)
		}
		if items[0].Attempts != 3 {
			t.Fatalf("attempts = %d, want 3 (2 + this drain)", items[0].Attempts)
		}
		if items[0].LastErr == "" {
			t.Fatalf("a failed drain must record LastErr, got %+v", items[0])
		}
	})
}

func TestReconcileReDispatchesWithSameKey(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	store := ledger.New(root)
	old := time.Now().UTC().Add(-2 * time.Hour)
	key := "heartbeat|2026-09-01T08:00:00Z"
	stuck := &ledger.Record{ID: "run_stuck", Skill: "heartbeat", Status: ledger.StatusDispatched, IdempotencyKey: key, CreatedAt: old, UpdatedAt: old}
	raw, _ := json.MarshalIndent(stuck, "", "  ")
	if err := ledger.WriteFileAtomic(store.Path(stuck.ID), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	deps := Deps{OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return time.Now().UTC() }}
	lost, _, retried, _, err := Maintain(context.Background(), cfg, Options{NoGit: true}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if lost != 1 || retried != 1 {
		t.Fatalf("lost=%d retried=%d, want 1/1", lost, retried)
	}
	// The original is lost; a fresh run with the same key completed.
	got, _ := store.Load("run_stuck")
	if got.Status != ledger.StatusLost {
		t.Fatalf("stuck run should be lost, got %s", got.Status)
	}
	list, _ := store.List()
	var redispatched *ledger.Record
	for _, r := range list {
		if r.ID != "run_stuck" && r.IdempotencyKey == key {
			redispatched = r
		}
	}
	if redispatched == nil || redispatched.Status != ledger.StatusCompleted {
		t.Fatalf("expected a completed re-dispatch with the same key, got %+v", redispatched)
	}
}

func TestReconcileRetryBudget(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := ledger.New(root)
	key := "digest|slot"
	// Two prior deaths already recorded for this key.
	for i, id := range []string{"lost1", "lost2"} {
		r := &ledger.Record{ID: id, Skill: "digest", Status: ledger.StatusLost, IdempotencyKey: key, CreatedAt: time.Unix(int64(i), 0).UTC()}
		raw, _ := json.MarshalIndent(r, "", "  ")
		if err := ledger.WriteFileAtomic(store.Path(id), append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().UTC().Add(-2 * time.Hour)
	stuck := &ledger.Record{ID: "run_stuck", Skill: "digest", Status: ledger.StatusDispatched, IdempotencyKey: key, CreatedAt: old, UpdatedAt: old}
	raw, _ := json.MarshalIndent(stuck, "", "  ")
	if err := ledger.WriteFileAtomic(store.Path("run_stuck"), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	lost, _, retries, err := ReconcileStuck(nil, store, time.Now().UTC(), 45*time.Minute)
	if err != nil || lost != 1 {
		t.Fatalf("lost=%d err=%v", lost, err)
	}
	// Third death for the key exhausts the budget: no more retries.
	if len(retries) != 0 {
		t.Fatalf("retry budget should be exhausted, got %v", retries)
	}
}
