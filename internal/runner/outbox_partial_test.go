package runner

import (
	"context"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// channelNotify answers each send per channel: a channel listed in fail errors,
// any other requested channel succeeds. It records what every send asked for.
type channelNotify struct {
	fail map[string]bool
	sent []channels.Message
}

func (c *channelNotify) Send(_ context.Context, m channels.Message) channels.Result {
	c.sent = append(c.sent, m)
	res := channels.Result{Receipts: map[string]string{}, Errors: map[string]string{}}
	ok, bad := 0, 0
	for ch, want := range map[string]bool{"telegram": m.Telegram, "slack": m.Slack} {
		if !want {
			continue
		}
		if c.fail[ch] {
			res.Errors[ch] = "boom"
			bad++
		} else {
			res.Receipts[ch] = "ok"
			ok++
		}
	}
	switch {
	case bad == 0 && ok > 0:
		res.Status = channels.StatusDelivered
	case bad > 0 && ok > 0:
		res.Status = channels.StatusPartial
	case bad > 0:
		res.Status = channels.StatusFailed
	default:
		res.Status = channels.StatusSkipped
	}
	return res
}

// TestPartialDeliveryKeepsFailedChannelQueued: a run whose Slack copy lands but
// whose Telegram copy fails keeps the item queued for Telegram only. The drain
// then retries Telegram alone (Slack never gets a duplicate), and once Telegram
// lands the item is removed and the run reads delivered.
func TestPartialDeliveryKeepsFailedChannelQueued(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg := notifyCfg(t, root)
	cfg.Channels.Slack.Enabled = true
	now := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	n := &channelNotify{fail: map[string]bool{"telegram": true}}
	deps := Deps{OMP: &fakeOMP{text: sentResult}, Git: noopGit{}, Notify: n, Now: func() time.Time { return now }}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Notify != ledger.NotifyPartial {
		t.Fatalf("notify = %q, want partial", rec.Notify)
	}
	items, _ := channels.ListOutbox(root)
	if len(items) != 1 || items[0].Attempts != 1 {
		t.Fatalf("partial delivery must keep the item queued, got %+v", items)
	}
	if got := items[0].Pending(); len(got) != 1 || got[0] != "telegram" {
		t.Fatalf("only telegram should be pending, got %v (delivered %v)", got, items[0].Delivered)
	}
	if used := config.DailyUsed(root, "notify", now); used != 1 {
		t.Fatalf("a partial delivery is one notification action, got %d", used)
	}

	// Telegram recovers: the drain sends to Telegram only and finishes the item.
	n.fail = nil
	n.sent = nil
	store := ledger.New(root)
	delivered, err := DrainOutbox(context.Background(), cfg, store, Deps{Notify: n})
	if err != nil || delivered != 1 {
		t.Fatalf("drain delivered=%d err=%v, want 1", delivered, err)
	}
	if len(n.sent) != 1 || !n.sent[0].Telegram || n.sent[0].Slack {
		t.Fatalf("the retry must target telegram only, got %+v", n.sent)
	}
	if items, _ := channels.ListOutbox(root); len(items) != 0 {
		t.Fatalf("a fully delivered item must leave the outbox, got %+v", items)
	}
	got, err := store.Load(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Notify != ledger.NotifyDelivered {
		t.Fatalf("notify after the retry = %q, want delivered", got.Notify)
	}
}

// TestMissingCredentialsStayQueued: with a channel enabled but its credentials
// unset, the real notifier fails the send, so the run's notification stays in
// the outbox (and reaches the dead-letter store once its attempts run out)
// instead of being deleted as skipped.
func TestMissingCredentialsStayQueued(t *testing.T) {
	t.Setenv("TELEGRAM_BOT_TOKEN", "")
	t.Setenv("TELEGRAM_CHAT_ID", "")
	root := t.TempDir()
	writeInstance(t, root)
	cfg := notifyCfg(t, root)
	deps := Deps{OMP: &fakeOMP{text: sentResult}, Git: noopGit{}, Notify: channels.New(), Now: func() time.Time { return time.Now().UTC() }}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Notify != ledger.NotifyFailed {
		t.Fatalf("notify = %q, want failed", rec.Notify)
	}
	items, _ := channels.ListOutbox(root)
	if len(items) != 1 || items[0].RunID != rec.ID {
		t.Fatalf("a message with no channel credentials must stay queued, got %+v", items)
	}
	// Spend the remaining attempts: the item is dead-lettered, never dropped.
	store := ledger.New(root)
	for i := 0; i < channels.MaxOutboxAttempts; i++ {
		if _, err := DrainOutbox(context.Background(), cfg, store, deps); err != nil {
			t.Fatal(err)
		}
	}
	if items, _ := channels.ListOutbox(root); len(items) != 0 {
		t.Fatalf("an exhausted item must leave the active queue, got %+v", items)
	}
	if dead, _ := channels.ListDead(root); len(dead) != 1 || dead[0].RunID != rec.ID {
		t.Fatalf("an exhausted item must be dead-lettered, got %+v", dead)
	}
}
