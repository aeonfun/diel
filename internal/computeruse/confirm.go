package computeruse

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
)

// A confirm-set action in an unattended run is routed to the operator through a
// hand-off directory. The interceptor runs inside omp, whose child env carries
// no channel token (a model must not be able to read it), so it cannot reach
// Telegram itself. It writes a request file and waits; the runner, which holds
// the token, runs a ConfirmBroker that sends Approve/Deny buttons, reads the tap,
// and writes the answer. No answer before the timeout denies the action. The
// hand-off dir is a place the run can write too, so an allow counts only when
// the broker signed it with the run's interceptor key (seal.go).

// ConfirmRequest is one action waiting for the operator.
type ConfirmRequest struct {
	ID     string `json:"id"`
	Action string `json:"action"`
	Tool   string `json:"tool"`
	Target string `json:"target,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// Callback data prefixes for the confirm buttons. They differ from the approval
// card's approve:/reject: so the approvals poller never mistakes one for a run
// approval (it answers and skips an unknown prefix).
const (
	cbAllowPrefix = "cu-allow:"
	cbDenyPrefix  = "cu-deny:"
)

// AwaitConfirm hands req to the broker watching dir and waits up to timeout for
// the operator's answer. Only an allow signed with key allows; an unsigned or
// forged allow, a timeout, a missing broker or any error denies. why says what
// decided it, for the action log.
func AwaitConfirm(ctx context.Context, dir string, key []byte, req ConfirmRequest, timeout time.Duration) (allowed bool, why string) {
	if req.ID == "" {
		b := make([]byte, 6)
		_, _ = rand.Read(b)
		req.ID = hex.EncodeToString(b)
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return false, "confirm request could not be written"
	}
	tmp := filepath.Join(dir, req.ID+".tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return false, "confirm request could not be written"
	}
	if err := os.Rename(tmp, filepath.Join(dir, req.ID+".req.json")); err != nil {
		return false, "confirm request could not be written"
	}
	res := filepath.Join(dir, req.ID+".res")
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(res); err == nil {
			answer := strings.TrimSpace(string(b))
			switch {
			case validAllow(key, req.ID, answer):
				return true, "operator allowed it via telegram"
			case strings.HasPrefix(answer, "allow"):
				return false, "confirm answer was not signed by the broker"
			case answer == "deny":
				return false, "operator denied it via telegram"
			case strings.HasPrefix(answer, "deny:"):
				return false, strings.TrimSpace(strings.TrimPrefix(answer, "deny:"))
			default:
				return false, "unreadable confirm answer"
			}
		}
		select {
		case <-ctx.Done():
			return false, "run ended before the operator answered"
		case <-time.After(300 * time.Millisecond):
		}
	}
	return false, "no answer via telegram within " + timeout.Round(time.Second).String()
}

// ConfirmBroker relays hand-off requests to Telegram and writes the operator's
// answer back.
type ConfirmBroker struct {
	Dir       string
	Workspace string // for the approvals poller's offset watermark (read only)
	RunID     string
	Skill     string
	Token     string
	ChatID    string
	Timeout   time.Duration
	APIBase   string // default https://api.telegram.org
	Client    *http.Client
	// Redact masks the run's secrets in text shown to the operator.
	Redact func(string) string
	// Key is the run's interceptor key; every allow is signed with it.
	Key []byte
	// Poll is the interval between checks (default 1s).
	Poll time.Duration
}

// Serve runs until ctx is done. A request that gets no tap before its timeout is
// answered deny.
func (b *ConfirmBroker) Serve(ctx context.Context) {
	poll := b.Poll
	if poll <= 0 {
		poll = time.Second
	}
	pending := map[string]time.Time{} // request id -> deadline
	for {
		b.sendNew(ctx, pending)
		if len(pending) > 0 {
			b.readTaps(ctx, pending)
			for id, dl := range pending {
				if time.Now().After(dl) {
					b.answer(id, "deny:no answer via telegram within "+b.Timeout.Round(time.Second).String())
					delete(pending, id)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(poll):
		}
	}
}

func (b *ConfirmBroker) sendNew(ctx context.Context, pending map[string]time.Time) {
	matches, _ := filepath.Glob(filepath.Join(b.Dir, "*.req.json"))
	for _, m := range matches {
		id := strings.TrimSuffix(filepath.Base(m), ".req.json")
		if _, seen := pending[id]; seen {
			continue
		}
		if _, err := os.Stat(filepath.Join(b.Dir, id+".res")); err == nil {
			continue
		}
		raw, err := os.ReadFile(m)
		if err != nil {
			continue
		}
		var req ConfirmRequest
		if json.Unmarshal(raw, &req) != nil {
			b.answer(id, "deny:unreadable confirm request")
			continue
		}
		pending[id] = time.Now().Add(b.Timeout)
		if err := b.send(ctx, id, req); err != nil {
			fmt.Fprintf(os.Stderr, "computer-use confirm: telegram send failed, denying %s: %v\n", req.Action, err)
			b.answer(id, "deny:telegram send failed ("+err.Error()+")")
			delete(pending, id)
		}
	}
}

func (b *ConfirmBroker) redact(s string) string {
	if b.Redact != nil {
		return b.Redact(s)
	}
	return s
}

func (b *ConfirmBroker) send(ctx context.Context, id string, req ConfirmRequest) error {
	var t strings.Builder
	fmt.Fprintf(&t, "Aeon Next computer-use needs your OK\n\nSkill: %s (%s)\nAction: %s\nTool: %s\n", b.Skill, b.RunID, req.Action, req.Tool)
	if req.Target != "" {
		fmt.Fprintf(&t, "Target: %s\n", b.redact(req.Target))
	}
	if req.Detail != "" {
		d := b.redact(req.Detail)
		if len(d) > 500 {
			d = d[:497] + "..."
		}
		fmt.Fprintf(&t, "Details: %s\n", d)
	}
	fmt.Fprintf(&t, "\nNo answer within %s denies it.", b.Timeout.Round(time.Minute))
	payload, _ := json.Marshal(map[string]any{
		"chat_id": b.ChatID,
		"text":    t.String(),
		"reply_markup": map[string]any{"inline_keyboard": [][]map[string]string{{
			{"text": "✅ Allow", "callback_data": cbAllowPrefix + id},
			{"text": "❌ Deny", "callback_data": cbDenyPrefix + id},
		}}},
	})
	req2, err := http.NewRequestWithContext(ctx, http.MethodPost, b.base()+"/bot"+b.Token+"/sendMessage", strings.NewReader(string(payload)))
	if err != nil {
		return channels.BotRequestError("sendMessage", b.Token, err)
	}
	req2.Header.Set("Content-Type", "application/json")
	resp, err := b.client().Do(req2)
	if err != nil {
		return channels.BotRequestError("sendMessage", b.Token, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return channels.BotAPIError("sendMessage", resp)
	}
	return nil
}

// readTaps reads pending callback taps. It never advances the approvals
// poller's offset watermark, so a run-approval tap that arrives meanwhile is
// still there for the poller; it only answers its own confirm taps.
func (b *ConfirmBroker) readTaps(ctx context.Context, pending map[string]time.Time) {
	q := url.Values{}
	q.Set("timeout", "0")
	q.Set("allowed_updates", `["callback_query"]`)
	if off := readOffset(b.Workspace); off > 0 {
		q.Set("offset", strconv.FormatInt(off, 10))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.base()+"/bot"+b.Token+"/getUpdates?"+q.Encode(), nil)
	if err != nil {
		return
	}
	resp, err := b.client().Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	var out struct {
		Result []struct {
			CallbackQuery *struct {
				ID   string `json:"id"`
				Data string `json:"data"`
				From struct {
					ID int64 `json:"id"`
				} `json:"from"`
				Message struct {
					Chat struct {
						ID int64 `json:"id"`
					} `json:"chat"`
				} `json:"message"`
			} `json:"callback_query"`
		} `json:"result"`
	}
	if json.NewDecoder(resp.Body).Decode(&out) != nil {
		return
	}
	approvers := parseApproverIDs(os.Getenv("TELEGRAM_APPROVER_IDS"))
	for _, u := range out.Result {
		cq := u.CallbackQuery
		if cq == nil || strconv.FormatInt(cq.Message.Chat.ID, 10) != strings.TrimSpace(b.ChatID) {
			continue
		}
		// The chat alone does not say who tapped: in a group anyone in it can. A
		// tap counts only from the chat's own user (a private DM, where the chat
		// id is the user id) or a listed approver; any other tap is ignored and
		// the request keeps waiting, so it still denies on timeout.
		if cq.From.ID == 0 || (strconv.FormatInt(cq.From.ID, 10) != strings.TrimSpace(b.ChatID) && !approvers[cq.From.ID]) {
			continue
		}
		var id, verdict string
		switch {
		case strings.HasPrefix(cq.Data, cbAllowPrefix):
			id, verdict = strings.TrimPrefix(cq.Data, cbAllowPrefix), "allow"
		case strings.HasPrefix(cq.Data, cbDenyPrefix):
			id, verdict = strings.TrimPrefix(cq.Data, cbDenyPrefix), "deny"
		default:
			continue
		}
		if _, ok := pending[id]; !ok {
			continue
		}
		b.answer(id, verdict)
		delete(pending, id)
		b.toast(ctx, cq.ID, verdict+"ed")
	}
}

// parseApproverIDs reads TELEGRAM_APPROVER_IDS: comma-separated numeric
// Telegram user ids allowed to answer a confirm. Blank, non-numeric and zero
// entries are skipped, so a malformed list grants nobody.
func parseApproverIDs(s string) map[int64]bool {
	out := map[int64]bool{}
	for _, f := range strings.Split(s, ",") {
		n, err := strconv.ParseInt(strings.TrimSpace(f), 10, 64)
		if err != nil || n == 0 {
			continue
		}
		out[n] = true
	}
	return out
}

func (b *ConfirmBroker) answer(id, verdict string) {
	if verdict == "allow" {
		verdict += " " + answerMAC(b.Key, id, "allow")
	}
	_ = os.WriteFile(filepath.Join(b.Dir, id+".res"), []byte(verdict), 0o600)
}

func (b *ConfirmBroker) toast(ctx context.Context, callbackID, text string) {
	q := url.Values{}
	q.Set("callback_query_id", callbackID)
	q.Set("text", text)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.base()+"/bot"+b.Token+"/answerCallbackQuery?"+q.Encode(), nil)
	if err != nil {
		return
	}
	if resp, err := b.client().Do(req); err == nil {
		resp.Body.Close()
	}
}

func (b *ConfirmBroker) base() string {
	if s := strings.TrimRight(strings.TrimSpace(b.APIBase), "/"); s != "" {
		return s
	}
	return "https://api.telegram.org"
}

func (b *ConfirmBroker) client() *http.Client {
	if b.Client != nil {
		return b.Client
	}
	return &http.Client{Timeout: 20 * time.Second}
}

// readOffset reads the approvals poller's update watermark
// (.aeon/telegram-offset), so the broker skips taps already handled.
func readOffset(workspace string) int64 {
	if workspace == "" {
		return 0
	}
	b, err := os.ReadFile(filepath.Join(workspace, ".aeon", "telegram-offset"))
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	return n
}
