package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// TestDrainOutboxSendsOnlyThisExecutorsItems: the outbox is committed, so an
// Actions tick and a laptop tick both list it. Each retries only what it queued,
// and an item from before items were stamped is retried by the owner alone, so
// no message goes out twice.
func TestDrainOutboxSendsOnlyThisExecutorsItems(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	for _, c := range []struct {
		owner string
		sent  []string
	}{
		{"local", []string{"run_legacy", "run_local"}},
		{"actions", []string{"run_local"}},
	} {
		t.Run(c.owner, func(t *testing.T) {
			root := t.TempDir()
			writeInstance(t, root)
			cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
			if err != nil {
				t.Fatal(err)
			}
			cfg.Scheduler.Owner = c.owner
			for _, it := range []channels.OutboxItem{
				{RunID: "run_local", Telegram: true, Executor: "local"},
				{RunID: "run_actions", Telegram: true, Executor: "actions"},
			} {
				if err := channels.SaveOutbox(root, it); err != nil {
					t.Fatal(err)
				}
			}
			raw, _ := json.Marshal(channels.OutboxItem{RunID: "run_legacy", Telegram: true})
			if err := os.WriteFile(filepath.Join(channels.OutboxDir(root), "run_legacy.json"), raw, 0o644); err != nil {
				t.Fatal(err)
			}
			n := &recordNotify{}
			delivered, err := DrainOutbox(context.Background(), cfg, ledger.New(root), Deps{Notify: n})
			if err != nil || delivered != len(c.sent) || len(n.msgs) != len(c.sent) {
				t.Fatalf("delivered %d sends %d err %v, want %d", delivered, len(n.msgs), err, len(c.sent))
			}
			left, _ := channels.ListOutbox(root)
			var ids []string
			for _, it := range left {
				ids = append(ids, it.RunID)
			}
			for _, id := range c.sent {
				if slices.Contains(ids, id) {
					t.Fatalf("%s still queued after its drain: %v", id, ids)
				}
			}
			if !slices.Contains(ids, "run_actions") {
				t.Fatalf("the Actions item was taken off a laptop drain: %v", ids)
			}
		})
	}
}
