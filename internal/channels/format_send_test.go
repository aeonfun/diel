package channels

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestTelegramSendsHTML: a message goes out as Telegram HTML converted from the
// markdown body, with link previews off unless the operator turned them on.
func TestTelegramSendsHTML(t *testing.T) {
	t.Setenv("TELEGRAM_BOT_TOKEN", "tok")
	t.Setenv("TELEGRAM_CHAT_ID", "1")
	for _, previews := range []bool{false, true} {
		tc := &telegramCapture{}
		n := HTTP{Client: &http.Client{Transport: tc}, TelegramLinkPreviews: previews}
		res := n.Send(context.Background(), Message{Title: "digest", Body: "## Top\n\n**Merge** [#214](https://github.com/o/r/pull/214) & ship", Telegram: true})
		if res.Status != StatusDelivered || len(tc.sent) != 1 {
			t.Fatalf("%+v (%d sends)", res, len(tc.sent))
		}
		p := tc.sent[0]
		want := "<b>digest</b>\n\n<b>Top</b>\n\n<b>Merge</b> <a href=\"https://github.com/o/r/pull/214\">#214</a> &amp; ship"
		if p["text"] != want || p["parse_mode"] != "HTML" {
			t.Fatalf("payload text=%q parse_mode=%v", p["text"], p["parse_mode"])
		}
		if res.Rendered.Telegram != want {
			t.Fatalf("Rendered.Telegram = %q, want what was sent", res.Rendered.Telegram)
		}
		_, hasOpt := p["link_preview_options"]
		if hasOpt == previews {
			t.Fatalf("link_previews=%v but link_preview_options present=%v", previews, hasOpt)
		}
		if !previews && p["link_preview_options"].(map[string]any)["is_disabled"] != true {
			t.Fatalf("link previews should be disabled: %v", p["link_preview_options"])
		}
	}
}

// TestTelegramParseErrorRetriesPlain: when Telegram refuses a part's markup
// (400 "can't parse entities") the part is sent again as plain text, without
// parse_mode and with the tags stripped, and the keyboard still rides on it.
func TestTelegramParseErrorRetriesPlain(t *testing.T) {
	var sent []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var p map[string]any
		_ = json.Unmarshal(b, &p)
		sent = append(sent, p)
		if p["parse_mode"] == "HTML" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"Bad Request: can't parse entities: unsupported start tag \"x\" at byte offset 3"}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":42}}`)
	}))
	defer srv.Close()
	n := HTTP{Client: &http.Client{Transport: rewriteTo(srv.URL)}}
	id, receipt, err := n.telegram(context.Background(), "tok", "1", "<b>a &lt; b</b> &amp; c", Message{Approval: &ApprovalPrompt{RunID: "run_1"}})
	if err != nil || id != 42 {
		t.Fatalf("id=%d err=%v", id, err)
	}
	if parts, ok := PlainFallback(receipt); receipt != "ok (plain fallback: 1 of 1 parts)" || !ok || parts != "1 of 1 parts" {
		t.Fatalf("receipt = %q, want the plain fallback noted", receipt)
	}
	if len(sent) != 2 {
		t.Fatalf("want an HTML attempt then a plain retry, got %d sends", len(sent))
	}
	retry := sent[1]
	if _, ok := retry["parse_mode"]; ok || retry["text"] != "a < b & c" {
		t.Fatalf("retry should be plain text without parse_mode: %v", retry)
	}
	if _, ok := retry["reply_markup"]; !ok {
		t.Fatal("the approval keyboard must survive the plain retry")
	}

	// Any other failure is not retried as plain text.
	sent = nil
	tc := &telegramCapture{failAt: 1}
	n = HTTP{Client: &http.Client{Transport: tc}}
	if _, _, err := n.telegram(context.Background(), "tok", "1", "<b>x</b>", Message{}); err == nil || len(tc.sent) != 1 {
		t.Fatalf("a 500 must fail without a plain retry: err=%v sends=%d", err, len(tc.sent))
	}
}

