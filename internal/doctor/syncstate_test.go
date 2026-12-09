package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
)

// What a failed unpublished ingest, a kept-upstream sync conflict and a dead
// letter leave behind shows in doctor, not only on a notification channel.
func TestSyncStateFindings(t *testing.T) {
	ws := t.TempDir()
	now := time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC)
	if f := syncStateFindings(ws, now); len(f) != 0 {
		t.Fatalf("a clean workspace: %+v", f)
	}
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("memory/unpublished-ingested.json", `{"applied":{},"failed":{"unpublished-48-1":"2026-12-09T02:40:00Z","unpublished-1-1":"2026-11-01T00:00:00Z"}}`)
	write("memory/conflicts/20261209T024000Z.json", `{"dir":"memory/conflicts/20261209T024000Z","paths":["output/heartbeat/latest.md"],"at":"2026-12-09T02:40:00Z"}`)
	if err := channels.DeadLetter(ws, channels.OutboxItem{RunID: "run_x", Skill: "heartbeat", Attempts: 12, LastErr: "telegram: 401"}); err != nil {
		t.Fatal(err)
	}
	f := syncStateFindings(ws, now)
	if b := SyncStateBrief(ws, now); len(b) != 2 || !strings.Contains(b[0], "1 unpublished Actions artifact(s)") || !strings.Contains(b[1], "1 notification(s) dead-lettered") {
		t.Fatalf("status brief = %q", b)
	}
	if !has(f, "warn", "unpublished-48-1") || !has(f, "warn", "aeon fetch --unpublished") || has(f, "warn", "unpublished-1-1") {
		t.Fatalf("failed ingest (an expired artifact left out): %+v", f)
	}
	if has(f, "warn", "pull --rebase") {
		t.Fatalf("the recovery must not rebase main's pushed commits: %+v", f)
	}
	if !has(f, "warn", "memory/conflicts/20261209T024000Z/") || !has(f, "warn", "output/heartbeat/latest.md") {
		t.Fatalf("conflict batch: %+v", f)
	}
	if !has(f, "warn", "1 notification(s) dead-lettered") || !has(f, "warn", "telegram: 401") || !has(f, "warn", "aeon outbox retry") {
		t.Fatalf("dead letter: %+v", f)
	}
	// Removing the batch, as the warning says, clears it.
	if !has(f, "warn", "git rm -r -q memory/conflicts/20261209T024000Z memory/conflicts/20261209T024000Z.json") {
		t.Fatalf("conflict warning must name the exact removal: %+v", f)
	}
	if err := os.RemoveAll(filepath.Join(ws, "memory", "conflicts")); err != nil {
		t.Fatal(err)
	}
	if has(syncStateFindings(ws, now), "warn", "sync conflict batch") {
		t.Fatal("conflict warning stays after the batch is removed")
	}
}
