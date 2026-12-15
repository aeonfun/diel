package approvals

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/diel/internal/channels"
)

// tgServer is a fake Telegram bot API: it serves one batch of updates on
// getUpdates, then empty, and records answerCallbackQuery calls.
type tgServer struct {
	updates  string // JSON array for the first getUpdates
	served   bool
	answered []string
}

func (s *tgServer) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/getUpdates"):
			if s.served {
				_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
				return
			}
			s.served = true
			_, _ = w.Write([]byte(`{"ok":true,"result":` + s.updates + `}`))
		case strings.Contains(r.URL.Path, "/answerCallbackQuery"):
			s.answered = append(s.answered, r.URL.Query().Get("text"))
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.Error(w, "unexpected "+r.URL.Path, 404)
		}
	})
}

// callbackUpdate is a tap in a private chat: the tapper's user id equals the
// chat id, as Telegram reports for a DM with the bot.
func callbackUpdate(updateID int, chatID int64, data, username string) map[string]any {
	return callbackUpdateFrom(updateID, chatID, chatID, data, username)
}

func callbackUpdateFrom(updateID int, chatID, fromID int64, data, username string) map[string]any {
	return map[string]any{
		"update_id": updateID,
		"callback_query": map[string]any{
			"id":      "cb1",
			"data":    data,
			"from":    map[string]any{"id": fromID, "username": username},
			"message": map[string]any{"chat": map[string]any{"id": chatID}},
		},
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPollAppliesApprove(t *testing.T) {
	ws := t.TempDir()
	upd := []any{callbackUpdate(100, 42, channels.CBApprovePrefix+"run_x", "operator")}
	srv := httptest.NewServer((&tgServer{updates: mustJSON(t, upd)}).handler())
	defer srv.Close()

	var gotRun, gotDecision, gotOp string
	p := &Poller{
		APIBase: srv.URL, Token: "T", ChatID: "42", Workspace: ws,
		Apply: func(runID, decision, operator string) (string, error) {
			gotRun, gotDecision, gotOp = runID, decision, operator
			return "merged abc123", nil
		},
	}
	n, err := p.PollOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 || gotRun != "run_x" || gotDecision != "approve" || gotOp != "operator" {
		t.Fatalf("apply args: n=%d run=%q decision=%q op=%q", n, gotRun, gotDecision, gotOp)
	}
	// Offset advanced past the update, so a re-poll does nothing.
	b, _ := os.ReadFile(filepath.Join(ws, ".diel", "telegram-offset"))
	if strings.TrimSpace(string(b)) != "101" {
		t.Fatalf("offset = %q, want 101", string(b))
	}
	n2, _ := p.PollOnce(context.Background())
	if n2 != 0 {
		t.Fatalf("re-poll should apply nothing, got %d", n2)
	}
}

func TestPollRejectsForeignChat(t *testing.T) {
	ws := t.TempDir()
	// Callback comes from chat 99, but the poller is bound to chat 42.
	upd := []any{callbackUpdate(5, 99, channels.CBRejectPrefix+"run_y", "mallory")}
	srv := httptest.NewServer((&tgServer{updates: mustJSON(t, upd)}).handler())
	defer srv.Close()

	applied := false
	p := &Poller{
		APIBase: srv.URL, Token: "T", ChatID: "42", Workspace: ws,
		Apply: func(runID, decision, operator string) (string, error) { applied = true; return "", nil },
	}
	n, err := p.PollOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 || applied {
		t.Fatal("a callback from a foreign chat must not apply")
	}
	// Offset still advances so the foreign update is not reprocessed forever.
	b, _ := os.ReadFile(filepath.Join(ws, ".diel", "telegram-offset"))
	if strings.TrimSpace(string(b)) != "6" {
		t.Fatalf("offset = %q, want 6", string(b))
	}
}

func TestPollNoConfigIsNoop(t *testing.T) {
	p := &Poller{Workspace: t.TempDir()} // no token/chat
	n, err := p.PollOnce(context.Background())
	if n != 0 || err != nil {
		t.Fatalf("no-config poll should be a no-op: n=%d err=%v", n, err)
	}
}

func TestPollReportsApplyError(t *testing.T) {
	ws := t.TempDir()
	upd := []any{callbackUpdate(7, 42, channels.CBApprovePrefix+"run_z", "operator")}
	fs := &tgServer{updates: mustJSON(t, upd)}
	srv := httptest.NewServer(fs.handler())
	defer srv.Close()

	p := &Poller{
		APIBase: srv.URL, Token: "T", ChatID: "42", Workspace: ws,
		Apply: func(runID, decision, operator string) (string, error) {
			return "", context.DeadlineExceeded
		},
	}
	n, err := p.PollOnce(context.Background())
	if err != nil || n != 0 {
		t.Fatalf("apply error should not fail the poll, and count 0: n=%d err=%v", n, err)
	}
	// The failure is surfaced in the callback toast.
	if len(fs.answered) != 1 || !strings.Contains(fs.answered[0], "failed") {
		t.Fatalf("expected a failure toast, got %+v", fs.answered)
	}
}

func TestPollConflictSaysWhy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":409,"description":"Conflict: can't use getUpdates method while webhook is active; use deleteWebhook to delete the webhook first"}`))
	}))
	defer srv.Close()
	p := &Poller{APIBase: srv.URL, Token: "T", ChatID: "42", Workspace: t.TempDir(),
		Apply: func(string, string, string) (string, error) { return "", nil }}
	_, err := p.PollOnce(context.Background())
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{"getUpdates http 409", "webhook is active", "deleteWebhook", "getWebhookInfo", "another poller is running with the same token"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

func TestPollOtherErrorKeepsPlainMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	defer srv.Close()
	p := &Poller{APIBase: srv.URL, Token: "T", ChatID: "42", Workspace: t.TempDir(),
		Apply: func(string, string, string) (string, error) { return "", nil }}
	_, err := p.PollOnce(context.Background())
	if err == nil || err.Error() != "getUpdates http 502" {
		t.Fatalf("got %v, want the plain status error", err)
	}
}

