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

// TestTelegramApprovalButtons: an approval prompt yields an inline keyboard with
// Approve/Reject buttons whose callback_data addresses the run; a nil prompt none.
func TestTelegramApprovalButtons(t *testing.T) {
	if approvalReplyMarkup(nil) != nil {
		t.Fatal("nil approval must yield no reply_markup")
	}
	if approvalReplyMarkup(&ApprovalPrompt{RunID: "  "}) != nil {
		t.Fatal("blank run id must yield no reply_markup")
	}
	rm := approvalReplyMarkup(&ApprovalPrompt{RunID: "run_x"})
	if rm == nil {
		t.Fatal("approval must yield reply_markup")
	}
	kb := rm["inline_keyboard"].([][]map[string]string)
	if len(kb) != 1 || len(kb[0]) != 2 {
		t.Fatalf("expected one row of two buttons, got %+v", kb)
	}
	if kb[0][0]["callback_data"] != CBApprovePrefix+"run_x" || kb[0][1]["callback_data"] != CBRejectPrefix+"run_x" {
		t.Fatalf("callback data wrong: %+v", kb[0])
	}
}

// TestTelegramApprovalButtonsFitCallbackLimit: a run id short enough keeps the
// literal "<prefix><run-id>" format; one too long for Telegram's 64-byte
// callback_data (a long skill name) gets a stable hashed token that fits, so the
// card is not rejected and lost.
func TestTelegramApprovalButtonsFitCallbackLimit(t *testing.T) {
	short := "run_20261007T000000Z_heartbeat_abcdef"
	if got := ApprovalCallbackData(CBApprovePrefix, short); got != CBApprovePrefix+short {
		t.Fatalf("short run id callback_data = %q, want the literal run id", got)
	}
	long := "run_20261007T000000Z_" + strings.Repeat("x", 64) + "_abcdef"
	rm := approvalReplyMarkup(&ApprovalPrompt{RunID: long})
	kb := rm["inline_keyboard"].([][]map[string]string)
	for i, prefix := range []string{CBApprovePrefix, CBRejectPrefix} {
		d := kb[0][i]["callback_data"]
		if len(d) > 64 {
			t.Fatalf("callback_data %q is %d bytes, over Telegram's 64", d, len(d))
		}
		if d != prefix+ApprovalCallbackToken(long) || !IsApprovalCallbackToken(strings.TrimPrefix(d, prefix)) {
			t.Fatalf("long run id callback_data = %q, want the hashed token", d)
		}
	}
	first, again := ApprovalCallbackToken(long), ApprovalCallbackToken(long)
	if first != again || first == ApprovalCallbackToken(long+"y") {
		t.Fatal("token must be stable per run id and differ across run ids")
	}
	if IsApprovalCallbackToken(short) {
		t.Fatal("a literal run id must not read as a token")
	}
}

// TestSlackApprovalBlocks: an approval message renders a PR link button and the
// exact CLI commands, since an incoming webhook cannot receive button clicks.
func TestSlackApprovalBlocks(t *testing.T) {
	blocks := slackApprovalBlocks(ApprovalPrompt{RunID: "run_y", PRURL: "https://github.com/o/r/pull/3"})
	var hasLink, hasCmds bool
	for _, b := range blocks {
		if b["type"] == "actions" {
			el := b["elements"].([]map[string]any)
			if el[0]["url"] == "https://github.com/o/r/pull/3" {
				hasLink = true
			}
		}
		if b["type"] == "context" {
			el := b["elements"].([]map[string]any)
			if strings.Contains(el[0]["text"].(string), "diel approve run_y") &&
				strings.Contains(el[0]["text"].(string), "--reject") {
				hasCmds = true
			}
		}
	}
	if !hasLink || !hasCmds {
		t.Fatalf("slack approval blocks missing link=%v cmds=%v: %+v", hasLink, hasCmds, blocks)
	}
}

// TestSlackEmptyMessageNoBlocks: a message with no title or body has nothing to
// put in a block, so it posts the text alone.
func TestSlackEmptyMessageNoBlocks(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.WriteHeader(200)
	}))
	defer srv.Close()
	h := HTTP{Client: srv.Client()}
	if err := h.slack(context.Background(), srv.URL, "hello", Message{}); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["blocks"]; ok {
		t.Fatal("an empty message must not carry blocks")
	}
	if body["text"] != "hello" {
		t.Fatalf("text = %v", body["text"])
	}
}

// A disclosure card's buttons carry one token each (the Decline button never
// the Send token) under the send/decline prefixes, within Telegram's 64-byte
// limit, and its Slack copy names the outbound commands.
func TestDisclosureCardButtons(t *testing.T) {
	a := &ApprovalPrompt{Draft: "acme-widget-2026-10-09-auth", Token: "0123456789abcdef01234567", DeclineToken: "76543210fedcba9876543210"}
	rm := approvalReplyMarkup(a)
	rows := rm["inline_keyboard"].([][]map[string]string)
	send, decline := rows[0][0]["callback_data"], rows[0][1]["callback_data"]
	if send != CBSendPrefix+a.Token || decline != CBDeclinePrefix+a.DeclineToken || len(decline) > cbMaxBytes {
		t.Fatalf("buttons: %q %q", send, decline)
	}
	b, _ := json.Marshal(SlackPayload(Message{Title: "t", Body: "b", Approval: a}))
	if !strings.Contains(string(b), "diel outbound approve "+a.Draft) {
		t.Fatalf("slack card: %s", b)
	}
}
