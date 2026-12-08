package channels

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/aeonfun/aeon-next/internal/channels/format"
)

// telegramCapture is a RoundTripper standing in for the Telegram Bot API: it
// records every sendMessage payload in order and answers each with a fresh
// message id, so a test can see how a message was split and chained.
type telegramCapture struct {
	sent   []map[string]any
	nextID int64
	failAt int // 1-based call that fails with a 500; 0 never fails
}

func (c *telegramCapture) RoundTrip(r *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(r.Body)
	var p map[string]any
	_ = json.Unmarshal(b, &p)
	c.sent = append(c.sent, p)
	if c.failAt == len(c.sent) {
		return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader("boom")), Header: http.Header{}}, nil
	}
	c.nextID++
	body := fmt.Sprintf(`{"ok":true,"result":{"message_id":%d}}`, c.nextID)
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
}

// TestSendMissingCredentialsFails: an enabled channel with no credentials is a
// failed delivery, not a skip, so the outbox keeps the item instead of
// deleting a message the operator turned a channel on for.
func TestSendMissingCredentialsFails(t *testing.T) {
	t.Setenv("TELEGRAM_BOT_TOKEN", "")
	t.Setenv("TELEGRAM_CHAT_ID", "")
	t.Setenv("SLACK_WEBHOOK_URL", "")
	res := New().Send(context.Background(), Message{Title: "t", Body: "b", Telegram: true, Slack: true})
	if res.Status != StatusFailed {
		t.Fatalf("missing credentials must fail, got %q", res.Status)
	}
	if !strings.Contains(res.Errors["telegram"], "TELEGRAM_BOT_TOKEN") || !strings.Contains(res.Errors["slack"], "SLACK_WEBHOOK_URL") {
		t.Fatalf("errors must name the missing settings: %+v", res.Errors)
	}
	item := OutboxItem{RunID: "r", Telegram: true, Slack: true}
	if item.Record(res) {
		t.Fatal("an item whose channels all lack credentials must stay queued")
	}
	// No channel requested at all is still a skip.
	if got := New().Send(context.Background(), Message{Title: "t"}); got.Status != StatusSkipped {
		t.Fatalf("no channel requested should skip, got %q", got.Status)
	}
}

// TestSendPartialKeepsFailedChannel: Slack accepting while Telegram fails is a
// partial delivery. The outbox item remembers the Slack receipt, so the retry
// asks for Telegram only and Slack never gets a duplicate.
func TestSendPartialKeepsFailedChannel(t *testing.T) {
	slackHits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slackHits++
		w.WriteHeader(200)
	}))
	defer srv.Close()
	t.Setenv("SLACK_WEBHOOK_URL", srv.URL)
	t.Setenv("TELEGRAM_BOT_TOKEN", "")
	t.Setenv("TELEGRAM_CHAT_ID", "")

	n := New()
	n.Client = srv.Client()
	item := OutboxItem{RunID: "r1", Title: "t", Body: "b", Telegram: true, Slack: true}
	res := n.Send(context.Background(), item.Message(""))
	if res.Status != StatusPartial {
		t.Fatalf("telegram failed + slack ok must be partial, got %+v", res)
	}
	if item.Record(res) {
		t.Fatal("a partial delivery must not finish the item")
	}
	if got := item.Pending(); len(got) != 1 || got[0] != "telegram" {
		t.Fatalf("only telegram should be pending, got %v", got)
	}
	retry := item.Message("")
	if !retry.Telegram || retry.Slack {
		t.Fatalf("retry must target telegram only: %+v", retry)
	}

	// The retry reaches Telegram; the item is then done and Slack was hit once.
	tc := &telegramCapture{}
	t.Setenv("TELEGRAM_BOT_TOKEN", "tok")
	t.Setenv("TELEGRAM_CHAT_ID", "1")
	n.Client = &http.Client{Transport: tc}
	res = n.Send(context.Background(), retry)
	if res.Status != StatusDelivered || !item.Record(res) {
		t.Fatalf("retry should deliver and finish the item: %+v", res)
	}
	if slackHits != 1 || len(tc.sent) != 1 {
		t.Fatalf("slack hits = %d, telegram sends = %d; want 1 and 1", slackHits, len(tc.sent))
	}
}