func TestPollNetworkErrorHidesToken(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close() // nothing listens, so the request fails before any reply
	const token = "123456:SECRET-bot-token"
	p := &Poller{APIBase: srv.URL, Token: token, ChatID: "42", Workspace: t.TempDir(),
		Apply: func(string, string, string) (string, error) { return "", nil }}
	_, err := p.PollOnce(context.Background())
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("error leaks the bot token: %q", err)
	}
	if !strings.HasPrefix(err.Error(), "getUpdates: ") {
		t.Errorf("error %q should name the method", err)
	}
}

func TestPollUnparseableTokenHidesToken(t *testing.T) {
	// A token with a stray newline fails URL parsing, and that error quotes the
	// whole URL, token included.
	const token = "123456:SECRET-bot-token\n"
	p := &Poller{APIBase: "https://api.telegram.org", Token: token, ChatID: "42", Workspace: t.TempDir(),
		Apply: func(string, string, string) (string, error) { return "", nil }}
	_, err := p.PollOnce(context.Background())
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "SECRET") || !strings.HasPrefix(err.Error(), "getUpdates: ") {
		t.Fatalf("error should name the method and hide the token: %q", err)
	}
	err = p.answerCallback(context.Background(), "cb1", "approved")
	if err == nil || strings.Contains(err.Error(), "SECRET") || !strings.HasPrefix(err.Error(), "answerCallbackQuery: ") {
		t.Fatalf("answerCallbackQuery error should name the method and hide the token: %v", err)
	}
}

func TestAnswerCallbackNetworkErrorHidesToken(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	const token = "123456:SECRET-bot-token"
	p := &Poller{APIBase: srv.URL, Token: token, ChatID: "42", Workspace: t.TempDir()}
	err := p.answerCallback(context.Background(), "cb1", "approved")
	if err == nil || strings.Contains(err.Error(), "SECRET") || !strings.HasPrefix(err.Error(), "answerCallbackQuery: ") {
		t.Fatalf("error should name the method and hide the token: %v", err)
	}
}

