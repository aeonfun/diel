package runner

import (
	"testing"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
)

// TestWithChannelsAppliesLinkPreviews: [channels.telegram] link_previews reaches
// the production notifier, and an injected fake is left untouched.
func TestWithChannelsAppliesLinkPreviews(t *testing.T) {
	t.Parallel()
	cfg := &config.File{}
	cfg.Channels.Telegram.LinkPreviews = true
	d := Deps{Notify: channels.New()}.withChannels(cfg)
	if h, ok := d.Notify.(channels.HTTP); !ok || !h.TelegramLinkPreviews {
		t.Fatalf("link previews not applied: %#v", d.Notify)
	}
	cfg.Channels.Telegram.LinkPreviews = false
	if h := d.withChannels(cfg).Notify.(channels.HTTP); h.TelegramLinkPreviews {
		t.Fatal("turning link previews off must reach the notifier")
	}
	fake := &tickNotifier{}
	if got := (Deps{Notify: fake}).withChannels(cfg).Notify; got != fake {
		t.Fatalf("a fake notifier must be kept, got %#v", got)
	}
}

// TestWithChannelsRichMessagesDefaultOn: rich messages reach the notifier when
// rich_messages is unset, and not when it is explicitly false.
func TestWithChannelsRichMessagesDefaultOn(t *testing.T) {
	t.Parallel()
	cfg := &config.File{}
	if h := (Deps{Notify: channels.New()}).withChannels(cfg).Notify.(channels.HTTP); !h.TelegramRichMessages {
		t.Fatal("unset rich_messages must be on")
	}
	off := false
	cfg.Channels.Telegram.RichMessages = &off
	if h := (Deps{Notify: channels.New()}).withChannels(cfg).Notify.(channels.HTTP); h.TelegramRichMessages {
		t.Fatal("rich_messages = false must turn it off")
	}
}
