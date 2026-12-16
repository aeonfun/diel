package approvals

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aeonfun/diel/internal/channels"
)

// botCall is one Bot API request the fake server saw.
type botCall struct {
	method string
	body   map[string]any
}

// botServer answers getUpdates with upd once and records every other call. A
// method in refuse answers 400.
func botServer(t *testing.T, upd []any, refuse ...string) (*httptest.Server, *[]botCall) {
	t.Helper()
	var calls []botCall
	served := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if method == "getUpdates" {
			res := "[]"
			if !served {
				served, res = true, mustJSON(t, upd)
			}
			_, _ = io.WriteString(w, `{"ok":true,"result":`+res+`}`)
			return
		}
		b, _ := io.ReadAll(r.Body)
		body := map[string]any{}
		_ = json.Unmarshal(b, &body)
		for k, v := range r.URL.Query() {
			body[k] = v[0]
		}
		calls = append(calls, botCall{method, body})
		for _, m := range refuse {
			if m == method {
				w.WriteHeader(400)
				_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"Bad Request: refused"}`)
				return
			}
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func tap(updateID int, chatType string, chatID, fromID int64, data, user string) map[string]any {
	u := callbackUpdateFrom(updateID, chatID, fromID, data, user)
	m := u["callback_query"].(map[string]any)["message"].(map[string]any)
	m["message_id"] = 9
	m["chat"].(map[string]any)["type"] = chatType
	return u
}

func methods(calls []botCall) string {
	var out []string
	for _, c := range calls {
		out = append(out, c.method)
	}
	return strings.Join(out, ",")
}

func newPoller(srv *httptest.Server, chat string) *Poller {
	return &Poller{
		APIBase: srv.URL, Token: "T", ChatID: chat, Workspace: "",
		Apply: func(string, string, string) (string, error) { return "merged", nil },
	}
}

// A refused tap in a group gets an ephemeral reply visible only to the tapper
// (callback_query_id, no receiver), and the callback is still answered.
func TestPollEphemeralRefusalInGroup(t *testing.T) {
	srv, calls := botServer(t, []any{tap(1, "supergroup", -1001, 555, channels.CBApprovePrefix+"run_x", "mallory")})
	p := newPoller(srv, "-1001")
	p.Workspace = t.TempDir()
	p.EphemeralRefusals = true
	if n, err := p.PollOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if got := methods(*calls); got != "sendMessage,answerCallbackQuery" {
		t.Fatalf("calls = %s", got)
	}
	eph := (*calls)[0].body
	params, _ := eph["ephemeral_message_parameters"].(map[string]any)
	if params["callback_query_id"] != "cb1" || params["receiver_user_id"] != nil || eph["chat_id"] != nil {
		t.Fatalf("ephemeral payload = %v", eph)
	}
	if eph["text"] != "Only approvers can approve this." {
		t.Fatalf("text = %v", eph["text"])
	}
}

// Off by default, and never for a private chat.
func TestPollNoEphemeralRefusalWhenOffOrPrivate(t *testing.T) {
	srv, calls := botServer(t, []any{tap(1, "supergroup", -1001, 555, channels.CBApprovePrefix+"run_x", "mallory")})
	p := newPoller(srv, "-1001")
	p.Workspace = t.TempDir()
	if _, err := p.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := methods(*calls); got != "answerCallbackQuery" {
		t.Fatalf("flag off: calls = %s", got)
	}

	srv, calls = botServer(t, []any{tap(1, "private", 42, 99, channels.CBApprovePrefix+"run_x", "mallory")})
	p = newPoller(srv, "42")
	p.Workspace = t.TempDir()
	p.EphemeralRefusals = true
	if _, err := p.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := methods(*calls); got != "answerCallbackQuery" {
		t.Fatalf("private chat: calls = %s", got)
	}
}

// A tap in another chat is not the configured chat's business: no reply to it.
func TestPollNoEphemeralRefusalForOtherChat(t *testing.T) {
	srv, calls := botServer(t, []any{tap(1, "supergroup", -777, 555, channels.CBApprovePrefix+"run_x", "mallory")})
	p := newPoller(srv, "-1001")
	p.Workspace = t.TempDir()
	p.EphemeralRefusals = true
	if _, err := p.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := methods(*calls); got != "answerCallbackQuery" {
		t.Fatalf("calls = %s", got)
	}
}

// After an applied tap the card's keyboard becomes one disabled button naming
// the outcome.
func TestPollOutcomeButton(t *testing.T) {
	srv, calls := botServer(t, []any{tap(1, "private", 42, 42, channels.CBApprovePrefix+"run_x", "operator")})
	p := newPoller(srv, "42")
	p.Workspace = t.TempDir()
	p.OutcomeButtons = true
	if n, err := p.PollOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if got := methods(*calls); got != "editMessageReplyMarkup,answerCallbackQuery" {
		t.Fatalf("calls = %s", got)
	}
	b := (*calls)[0].body
	rows := b["reply_markup"].(map[string]any)["inline_keyboard"].([]any)
	btn := rows[0].([]any)[0].(map[string]any)
	if btn["text"] != "Approved by owner" || btn["disabled"] == nil || btn["callback_data"] != nil {
		t.Fatalf("button = %v", btn)
	}
	if b["chat_id"] != float64(42) || b["message_id"] != float64(9) {
		t.Fatalf("target = %v", b)
	}
}

// Reject by a listed approver in a group names them; a refused tap leaves the
// card alone.
func TestPollOutcomeButtonRejectAndRefused(t *testing.T) {
	srv, calls := botServer(t, []any{
		tap(1, "supergroup", -1001, 555, channels.CBRejectPrefix+"run_x", "alice"),
		tap(2, "supergroup", -1001, 666, channels.CBApprovePrefix+"run_y", "mallory"),
	})
	p := newPoller(srv, "-1001")
	p.Workspace = t.TempDir()
	p.ApproverIDs = []int64{555}
	p.OutcomeButtons = true
	if _, err := p.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := methods(*calls); got != "editMessageReplyMarkup,answerCallbackQuery,answerCallbackQuery" {
		t.Fatalf("calls = %s", got)
	}
	rows := (*calls)[0].body["reply_markup"].(map[string]any)["inline_keyboard"].([]any)
	if text := rows[0].([]any)[0].(map[string]any)["text"]; text != "Rejected by alice" {
		t.Fatalf("text = %v", text)
	}
}

// When Telegram refuses the disabled button, the keyboard is removed instead.
func TestPollOutcomeButtonFallsBackToRemoval(t *testing.T) {
	srv, calls := botServerRefuseFirstEdit(t, []any{tap(1, "private", 42, 42, channels.CBApprovePrefix+"run_x", "operator")})
	p := newPoller(srv, "42")
	p.Workspace = t.TempDir()
	p.OutcomeButtons = true
	if _, err := p.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := methods(*calls); got != "editMessageReplyMarkup,editMessageReplyMarkup,answerCallbackQuery" {
		t.Fatalf("calls = %s", got)
	}
	rows := (*calls)[1].body["reply_markup"].(map[string]any)["inline_keyboard"].([]any)
	if len(rows) != 0 {
		t.Fatalf("fallback keyboard = %v, want empty", rows)
	}
}

// botServerRefuseFirstEdit refuses the first editMessageReplyMarkup only.
func botServerRefuseFirstEdit(t *testing.T, upd []any) (*httptest.Server, *[]botCall) {
	t.Helper()
	inner, calls := botServer(t, upd)
	edits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/editMessageReplyMarkup") {
			edits++
			if edits == 1 {
				b, _ := io.ReadAll(r.Body)
				body := map[string]any{}
				_ = json.Unmarshal(b, &body)
				*calls = append(*calls, botCall{"editMessageReplyMarkup", body})
				w.WriteHeader(400)
				_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"Bad Request: BUTTON_DISABLED_INVALID"}`)
				return
			}
		}
		req, _ := http.NewRequest(r.Method, inner.URL+r.URL.RequestURI(), r.Body)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(srv.Close)
	return srv, calls
}