// TestTelegramPlainFallbackReceipt: a message delivered only after Telegram
// refused a part's HTML still counts as delivered, but its receipt names how
// many parts went out as plain text, so the lost formatting is not hidden.
func TestTelegramPlainFallbackReceipt(t *testing.T) {
	t.Setenv("TELEGRAM_BOT_TOKEN", "tok")
	t.Setenv("TELEGRAM_CHAT_ID", "1")
	var sends int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var p map[string]any
		_ = json.Unmarshal(b, &p)
		sends++
		// Only the first part's HTML is refused; the second part goes out as HTML.
		if p["parse_mode"] == "HTML" && strings.Contains(p["text"].(string), "FIRST") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"Bad Request: can't parse entities: unsupported start tag \"x\" at byte offset 3"}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":42}}`)
	}))
	defer srv.Close()
	n := HTTP{Client: &http.Client{Transport: rewriteTo(srv.URL)}}
	res := n.Send(context.Background(), Message{Title: "digest", Body: "FIRST " + strings.Repeat("word ", 1200), Telegram: true})
	if res.Status != StatusDelivered || sends != 3 {
		t.Fatalf("%+v (%d sends), want delivered after one plain retry of two parts", res.Status, sends)
	}
	if got := res.Receipts["telegram"]; got != "ok (plain fallback: 1 of 2 parts)" {
		t.Fatalf("receipt = %q, want the fallback noted", got)
	}

	// A clean send keeps the plain "ok" receipt.
	tc := &telegramCapture{}
	n = HTTP{Client: &http.Client{Transport: tc}}
	res = n.Send(context.Background(), Message{Title: "digest", Body: "fine", Telegram: true})
	if _, fell := PlainFallback(res.Receipts["telegram"]); res.Receipts["telegram"] != "ok" || fell {
		t.Fatalf("receipt = %q, want ok", res.Receipts["telegram"])
	}
}

// rewriteTo sends every request to base, keeping the path, so a test server
// can stand in for api.telegram.org.
type rewriteTo string

func (b rewriteTo) RoundTrip(r *http.Request) (*http.Response, error) {
	u := *r.URL
	target, _ := http.NewRequestWithContext(r.Context(), r.Method, string(b)+u.Path, r.Body)
	target.Header = r.Header
	return http.DefaultTransport.RoundTrip(target)
}

// slackCapture records the JSON body of each webhook post.
func slackCapture(t *testing.T) (*httptest.Server, *[]map[string]any) {
	t.Helper()
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var p map[string]any
		if err := json.Unmarshal(b, &p); err != nil {
			t.Errorf("webhook body is not JSON: %v", err)
		}
		got = append(got, p)
		w.WriteHeader(200)
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

// TestSlackSendsBlocks: every message posts Block Kit (a header and the body as
// mrkdwn sections) with the converted text as the notification fallback.
func TestSlackSendsBlocks(t *testing.T) {
	srv, got := slackCapture(t)
	t.Setenv("SLACK_WEBHOOK_URL", srv.URL)
	n := HTTP{Client: srv.Client()}
	res := n.Send(context.Background(), Message{Title: "digest", Body: "## Top\n\n**Merge** [#214](https://e.com/214) & ship", Slack: true, Severity: Warn})
	if res.Status != StatusDelivered || len(*got) != 1 {
		t.Fatalf("%+v", res)
	}
	p := (*got)[0]
	wantText := "*[WARN] digest*\n*Top*\n\n*Merge* <https://e.com/214|#214> &amp; ship"
	if p["text"] != wantText || res.Rendered.Slack != wantText {
		t.Fatalf("text = %q, rendered = %q", p["text"], res.Rendered.Slack)
	}
	blocks := p["blocks"].([]any)
	head := blocks[0].(map[string]any)
	if head["type"] != "header" || head["text"].(map[string]any)["text"] != "[WARN] digest" {
		t.Fatalf("header block = %v", head)
	}
	sec := blocks[1].(map[string]any)["text"].(map[string]any)
	if sec["type"] != "mrkdwn" || sec["text"] != "*Top*\n\n*Merge* <https://e.com/214|#214> &amp; ship" {
		t.Fatalf("section = %v", sec)
	}
}

// TestSlackApprovalCardLongBody: an approval card whose body is past one
// section's 3000 characters (once rejected by Slack as a single section) now
// splits into sections and keeps the View PR button and the command context.
func TestSlackApprovalCardLongBody(t *testing.T) {
	srv, got := slackCapture(t)
	t.Setenv("SLACK_WEBHOOK_URL", srv.URL)
	n := HTTP{Client: srv.Client()}
	body := strings.Repeat("A paragraph explaining the change in detail.\n\n", 150)
	res := n.Send(context.Background(), Message{
		Title: "evolve: approval needed", Body: body, Slack: true, Severity: Warn,
		Approval: &ApprovalPrompt{RunID: "run_9", PRURL: "https://github.com/o/r/pull/9"},
	})
	if res.Status != StatusDelivered {
		t.Fatalf("%+v", res)
	}
	blocks := (*got)[0]["blocks"].([]any)
	if len(blocks) > 50 {
		t.Fatalf("%d blocks, over Slack's 50", len(blocks))
	}
	sections := 0
	for _, b := range blocks {
		m := b.(map[string]any)
		if m["type"] == "section" {
			sections++
			if s := m["text"].(map[string]any)["text"].(string); len(s) > 3000 {
				t.Fatalf("section is %d bytes, over 3000", len(s))
			}
		}
	}
	if sections < 3 {
		t.Fatalf("want the body split over sections, got %d", sections)
	}
	actions := blocks[len(blocks)-2].(map[string]any)
	ctxBlock := blocks[len(blocks)-1].(map[string]any)
	if actions["type"] != "actions" || ctxBlock["type"] != "context" {
		t.Fatalf("approval card must end with the PR button and the commands: %v / %v", actions["type"], ctxBlock["type"])
	}
	if !strings.Contains(ctxBlock["elements"].([]any)[0].(map[string]any)["text"].(string), "aeon approve run_9") {
		t.Fatal("approval commands missing")
	}
}

// richServer answers sendRichMessage with status (a 400 carries a Telegram
// style description) and sendMessage with ok, recording each call.
func richServer(t *testing.T, richStatus int) (*httptest.Server, *[]string, *[]map[string]any) {
	t.Helper()
	var paths []string
	var sent []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var p map[string]any
		_ = json.Unmarshal(b, &p)
		paths = append(paths, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
		sent = append(sent, p)
		if strings.HasSuffix(r.URL.Path, "/sendRichMessage") && richStatus >= 300 {
			w.WriteHeader(richStatus)
			_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"Bad Request: method not available"}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":7}}`)
	}))
	t.Cleanup(srv.Close)
	return srv, &paths, &sent
}