// TestSplitTelegramRuneSafe: a long body splits into parts under the limit that
// are each valid UTF-8, prefer a newline break, carry an (i/N) marker, and
// reassemble to the original text.
func TestSplitTelegramRuneSafe(t *testing.T) {
	line := strings.Repeat("héllo wörld 🚀 ", 20) // multi-byte runes throughout
	text := strings.Repeat(line+"\n", 40)
	parts := format.SplitTelegramHTML(text, telegramLimit)
	if len(parts) < 2 {
		t.Fatalf("expected several parts, got %d", len(parts))
	}
	var rebuilt []string
	for i, p := range parts {
		if len(p) > telegramLimit {
			t.Fatalf("part %d is %d bytes, over %d", i, len(p), telegramLimit)
		}
		if !utf8.ValidString(p) {
			t.Fatalf("part %d cut inside a rune", i)
		}
		marker := fmt.Sprintf("\n(%d/%d)", i+1, len(parts))
		if !strings.HasSuffix(p, marker) {
			t.Fatalf("part %d lacks marker %q", i, marker)
		}
		body := strings.TrimSuffix(p, marker)
		if i < len(parts)-1 && !strings.HasSuffix(body, line) {
			t.Fatalf("part %d did not break at a line end: %q", i, body[len(body)-20:])
		}
		rebuilt = append(rebuilt, body)
	}
	if got := strings.Join(rebuilt, "\n"); got != text {
		t.Fatal("parts do not reassemble to the original text")
	}

	// No newline to break at: the cut still lands on a rune boundary.
	solid := strings.Repeat("é", 5000)
	for i, p := range format.SplitTelegramHTML(solid, telegramLimit) {
		if !utf8.ValidString(p) || len(p) > telegramLimit {
			t.Fatalf("solid part %d invalid (%d bytes)", i, len(p))
		}
	}
	if got := format.SplitTelegramHTML("short", telegramLimit); len(got) != 1 || got[0] != "short" {
		t.Fatalf("a short message must go out unchanged: %q", got)
	}
}

// TestTelegramSendsAllParts: every part of a long message is sent in order, the
// first replies to the thread's previous message and each later part to the one
// before it, the forum topic rides on every part, an approval keyboard only on
// the last, and the thread then continues from the last part.
func TestTelegramSendsAllParts(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("TELEGRAM_BOT_TOKEN", "tok")
	t.Setenv("TELEGRAM_CHAT_ID", "1")
	t.Setenv("TELEGRAM_MESSAGE_THREAD_ID", "9")
	if err := saveMessageID(ws, "telegram", "digest", 500); err != nil {
		t.Fatal(err)
	}
	tc := &telegramCapture{}
	n := HTTP{Client: &http.Client{Transport: tc}}
	body := strings.Repeat("paragraph of text\n", 600)
	res := n.Send(context.Background(), Message{
		Title: "digest", Body: body, Telegram: true, ThreadKey: "digest", Workspace: ws,
		Approval: &ApprovalPrompt{RunID: "run_1"},
	})
	if res.Status != StatusDelivered {
		t.Fatalf("%+v", res)
	}
	if len(tc.sent) < 2 {
		t.Fatalf("expected the long message split into parts, got %d sends", len(tc.sent))
	}
	var joined strings.Builder
	for i, p := range tc.sent {
		wantReply := float64(500)
		if i > 0 {
			wantReply = float64(i) // the id the previous part was answered with
		}
		if p["reply_to_message_id"] != wantReply {
			t.Fatalf("part %d replies to %v, want %v", i, p["reply_to_message_id"], wantReply)
		}
		if p["message_thread_id"] != float64(9) {
			t.Fatalf("part %d lost the forum topic", i)
		}
		_, hasKB := p["reply_markup"]
		if hasKB != (i == len(tc.sent)-1) {
			t.Fatalf("part %d reply_markup = %v; only the last part carries it", i, hasKB)
		}
		joined.WriteString(p["text"].(string))
	}
	if strings.Count(joined.String(), "paragraph of text") != 600 {
		t.Fatal("some of the message was not sent")
	}
	if got := lastMessageID(ws, "telegram", "digest"); got != int64(len(tc.sent)) {
		t.Fatalf("thread should continue from the last part, got %d", got)
	}
}

// TestTelegramPartFailureFailsChannel: a part that fails mid-message fails the
// channel so the outbox retries it rather than recording a delivery.
func TestTelegramPartFailureFailsChannel(t *testing.T) {
	t.Setenv("TELEGRAM_BOT_TOKEN", "tok")
	t.Setenv("TELEGRAM_CHAT_ID", "1")
	tc := &telegramCapture{failAt: 2}
	n := HTTP{Client: &http.Client{Transport: tc}}
	res := n.Send(context.Background(), Message{Title: "t", Body: strings.Repeat("x\n", 5000), Telegram: true})
	if res.Status != StatusFailed || !strings.Contains(res.Errors["telegram"], "part 2/") {
		t.Fatalf("a failed part must fail telegram: %+v", res)
	}
}

// TestRenderSlackTruncatesOnRune: the Slack cap never leaves a partial rune.
func TestRenderSlackTruncatesOnRune(t *testing.T) {
	got := RenderSlack("t", strings.Repeat("é", 30000), Info)
	if !utf8.ValidString(got) || !strings.HasSuffix(got, "[truncated]") {
		t.Fatal("slack truncation must be rune-safe and labeled")
	}
}