// A Send or Decline tap on a disclosure card goes to the outbound dispatcher,
// never to a run's Apply, and only from an authorized tapper; with outbound
// approvals off it is refused.
func TestPollRoutesDisclosureTaps(t *testing.T) {
	ws := t.TempDir()
	upd := []any{
		callbackUpdate(200, 42, channels.CBSendPrefix+"tok1", "operator"),
		callbackUpdate(201, 42, channels.CBDeclinePrefix+"tok2", "operator"),
		callbackUpdateFrom(202, 42, 7, channels.CBSendPrefix+"tok3", "mallory"),
	}
	srv := httptest.NewServer((&tgServer{updates: mustJSON(t, upd)}).handler())
	defer srv.Close()
	var got []string
	p := &Poller{
		APIBase: srv.URL, Token: "T", ChatID: "42", Workspace: ws,
		Apply: func(string, string, string) (string, error) {
			t.Fatal("a disclosure tap reached the run approver")
			return "", nil
		},
		Outbound: func(token, decision, operator string) (string, error) {
			got = append(got, token+"="+decision+"@"+operator)
			return "ok", nil
		},
	}
	n, err := p.PollOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 || strings.Join(got, ",") != "tok1=approve@operator,tok2=reject@operator" {
		t.Fatalf("handled %d: %v", n, got)
	}

	srv2 := httptest.NewServer((&tgServer{updates: mustJSON(t, []any{callbackUpdate(300, 42, channels.CBSendPrefix+"tok1", "operator")})}).handler())
	defer srv2.Close()
	off := &Poller{APIBase: srv2.URL, Token: "T", ChatID: "42", Workspace: t.TempDir(), Apply: p.Apply}
	if n, err := off.PollOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("a disclosure tap was applied with outbound approvals off: n=%d err=%v", n, err)
	}
}

// Under outbound = "approve" a disclosure tap is signed on the dispatch path
// only. A poller without the key (the Actions run job) leaves Send/Decline
// taps unanswered and stops its watermark before the first, so the dispatch
// job's outbound-only poller still reads them; that poller in turn leaves
// run approval taps for the run job.
func TestDisclosureTapsAreLeftForTheDispatchPath(t *testing.T) {
	upd := mustJSON(t, []any{
		callbackUpdate(300, 42, channels.CBApprovePrefix+"run_x", "operator"),
		callbackUpdate(301, 42, channels.CBSendPrefix+"tok1", "operator"),
		callbackUpdate(302, 42, channels.CBRejectPrefix+"run_y", "operator"),
	})
	ws := t.TempDir()
	srv := &tgServer{updates: upd}
	ts := httptest.NewServer(srv.handler())
	defer ts.Close()
	var runs []string
	run := &Poller{
		APIBase: ts.URL, Token: "T", ChatID: "42", Workspace: ws, HoldOutbound: true,
		Apply: func(runID, decision, _ string) (string, error) {
			runs = append(runs, runID+"="+decision)
			return "ok", nil
		},
	}
	if n, err := run.PollOnce(context.Background()); err != nil || n != 2 || strings.Join(runs, ",") != "run_x=approve,run_y=reject" {
		t.Fatalf("run poller: %d %v %v", n, runs, err)
	}
	if len(srv.answered) != 2 {
		t.Fatalf("the run poller answered %d taps, want only its 2", len(srv.answered))
	}
	if b, _ := os.ReadFile(filepath.Join(ws, ".diel", "telegram-offset")); string(b) != "301" {
		t.Fatalf("watermark %q, want 301 (before the held send tap)", b)
	}

	srv2 := &tgServer{updates: upd}
	ts2 := httptest.NewServer(srv2.handler())
	defer ts2.Close()
	var taps []string
	dispatch := &Poller{
		APIBase: ts2.URL, Token: "T", ChatID: "42", Workspace: t.TempDir(), OutboundOnly: true,
		Outbound: func(token, decision, _ string) (string, error) {
			taps = append(taps, token+"="+decision)
			return "ok", nil
		},
	}
	if n, err := dispatch.PollOnce(context.Background()); err != nil || n != 1 || strings.Join(taps, ",") != "tok1=approve" || len(srv2.answered) != 1 {
		t.Fatalf("dispatch poller: %d %v answered %d %v", n, taps, len(srv2.answered), err)
	}
	if b, _ := os.ReadFile(filepath.Join(dispatch.Workspace, ".diel", "telegram-offset")); string(b) != "" && string(b) != "300" {
		t.Fatalf("dispatch watermark %q passed a run tap", b)
	}
}