// TestTelegramRichMessage: with rich messages on, a card is one sendRichMessage
// with blocks, no parse_mode, no split, and the approval keyboard attached.
func TestTelegramRichMessage(t *testing.T) {
	t.Setenv("TELEGRAM_BOT_TOKEN", "tok")
	t.Setenv("TELEGRAM_CHAT_ID", "1")
	srv, paths, sent := richServer(t, 200)
	n := HTTP{Client: &http.Client{Transport: rewriteTo(srv.URL)}, TelegramRichMessages: true}
	// 6000 bytes of text: two HTML parts, but one rich message.
	body := "## Top\n\n- a\n- b\n\n" + strings.Repeat("word ", 1200)
	res := n.Send(context.Background(), Message{Title: "digest", Body: body, Telegram: true, Approval: &ApprovalPrompt{RunID: "run_1"}})
	if res.Status != StatusDelivered || res.Receipts["telegram"] != "ok" {
		t.Fatalf("%+v", res)
	}
	if len(*paths) != 1 || (*paths)[0] != "sendRichMessage" {
		t.Fatalf("calls = %v, want one sendRichMessage", *paths)
	}
	p := (*sent)[0]
	rm, _ := p["rich_message"].(map[string]any)
	blocks, _ := rm["blocks"].([]any)
	if len(blocks) < 3 || blocks[0].(map[string]any)["type"] != "heading" {
		t.Fatalf("blocks = %v", rm)
	}
	if _, ok := p["parse_mode"]; ok || p["reply_markup"] == nil {
		t.Fatalf("payload = %v", p)
	}
}

