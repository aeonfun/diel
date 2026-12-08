package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/heartbeat"
)

// TestOutboxListShowsRetryableIDs: `outbox list` prints each item's whole id,
// which is what `outbox retry` takes. A heartbeat share is keyed <run>-share,
// so a cut id would show it and its run's own item as the same row, and the
// printed id could never be retried.
func TestOutboxListShowsRetryableIDs(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n[omp]\nbinary = \"omp\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	chdir(t, ws)
	run := "run_20261008T060000Z_monolith_abc123"
	share := heartbeat.ShareOutboxID(run)
	if err := channels.SaveOutbox(ws, channels.OutboxItem{RunID: run, Skill: "monolith", Telegram: true}); err != nil {
		t.Fatal(err)
	}
	if err := channels.DeadLetter(ws, channels.OutboxItem{RunID: share, Skill: "monolith", Telegram: true, Attempts: 12}); err != nil {
		t.Fatal(err)
	}
	code, out := captureStdout(t, func() int { return cmdOutbox([]string{"list"}) })
	if code != 0 || !strings.Contains(out, run+" ") || !strings.Contains(out, share+" ") {
		t.Fatalf("list must print both whole ids (exit %d):\n%s", code, out)
	}
	if code, _ := captureStdout(t, func() int { return cmdOutbox([]string{"retry", share}) }); code != 0 {
		t.Fatalf("retry of the listed share id: exit %d", code)
	}
	if items, _ := channels.ListOutbox(ws); len(items) != 2 {
		t.Fatalf("the share must be requeued beside the run's item, got %+v", items)
	}
}