// On a runner that keeps no offset file, the dispatch poller confirms the
// taps it handled with Telegram (getUpdates from its watermark), so the
// next job does not read them again; a run tap it left stays unconfirmed.
func TestDispatchPollerConfirmsHandledTaps(t *testing.T) {
	upd := mustJSON(t, []any{
		callbackUpdate(400, 42, channels.CBSendPrefix+"tok1", "operator"),
		callbackUpdate(401, 42, channels.CBApprovePrefix+"run_x", "operator"),
	})
	var offsets []string
	srv := &tgServer{updates: upd}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/getUpdates") {
			offsets = append(offsets, r.URL.Query().Get("offset"))
		}
		srv.handler().ServeHTTP(w, r)
	}))
	defer ts.Close()
	p := &Poller{
		APIBase: ts.URL, Token: "T", ChatID: "42", Workspace: t.TempDir(), OutboundOnly: true,
		Outbound: func(string, string, string) (string, error) { return "ok", nil },
	}
	if n, err := p.PollOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("poll: %d %v", n, err)
	}
	if err := p.Confirm(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(offsets, ",") != ",401" {
		t.Fatalf("getUpdates offsets %v, want a confirm at 401 (before the run tap)", offsets)
	}
}

// The Actions run job (HoldApprovals) leaves an Approve tap unanswered and
// below its watermark for the prs job, and still handles the taps after it.
func TestPollHoldApprovalsLeavesTheTap(t *testing.T) {
	ws := t.TempDir()
	upd := []any{
		callbackUpdate(100, 42, channels.CBApprovePrefix+"run_x", "operator"),
		callbackUpdate(101, 42, channels.CBRejectPrefix+"run_y", "operator"),
	}
	s := &tgServer{updates: mustJSON(t, upd)}
	srv := httptest.NewServer(s.handler())
	defer srv.Close()
	applied := 0
	p := &Poller{
		APIBase: srv.URL, Token: "T", ChatID: "42", Workspace: ws, HoldApprovals: true,
		Apply: func(string, string, string) (string, error) { applied++; return "", nil },
	}
	n, err := p.PollOnce(context.Background())
	if err != nil || n != 0 || applied != 0 || len(s.answered) != 0 {
		t.Fatalf("held taps were handled: n=%d applied=%d answered=%v err=%v", n, applied, s.answered, err)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, ".diel", "telegram-offset")); strings.TrimSpace(string(b)) != "100" {
		t.Fatalf("watermark = %q, want 100 (before the first held tap)", b)
	}
}

// The prs job's poller (HoldOutbound, no Outbound) applies approval taps and
// leaves disclosure taps for the dispatch job.
func TestPollApprovalsLeavesDisclosureTaps(t *testing.T) {
	ws := t.TempDir()
	upd := []any{
		callbackUpdate(200, 42, channels.CBSendPrefix+"tok", "operator"),
		callbackUpdate(201, 42, channels.CBApprovePrefix+"run_x", "operator"),
	}
	s := &tgServer{updates: mustJSON(t, upd)}
	srv := httptest.NewServer(s.handler())
	defer srv.Close()
	var runs []string
	p := &Poller{
		APIBase: srv.URL, Token: "T", ChatID: "42", Workspace: ws, HoldOutbound: true,
		Apply: func(run, _, _ string) (string, error) { runs = append(runs, run); return "merged", nil },
	}
	n, err := p.PollOnce(context.Background())
	if err != nil || n != 1 || len(runs) != 1 || runs[0] != "run_x" {
		t.Fatalf("n=%d runs=%v err=%v", n, runs, err)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, ".diel", "telegram-offset")); strings.TrimSpace(string(b)) != "200" {
		t.Fatalf("watermark = %q, want 200 (the disclosure tap stays)", b)
	}
}
