package runner

import (
	"context"
	"slices"
	"testing"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// A message that failed to send (Telegram "chat not found" on an Actions
// run) waited for a scheduler tick to retry it, and the hand-run
// workflow_dispatch jobs after it ran none. RetryOutbox sends it, settles the
// record and commits both.
func TestRetryOutboxSendsQueuedAndCommits(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	cfg := failCfg(t, "anthropic", "anthropic")
	store := ledger.New(cfg.WorkspaceDir)
	rec := &ledger.Record{ID: "run_20261022T211134Z_bounty-radar_47f13f", Skill: "heartbeat", Status: ledger.StatusCompleted,
		SkillSuccess: ledger.Bool(true), Notify: ledger.NotifyFailed, CreatedAt: pauseNow}
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}
	item := channels.OutboxItem{RunID: rec.ID, Skill: "heartbeat", Title: "radar", Body: "picked", Telegram: true,
		Attempts: 1, LastErr: "telegram: sendMessage: http 400: chat not found"}
	if err := channels.SaveOutbox(cfg.WorkspaceDir, item); err != nil {
		t.Fatal(err)
	}
	n := &recordNotify{}
	g := &pathCaptureGit{}
	sent, err := RetryOutbox(context.Background(), cfg, Deps{Notify: n, Git: g}, false)
	if err != nil || sent != 1 || len(n.msgs) != 1 {
		t.Fatalf("sent = %d, err = %v, messages = %d; want the queued item delivered once", sent, err, len(n.msgs))
	}
	if q, _ := channels.ListOutbox(cfg.WorkspaceDir); len(q) != 0 {
		t.Fatalf("delivered item must leave the outbox: %+v", q)
	}
	got, err := store.Load(rec.ID)
	if err != nil || got.Notify != ledger.NotifyDelivered {
		t.Fatalf("record notify = %v (%v), want delivered", got.Notify, err)
	}
	for _, p := range []string{"memory/outbox", "memory/events", "memory/threads"} {
		if !slices.Contains(g.paths, p) {
			t.Fatalf("committed paths %v lack %s", g.paths, p)
		}
	}

	// --no-git sends but commits nothing.
	if err := channels.SaveOutbox(cfg.WorkspaceDir, item); err != nil {
		t.Fatal(err)
	}
	g = &pathCaptureGit{}
	if sent, err := RetryOutbox(context.Background(), cfg, Deps{Notify: n, Git: g}, true); err != nil || sent != 1 || len(g.paths) != 0 {
		t.Fatalf("no-git retry: sent = %d, err = %v, committed %v", sent, err, g.paths)
	}
}
