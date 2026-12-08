package computeruse

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
)

// fakeTelegram records sendMessage calls and serves a callback tap for each
// message's button once tapped is set.
type fakeTelegram struct {
	mu       sync.Mutex
	sent     []map[string]any
	tap      string // "allow" or "deny"; "" means no tap yet
	from     int64  // who taps in the configured chat; 0 means the chat's own user (42)
	offsets  []string
	answered int
}

func (f *fakeTelegram) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			var m map[string]any
			_ = json.NewDecoder(r.Body).Decode(&m)
			f.sent = append(f.sent, m)
			io.WriteString(w, `{"ok":true,"result":{"message_id":1}}`)
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			f.offsets = append(f.offsets, r.URL.Query().Get("offset"))
			var results []map[string]any
			if f.tap != "" && len(f.sent) > 0 {
				kb := f.sent[len(f.sent)-1]["reply_markup"].(map[string]any)["inline_keyboard"].([]any)[0].([]any)
				data := kb[0].(map[string]any)["callback_data"].(string)
				if f.tap == "deny" {
					data = kb[1].(map[string]any)["callback_data"].(string)
				}
				from := f.from
				if from == 0 {
					from = 42
				}
				results = append(results,
					// A tap from another chat is ignored.
					map[string]any{"update_id": 9, "callback_query": map[string]any{"id": "x", "data": data, "from": map[string]any{"id": 42}, "message": map[string]any{"chat": map[string]any{"id": 999}}}},
					// A run-approval tap is left for the approvals poller.
					map[string]any{"update_id": 10, "callback_query": map[string]any{"id": "y", "data": "approve:run_1", "from": map[string]any{"id": 42}, "message": map[string]any{"chat": map[string]any{"id": 42}}}},
					map[string]any{"update_id": 11, "callback_query": map[string]any{"id": "z", "data": data, "from": map[string]any{"id": from}, "message": map[string]any{"chat": map[string]any{"id": 42}}}},
				)
			}
			b, _ := json.Marshal(map[string]any{"ok": true, "result": results})
			w.Write(b)
		case strings.HasSuffix(r.URL.Path, "/answerCallbackQuery"):
			f.answered++
			io.WriteString(w, `{"ok":true}`)
		}
	})
}

// testKey is the interceptor key the tests' broker signs its allows with.
var testKey = []byte("0123456789abcdef0123456789abcdef")

func startBroker(t *testing.T, f *fakeTelegram, timeout time.Duration) (string, string) {
	t.Helper()
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".aeon"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".aeon", "telegram-offset"), []byte("7"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	b := &ConfirmBroker{Dir: dir, Workspace: ws, RunID: "run_1", Skill: "browse", Token: "T", ChatID: "42",
		Timeout: timeout, APIBase: srv.URL, Poll: 50 * time.Millisecond,
		Redact: func(s string) string { return strings.ReplaceAll(s, "sekrit", "***") }, Key: testKey}
	go b.Serve(ctx)
	return dir, ws
}

// TestConfirmBrokerRelaysTap: a held confirm is sent to Telegram with
// Allow/Deny buttons (secrets masked), the operator's tap in the configured chat
// decides it, and the broker reads updates from the approvals poller's watermark
// without ever advancing it.
func TestConfirmBrokerRelaysTap(t *testing.T) {
	for _, tap := range []string{"allow", "deny"} {
		f := &fakeTelegram{}
		dir, ws := startBroker(t, f, time.Minute)
		go func() {
			time.Sleep(300 * time.Millisecond)
			f.mu.Lock()
			f.tap = tap
			f.mu.Unlock()
		}()
		got, _ := AwaitConfirm(context.Background(), dir, testKey, ConfirmRequest{Action: "purchase", Tool: "act", Detail: `{"action":"buy with key sekrit"}`}, 10*time.Second)
		if got != (tap == "allow") {
			t.Fatalf("tap %s: AwaitConfirm = %v", tap, got)
		}
		f.mu.Lock()
		text, _ := f.sent[0]["text"].(string)
		offsets := append([]string(nil), f.offsets...)
		f.mu.Unlock()
		if !strings.Contains(text, "purchase") || strings.Contains(text, "sekrit") {
			t.Fatalf("confirm message must name the action and mask secrets:\n%s", text)
		}
		for _, o := range offsets {
			if o != "7" {
				t.Fatalf("broker must read from the poller's watermark 7, got %q", o)
			}
		}
		if b, _ := os.ReadFile(filepath.Join(ws, ".aeon", "telegram-offset")); string(b) != "7" {
			t.Fatalf("broker advanced the approvals watermark: %q", b)
		}
	}
}

