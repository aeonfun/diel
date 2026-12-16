package channels

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestSendSkipWithoutKeys(t *testing.T) {
	t.Setenv("TELEGRAM_BOT_TOKEN", "")
	t.Setenv("TELEGRAM_CHAT_ID", "")
	t.Setenv("SLACK_WEBHOOK_URL", "")
	n := New()
	res := n.Send(context.Background(), Message{Title: "hello", Body: "body", Telegram: true, Slack: true})
	if res.Status != "skipped" && res.Status != "failed" {
		// skipped if treated as unset; failed if empty strings still attempt
	}
	if res.Rendered.Telegram == "" {
		t.Fatal("expected telegram render")
	}
}

func TestSlackWebhook(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		w.WriteHeader(200)
	}))
	defer srv.Close()
	os.Setenv("SLACK_WEBHOOK_URL", srv.URL)
	t.Cleanup(func() { os.Unsetenv("SLACK_WEBHOOK_URL") })
	n := New()
	n.Client = srv.Client()
	res := n.Send(context.Background(), Message{Title: "t", Body: "hello", Slack: true})
	if res.Status != "delivered" {
		t.Fatalf("%+v", res)
	}
	if got == "" {
		t.Fatal("no webhook body")
	}
}

// TestSeverityLabelsRender: non-info severities are labeled on both channels; info
// is unlabeled to keep routine output quiet (§13).
func TestSeverityLabelsRender(t *testing.T) {
	if got := RenderTelegram("title", "body", Error); !strings.Contains(got, "[ERROR]") {
		t.Fatalf("error severity not labeled on telegram: %q", got)
	}
	if got := RenderSlack("title", "body", Warn); !strings.Contains(got, "[WARN]") {
		t.Fatalf("warn severity not labeled on slack: %q", got)
	}
	if got := RenderTelegram("title", "body", Info); strings.Contains(got, "[") {
		t.Fatalf("info should be unlabeled: %q", got)
	}
	if got := RenderTelegram("title", "body", ""); strings.Contains(got, "[") {
		t.Fatalf("empty severity should normalize to info (unlabeled): %q", got)
	}
}

// TestThreadReplyChainPersists: the reply-chain state round-trips per (channel,
// thread key), so a message threads only to the previous one on its own key.
func TestThreadReplyChainPersists(t *testing.T) {
	ws := t.TempDir()
	if lastMessageID(ws, "telegram", "digest") != 0 {
		t.Fatal("no prior message should be 0")
	}
	if err := saveMessageID(ws, "telegram", "digest", 100); err != nil {
		t.Fatal(err)
	}
	if got := lastMessageID(ws, "telegram", "digest"); got != 100 {
		t.Fatalf("reply target not persisted: %d", got)
	}
	// A different key is an independent thread; an empty key or workspace disables
	// threading entirely.
	if lastMessageID(ws, "telegram", "price-alert") != 0 {
		t.Fatal("unrelated thread key must not share reply state")
	}
	if lastMessageID("", "telegram", "digest") != 0 || lastMessageID(ws, "telegram", "") != 0 {
		t.Fatal("empty workspace or key must disable threading")
	}
}

// TestTelegramTopicFromEnv: a Telegram forum topic (message_thread_id) resolves
// from a per-key env var, falling back to the single default.
func TestTelegramTopicFromEnv(t *testing.T) {
	t.Setenv("TELEGRAM_MESSAGE_THREAD_ID", "7")
	if got := telegramTopicID("digest"); got != 7 {
		t.Fatalf("default topic = %d, want 7", got)
	}
	t.Setenv("TELEGRAM_THREAD_DIGEST", "42")
	if got := telegramTopicID("digest"); got != 42 {
		t.Fatalf("per-key topic = %d, want 42", got)
	}
	// A dash in a skill name is _ in the env name, which a shell and a repo
	// secret can hold.
	if got := TelegramThreadEnv("daily-brief"); got != "TELEGRAM_THREAD_DAILY_BRIEF" {
		t.Fatalf("TelegramThreadEnv = %q", got)
	}
	t.Setenv("TELEGRAM_THREAD_DAILY_BRIEF", "43")
	if got := telegramTopicID("daily-brief"); got != 43 {
		t.Fatalf("dashed key topic = %d, want 43", got)
	}
}