// TestTelegramRichFallsBackToHTML: an API refusal or an over-limit message is
// sent through the HTML path, and the receipt says so.
func TestTelegramRichFallsBackToHTML(t *testing.T) {
	t.Setenv("TELEGRAM_BOT_TOKEN", "tok")
	t.Setenv("TELEGRAM_CHAT_ID", "1")

	srv, paths, _ := richServer(t, 400)
	n := HTTP{Client: &http.Client{Transport: rewriteTo(srv.URL)}, TelegramRichMessages: true}
	res := n.Send(context.Background(), Message{Title: "digest", Body: "fine", Telegram: true})
	if res.Status != StatusDelivered || res.Receipts["telegram"] != "ok (rich fallback: api error)" {
		t.Fatalf("%+v", res)
	}
	if got := strings.Join(*paths, ","); got != "sendRichMessage,sendMessage" {
		t.Fatalf("calls = %s", got)
	}
	if _, plain := PlainFallback(res.Receipts["telegram"]); plain {
		t.Fatal("a rich fallback is not a plain fallback")
	}

	// Over the rich limit: never tried as rich, sent as HTML parts.
	srv, paths, _ = richServer(t, 200)
	n = HTTP{Client: &http.Client{Transport: rewriteTo(srv.URL)}, TelegramRichMessages: true}
	res = n.Send(context.Background(), Message{Title: "digest", Body: strings.Repeat("word ", 8000), Telegram: true})
	if res.Receipts["telegram"] != "ok (rich fallback: over the text limit)" {
		t.Fatalf("receipt = %q", res.Receipts["telegram"])
	}
	for _, p := range *paths {
		if p != "sendMessage" {
			t.Fatalf("calls = %v, want only sendMessage", *paths)
		}
	}
	if len(*paths) < 2 {
		t.Fatalf("an over-limit message should still be split: %v", *paths)
	}

	// Off by default: the rich endpoint is never called.
	srv, paths, _ = richServer(t, 200)
	n = HTTP{Client: &http.Client{Transport: rewriteTo(srv.URL)}}
	res = n.Send(context.Background(), Message{Title: "digest", Body: "x", Telegram: true})
	if res.Receipts["telegram"] != "ok" || strings.Join(*paths, ",") != "sendMessage" {
		t.Fatalf("%v %v", res.Receipts, *paths)
	}
}

// TestRenderTelegramRichCard: a repeated title is dropped and the usage footer
// becomes a divider plus a footer block.
func TestRenderTelegramRichCard(t *testing.T) {
	foot := "📥 1.0k · 💵 $0.02 · 🏷️ inst"
	body := "# Digest - 2026-11-10\n\n## Metrics\n\n- a\n\n" + foot
	blocks, reason := RenderTelegramRich("digest", body, foot, Info)
	if reason != "" || len(blocks) != 5 {
		t.Fatalf("got %d blocks (%q): %v", len(blocks), reason, blocks)
	}
	if blocks[0]["type"] != "heading" || blocks[0]["size"] != 3 || blocks[0]["text"] != "📰 Digest - 2026-11-10" {
		t.Errorf("title not deduped: %v", blocks[0])
	}
	if blocks[3]["type"] != "divider" || blocks[4]["type"] != "footer" {
		t.Errorf("footer blocks: %v %v", blocks[3], blocks[4])
	}
	// Different title is kept; a footer that is not the body's tail is ignored.
	blocks, _ = RenderTelegramRich("Other", "# Digest\n\nx", "nope", Info)
	if len(blocks) != 3 || blocks[0]["text"] != "🤖 Other" {
		t.Errorf("other title: %v", blocks)
	}
}

// TestRenderTelegramRichPolish: the outcome line is quoted, the title emoji
// sits on the shown heading (never doubled, after a severity label), and the
// footer is compacted to one footer block.
func TestRenderTelegramRichPolish(t *testing.T) {
	foot := "📥 189.1k · 📤 3.9k · ♻️ 86% · 💵 $0.18 list (sub) · ⏳ sub 21% · 🏷️ example-bot"
	body := "# Digest - 2026-11-10\n\nStars flat.\n\n1. Alpha - https://a.io/x\n\n" + foot
	blocks, reason := RenderTelegramRich("digest", body, foot, Info)
	if reason != "" || len(blocks) != 5 {
		t.Fatalf("%d blocks (%q): %v", len(blocks), reason, blocks)
	}
	if blocks[1]["type"] != "blockquote" {
		t.Errorf("outcome not quoted: %v", blocks[1])
	}
	if blocks[4]["text"] != "📥 189k 📤 3.9k ♻️ 86% 💵 $0.18 example-bot" {
		t.Errorf("footer: %v", blocks[4])
	}
	blocks, _ = RenderTelegramRich("📰 digest", "x\n\ny", "", Info)
	if blocks[0]["text"] != "📰 digest" {
		t.Errorf("doubled emoji: %v", blocks[0])
	}
	blocks, _ = RenderTelegramRich("heartbeat", "x", "", Warn)
	if blocks[0]["text"] != "[WARN] 💓 heartbeat" {
		t.Errorf("label: %v", blocks[0])
	}
}
