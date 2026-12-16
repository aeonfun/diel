package channels

import "testing"

func TestOutboxDrainsOn(t *testing.T) {
	for _, c := range []struct {
		stamp, exec, owner string
		want               bool
	}{
		{"local", "local", "actions", true},
		{"local", "actions", "actions", false},
		{"actions", "actions", "local", true},
		{"actions", "local", "local", false},
		{"", "local", "local", true},
		{"", "actions", "local", false},
		{"", "actions", "actions", true},
		{"", "local", "actions", false},
	} {
		i := OutboxItem{RunID: "r", Executor: c.stamp}
		if got := i.DrainsOn(c.exec, c.owner); got != c.want {
			t.Errorf("item from %q on %s (owner %s): DrainsOn = %v, want %v", c.stamp, c.exec, c.owner, got, c.want)
		}
	}
}

// TestSaveOutboxStampsExecutor: a new item is stamped with the executor that
// queued it, and a save never moves an item to another executor.
func TestSaveOutboxStampsExecutor(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("GITHUB_ACTIONS", "true")
	if err := SaveOutbox(ws, OutboxItem{RunID: "run_a", Telegram: true}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_ACTIONS", "")
	if err := SaveOutbox(ws, OutboxItem{RunID: "run_b", Telegram: true}); err != nil {
		t.Fatal(err)
	}
	items, err := ListOutbox(ws)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, it := range items {
		got[it.RunID] = it.Executor
	}
	if got["run_a"] != "actions" || got["run_b"] != "local" {
		t.Fatalf("stamps %v", got)
	}
	// A retry saved on the other executor keeps the original stamp.
	a := items[0]
	if a.RunID != "run_a" {
		a = items[1]
	}
	a.Attempts++
	if err := SaveOutbox(ws, a); err != nil {
		t.Fatal(err)
	}
	items, _ = ListOutbox(ws)
	for _, it := range items {
		if it.RunID == "run_a" && it.Executor != "actions" {
			t.Fatalf("resave moved run_a to %q", it.Executor)
		}
	}
}