// TestConfirmBrokerChecksWhoTapped: in the configured chat, a tap counts only
// from the chat's own user or a listed TELEGRAM_APPROVER_IDS entry. Another
// member's Allow is ignored, so the request still denies on timeout.
func TestConfirmBrokerChecksWhoTapped(t *testing.T) {
	for _, c := range []struct {
		name      string
		approvers string
		want      bool
	}{
		{"stranger", "", false},
		{"stranger with malformed list", " ,abc,0", false},
		{"listed approver", "7, 555 ,x", true},
	} {
		t.Setenv("TELEGRAM_APPROVER_IDS", c.approvers)
		f := &fakeTelegram{tap: "allow", from: 555}
		dir, _ := startBroker(t, f, 700*time.Millisecond)
		got, why := AwaitConfirm(context.Background(), dir, testKey, ConfirmRequest{Action: "purchase", Tool: "act"}, 10*time.Second)
		if got != c.want {
			t.Fatalf("%s: AwaitConfirm = %v (%s), want %v", c.name, got, why, c.want)
		}
	}
	if ids := parseApproverIDs(" 12, ,abc,0,-5,34 "); len(ids) != 3 || !ids[12] || !ids[34] || !ids[-5] {
		t.Fatalf("parseApproverIDs = %v", ids)
	}
}

// TestConfirmBrokerTimesOutToDeny: no tap before the timeout denies.
func TestConfirmBrokerTimesOutToDeny(t *testing.T) {
	f := &fakeTelegram{}
	dir, _ := startBroker(t, f, 300*time.Millisecond)
	start := time.Now()
	ok, why := AwaitConfirm(context.Background(), dir, testKey, ConfirmRequest{Action: "send", Tool: "send_email"}, 10*time.Second)
	if ok || !strings.Contains(why, "no answer") {
		t.Fatalf("an unanswered confirm must deny with the reason, got %v %q", ok, why)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("the broker's timeout did not deny promptly (%s)", time.Since(start))
	}
}

// TestAwaitConfirmWithoutBrokerDenies: with nobody answering, the proxy's own
// timeout denies.
func TestAwaitConfirmWithoutBrokerDenies(t *testing.T) {
	if ok, _ := AwaitConfirm(context.Background(), t.TempDir(), testKey, ConfirmRequest{Action: "delete"}, 200*time.Millisecond); ok {
		t.Fatal("no broker must deny")
	}
}