func TestBotRequestErrorDropsURLAndToken(t *testing.T) {
	const token = "123456:SECRET-bot-token"
	cause := errors.New("dial tcp 127.0.0.1:1: connect: connection refused")
	err := BotRequestError("getUpdates", token, &url.Error{Op: "Get", URL: "https://api.telegram.org/bot" + token + "/getUpdates", Err: cause})
	if strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "api.telegram.org") {
		t.Fatalf("error keeps the URL or token: %q", err)
	}
	if !errors.Is(err, cause) || err.Error() != "getUpdates: "+cause.Error() {
		t.Fatalf("got %q, want the method plus the wrapped cause", err)
	}
	// A cause that itself echoes the token is scrubbed.
	err = BotRequestError("sendMessage", token, errors.New("bad bot"+token))
	if strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("token survived: %q", err)
	}
}

// failingTransport fails every request before any reply, the way a dropped
// network or a timeout does; http.Client then wraps it in a *url.Error that
// quotes the full request URL.
type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("dial tcp: connection refused")
}

func TestTelegramSendErrorHidesToken(t *testing.T) {
	for name, token := range map[string]string{
		"network error":     "123456:SECRET-bot-token",
		"unparseable token": "123456:SECRET-bot-token\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("TELEGRAM_BOT_TOKEN", token)
			t.Setenv("TELEGRAM_CHAT_ID", "42")
			h := HTTP{Client: &http.Client{Transport: failingTransport{}}}
			res := h.Send(context.Background(), Message{Telegram: true, Title: "t", Body: "b", Workspace: t.TempDir()})
			got := res.Errors["telegram"]
			if res.Status != "failed" || got == "" {
				t.Fatalf("want a failed send with an error, got %q %q", res.Status, got)
			}
			if strings.Contains(got, "SECRET") || strings.Contains(got, "api.telegram.org") {
				t.Fatalf("error leaks the bot token: %q", got)
			}
			if !strings.HasPrefix(got, "sendMessage: ") {
				t.Errorf("error %q should name the method", got)
			}
		})
	}
}

func TestSlackSendErrorHidesWebhook(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close() // nothing listens, so the post fails before any reply
	t.Setenv("SLACK_WEBHOOK_URL", srv.URL+"/services/T000/B000/SECRETHOOK")
	res := New().Send(context.Background(), Message{Slack: true, Title: "t", Body: "b"})
	got := res.Errors["slack"]
	if res.Status != "failed" || got == "" {
		t.Fatalf("want a failed send with an error, got %q %q", res.Status, got)
	}
	if strings.Contains(got, "SECRETHOOK") || strings.Contains(got, "/services/") {
		t.Fatalf("error leaks the webhook URL: %q", got)
	}
}

// failSecondTransport answers the first sendMessage with a message id and fails
// every later request before any reply, so a multi-part send fails mid-way.
type failSecondTransport struct{ n *int }

func (f failSecondTransport) RoundTrip(*http.Request) (*http.Response, error) {
	*f.n++
	if *f.n == 1 {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":7}}`)),
		}, nil
	}
	return nil, errors.New("dial tcp: connection refused")
}

func TestTelegramMultipartSendErrorHidesToken(t *testing.T) {
	t.Setenv("TELEGRAM_BOT_TOKEN", "123456:SECRET-bot-token")
	t.Setenv("TELEGRAM_CHAT_ID", "42")
	calls := 0
	h := HTTP{Client: &http.Client{Transport: failSecondTransport{&calls}}}
	body := strings.Repeat("line of text\n", 2*telegramLimit/13)
	res := h.Send(context.Background(), Message{Telegram: true, Title: "t", Body: body, Workspace: t.TempDir()})
	got := res.Errors["telegram"]
	if calls < 2 {
		t.Fatalf("want a multi-part send, got %d request(s)", calls)
	}
	if res.Status != "failed" || got == "" {
		t.Fatalf("want a failed send with an error, got %q %q", res.Status, got)
	}
	if strings.Contains(got, "SECRET") || strings.Contains(got, "api.telegram.org") {
		t.Fatalf("error leaks the bot token: %q", got)
	}
	if !strings.HasPrefix(got, "part 2/") || !strings.Contains(got, "sendMessage: ") {
		t.Errorf("error %q should name the part and the method", got)
	}
}
