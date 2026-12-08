package channels

import (
	"os"
	"path/filepath"
	"testing"
)

// TestOutboxRoundTrip pins the §11 durable outbox: a queued delivery survives to
// be listed and can be removed once delivered, so a completed run is not
// re-delivered after a channel/GitHub outage.
func TestOutboxRoundTrip(t *testing.T) {
	ws := t.TempDir()

	// Empty (missing dir) lists cleanly as nil, not an error.
	if items, err := ListOutbox(ws); err != nil || len(items) != 0 {
		t.Fatalf("empty outbox: items=%v err=%v", items, err)
	}

	a := OutboxItem{RunID: "run_a", Skill: "digest", Title: "t", Body: "hello", Telegram: true}
	b := OutboxItem{RunID: "run_b", Skill: "heartbeat", Body: "ok", Slack: true, Attempts: 2}
	if err := SaveOutbox(ws, a); err != nil {
		t.Fatal(err)
	}
	if err := SaveOutbox(ws, b); err != nil {
		t.Fatal(err)
	}

	items, err := ListOutbox(ws)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("want 2 queued, got %d", len(items))
	}
	got := map[string]OutboxItem{}
	for _, it := range items {
		got[it.RunID] = it
		if it.Updated.IsZero() {
			t.Errorf("%s missing Updated stamp", it.RunID)
		}
	}
	if got["run_a"].Body != "hello" || !got["run_a"].Telegram {
		t.Errorf("run_a round-trip mismatch: %+v", got["run_a"])
	}
	if got["run_b"].Attempts != 2 || !got["run_b"].Slack {
		t.Errorf("run_b round-trip mismatch: %+v", got["run_b"])
	}

	// Re-saving the same run id overwrites, not duplicates.
	if err := SaveOutbox(ws, OutboxItem{RunID: "run_a", Body: "v2"}); err != nil {
		t.Fatal(err)
	}
	items, _ = ListOutbox(ws)
	if len(items) != 2 {
		t.Fatalf("re-save should overwrite, got %d items", len(items))
	}

	// Delivered -> removed. Removing a missing id is a no-op, not an error.
	if err := RemoveOutbox(ws, "run_a"); err != nil {
		t.Fatal(err)
	}
	if err := RemoveOutbox(ws, "run_a"); err != nil {
		t.Fatalf("removing an absent item must be a no-op: %v", err)
	}
	items, _ = ListOutbox(ws)
	if len(items) != 1 || items[0].RunID != "run_b" {
		t.Fatalf("after remove want only run_b, got %+v", items)
	}
}

// TestDeadLetterAndRetry pins the poison-item path: an exhausted item is moved
// out of the active queue into the dead-letter store (so ListOutbox stops
// re-delivering it), and RetryDead moves it back with attempts reset so the next
// drain tries again.
func TestDeadLetterAndRetry(t *testing.T) {
	ws := t.TempDir()
	item := OutboxItem{RunID: "run_poison", Skill: "digest", Body: "hi", Telegram: true, Attempts: MaxOutboxAttempts, LastErr: "telegram: 500"}
	if err := SaveOutbox(ws, item); err != nil {
		t.Fatal(err)
	}

	if err := DeadLetter(ws, item); err != nil {
		t.Fatal(err)
	}
	// Moved out of the active queue, into dead.
	if pend, _ := ListOutbox(ws); len(pend) != 0 {
		t.Fatalf("dead-lettered item must leave the active queue, got %+v", pend)
	}
	dead, _ := ListDead(ws)
	if len(dead) != 1 || dead[0].RunID != "run_poison" {
		t.Fatalf("want run_poison dead-lettered, got %+v", dead)
	}
	if dead[0].LastErr != "telegram: 500" {
		t.Errorf("dead-letter should preserve last error, got %q", dead[0].LastErr)
	}

	// RetryDead requeues with a clean slate.
	if err := RetryDead(ws, "run_poison"); err != nil {
		t.Fatal(err)
	}
	if d, _ := ListDead(ws); len(d) != 0 {
		t.Fatalf("retry must clear the dead-letter copy, got %+v", d)
	}
	pend, _ := ListOutbox(ws)
	if len(pend) != 1 || pend[0].RunID != "run_poison" {
		t.Fatalf("retry must requeue the item, got %+v", pend)
	}
	if pend[0].Attempts != 0 || pend[0].LastErr != "" {
		t.Errorf("requeued item must reset attempts and error, got attempts=%d err=%q", pend[0].Attempts, pend[0].LastErr)
	}

	// Retrying an unknown id errors rather than silently succeeding.
	if err := RetryDead(ws, "nope"); err == nil {
		t.Error("RetryDead on an absent id should error")
	}
}

// TestRetryDeadRejectsPathIDs: `outbox retry ../../events/<run>` read the run's
// ledger record as a dead letter, queued it, then deleted the record.
func TestRetryDeadRejectsPathIDs(t *testing.T) {
	ws := t.TempDir()
	events := filepath.Join(ws, "memory", "events")
	if err := os.MkdirAll(events, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(events, "run_x.json")
	if err := os.WriteFile(rec, []byte(`{"run_id":"run_x","status":"completed"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(DeadDir(ws), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := RetryDead(ws, "../../events/run_x"); err == nil {
		t.Fatal("RetryDead accepted a path")
	}
	if _, err := os.Stat(rec); err != nil {
		t.Fatalf("ledger record gone: %v", err)
	}
	// A dead letter whose content names another run is not requeued.
	if err := os.WriteFile(filepath.Join(DeadDir(ws), "run_a.json"), []byte(`{"run_id":"run_b"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RetryDead(ws, "run_a"); err == nil {
		t.Fatal("RetryDead requeued a dead letter that holds another run")
	}
}