// TestRunProxyRoutesConfirmToBroker: an unattended confirm-set call is held in
// the hand-off dir, not denied at once; an allow forwards it to the backend.
func TestRunProxyRoutesConfirmToBroker(t *testing.T) {
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
	cfg.ComputerUse = config.ComputerUse{Enabled: true, AllowDomains: []string{"example.com"}}
	dir := t.TempDir()
	// A stand-in broker: allow the first request it sees.
	go func() {
		for i := 0; i < 200; i++ {
			m, _ := filepath.Glob(filepath.Join(dir, "*.req.json"))
			if len(m) > 0 {
				id := strings.TrimSuffix(filepath.Base(m[0]), ".req.json")
				_ = os.WriteFile(filepath.Join(dir, id+".res"), []byte("allow "+answerMAC(testKey, id, "allow")), 0o600)
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	t.Setenv("AEON_FAKE_MCP", "ok")
	t.Setenv("AEON_FAKE_MCP_DELAY", "")
	clientIn, toProxy := io.Pipe()
	fromProxy, clientOut := io.Pipe()
	logFile := filepath.Join(t.TempDir(), "spool.log")
	done := make(chan struct{})
	go func() {
		_ = RunProxy(context.Background(), cfg, ProxyOptions{RunID: "r", In: clientIn, Out: clientOut, LogFile: logFile,
			ConfirmDir: dir, ConfirmTimeout: 10 * time.Second, Key: testKey}, os.Args[0], fakeMCPArgs(), nil)
		clientOut.Close()
		close(done)
	}()
	replies := bufio.NewReader(fromProxy)
	io.WriteString(toProxy, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`+"\n")
	if r, _ := replies.ReadString('\n'); !strings.Contains(r, `"id":1`) {
		t.Fatalf("initialize reply = %s", r)
	}
	io.WriteString(toProxy, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"browser_submit","arguments":{}}}`+"\n")
	if r, _ := replies.ReadString('\n'); !strings.Contains(r, "backend:browser_submit") {
		t.Fatalf("an allowed confirm must reach the backend: %s", r)
	}
	toProxy.Close()
	<-done
	if b, _ := os.ReadFile(logFile); !strings.Contains(string(b), "verdict=allow") || !strings.Contains(string(b), "allowed it via telegram") {
		t.Fatalf("the routed allow must be logged with its reason:\n%s", b)
	}
}

// TestConfirmBrokerSendFailureDeniesWithReason: a Telegram send failure denies
// at once and says so, rather than waiting out the window.
func TestConfirmBrokerSendFailureDeniesWithReason(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"ok":false,"error_code":401,"description":"Unauthorized"}`)
	}))
	defer srv.Close()
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go (&ConfirmBroker{Dir: dir, Token: "bad", ChatID: "1", Timeout: time.Minute, APIBase: srv.URL, Poll: 50 * time.Millisecond}).Serve(ctx)
	start := time.Now()
	ok, why := AwaitConfirm(context.Background(), dir, testKey, ConfirmRequest{Action: "purchase"}, 30*time.Second)
	if ok || !strings.Contains(why, "send failed") || !strings.Contains(why, "sendMessage http 401: Unauthorized") || time.Since(start) > 5*time.Second {
		t.Fatalf("send failure must deny promptly with its reason, got %v %q after %s", ok, why, time.Since(start))
	}
}

func TestConfirmBrokerNetworkFailureHidesToken(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close() // nothing listens, so sendMessage fails before any reply
	const token = "123456:SECRET-bot-token"
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go (&ConfirmBroker{Dir: dir, Token: token, ChatID: "1", Timeout: time.Minute, APIBase: srv.URL, Poll: 50 * time.Millisecond}).Serve(ctx)
	ok, why := AwaitConfirm(context.Background(), dir, testKey, ConfirmRequest{Action: "purchase"}, 30*time.Second)
	if ok || !strings.Contains(why, "send failed") {
		t.Fatalf("network failure must deny, got %v %q", ok, why)
	}
	if strings.Contains(why, token) || strings.Contains(why, "SECRET") {
		t.Fatalf("deny reason leaks the bot token: %q", why)
	}
}

func TestConfirmBrokerUnparseableTokenHidesToken(t *testing.T) {
	// A token with a stray newline fails URL parsing, and that error quotes the
	// whole URL, token included.
	const token = "123456:SECRET-bot-token\n"
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go (&ConfirmBroker{Dir: dir, Token: token, ChatID: "1", Timeout: time.Minute, APIBase: "https://api.telegram.org", Poll: 50 * time.Millisecond}).Serve(ctx)
	ok, why := AwaitConfirm(context.Background(), dir, testKey, ConfirmRequest{Action: "purchase"}, 30*time.Second)
	if ok || !strings.Contains(why, "send failed") {
		t.Fatalf("a bad token must deny, got %v %q", ok, why)
	}
	if strings.Contains(why, "SECRET") {
		t.Fatalf("deny reason leaks the bot token: %q", why)
	}
}

// TestAwaitConfirmRejectsForgedAllow (CU-2): the hand-off dir is writable by
// the run, so an answer file the agent writes itself must not approve its own
// action. Only an allow the broker signed with the run's key counts.
func TestAwaitConfirmRejectsForgedAllow(t *testing.T) {
	for _, c := range []struct {
		name   string
		key    []byte
		answer func(id string) string
	}{
		{"bare allow", testKey, func(string) string { return "allow" }},
		{"allow signed with another key", testKey, func(id string) string {
			return "allow " + answerMAC([]byte("another-key-another-key-another!!"), id, "allow")
		}},
		{"allow signed for another request", testKey, func(string) string { return "allow " + answerMAC(testKey, "other", "allow") }},
		{"proxy without a key", nil, func(id string) string { return "allow " + answerMAC(nil, id, "allow") }},
	} {
		dir := t.TempDir()
		go func() {
			for i := 0; i < 200; i++ {
				m, _ := filepath.Glob(filepath.Join(dir, "*.req.json"))
				if len(m) > 0 {
					id := strings.TrimSuffix(filepath.Base(m[0]), ".req.json")
					_ = os.WriteFile(filepath.Join(dir, id+".res"), []byte(c.answer(id)), 0o600)
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
		}()
		if ok, why := AwaitConfirm(context.Background(), dir, c.key, ConfirmRequest{Action: "purchase"}, 5*time.Second); ok {
			t.Fatalf("%s: a forged answer approved the action (%s)", c.name, why)
		}
	}
}
