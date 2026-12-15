// Package approvals turns Telegram Approve/Reject button taps into approval
// decisions. The notifier renders inline buttons on an approval card
// (channels.ApprovalPrompt); an incoming webhook cannot receive the tap, so the
// daemon polls getUpdates for callback_query events and routes each to
// runner.Approve. This is the receive half of the decision surface borrowed from
// browser-use/agency: prepare privately, present one tappable decision, act on the
// human's single tap.
package approvals

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aeonfun/diel/internal/channels"
	"github.com/aeonfun/diel/internal/ledger"
)

// Poller reads Telegram callback queries and applies approval decisions. It is
// constructed with an Apply func so it can be unit-tested against a fake HTTP
// server without touching the ledger; RunnerApply wires the real runner.Approve.
type Poller struct {
	Client  *http.Client
	APIBase string // default https://api.telegram.org
	Token   string
	ChatID  string
	// ApproverIDs are the Telegram user ids, besides the private-chat owner
	// (a ChatID equal to the tapper's id), allowed to tap Approve/Reject.
	ApproverIDs []int64
	Workspace   string
	// Apply performs the decision ("approve"/"reject") for a run and returns a
	// short human-readable detail (shown in the callback toast) or an error.
	Apply func(runID, decision, operator string) (string, error)
	// Outbound records a Send/Decline tap on a disclosure card (token names
	// the draft version), when [security] outbound = "approve", on the
	// dispatch path that holds the signing key. Nil refuses such taps, or
	// with HoldOutbound leaves them for that path.
	Outbound func(token, decision, operator string) (string, error)
	// HoldOutbound leaves Send/Decline taps unanswered and unconsumed: the
	// offset watermark stops before the first one, so the dispatch path (the
	// Actions dispatch job) still reads it.
	HoldOutbound bool
	// OutboundOnly reads only Send/Decline taps (Apply may be nil) and leaves
	// run approval taps the same way, for the run job's poller.
	OutboundOnly bool
	// HoldApprovals leaves Approve/Reject taps unanswered and unconsumed, the
	// way HoldOutbound leaves disclosure taps: the Actions run job, whose
	// token cannot merge, leaves them for the prs job (PollApprovals).
	HoldApprovals bool
	// EphemeralRefusals answers a refused tap in a group chat with an ephemeral
	// reply only the tapper sees ([channels.telegram] ephemeral_refusals). Set
	// only where this poller runs on the local scheduler owner, since the reply
	// must reach the tapper while the tap is fresh.
	EphemeralRefusals bool
	// OutcomeButtons replaces an approval card's buttons with one disabled
	// button naming the outcome after an applied tap ([channels.telegram]
	// outcome_buttons), or removes them when Telegram refuses that.
	OutcomeButtons bool

	next int64 // the watermark the last PollOnce reached, for Confirm
}

// offset file: the Telegram update_id watermark, so a poll never reprocesses a tap
// and never acts twice on one decision.
func (p *Poller) offsetPath() string {
	return filepath.Join(p.Workspace, ".diel", "telegram-offset")
}

func (p *Poller) readOffset() int64 {
	b, err := os.ReadFile(p.offsetPath())
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	return n
}

func (p *Poller) writeOffset(n int64) error {
	if err := os.MkdirAll(filepath.Dir(p.offsetPath()), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p.offsetPath(), []byte(strconv.FormatInt(n, 10)), 0o644)
}

func (p *Poller) base() string {
	if b := strings.TrimRight(strings.TrimSpace(p.APIBase), "/"); b != "" {
		return b
	}
	return "https://api.telegram.org"
}

type tgUpdate struct {
	UpdateID      int64            `json:"update_id"`
	CallbackQuery *tgCallbackQuery `json:"callback_query"`
}

type tgCallbackQuery struct {
	ID   string `json:"id"`
	Data string `json:"data"`
	From struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
	} `json:"from"`
	Message struct {
		MessageID int64 `json:"message_id"`
		Chat      struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		} `json:"chat"`
	} `json:"message"`
}

// PollOnce fetches pending callback queries, applies each approval decision, and
// advances the offset watermark. It returns how many decisions it handled. It is
// a no-op (0, nil) when no token/chat is configured, so a daemon can call it every
// tick unconditionally. A malformed or unauthorized callback is answered and
// skipped, never left to replay.
func (p *Poller) PollOnce(ctx context.Context) (int, error) {
	if strings.TrimSpace(p.Token) == "" || strings.TrimSpace(p.ChatID) == "" {
		return 0, nil
	}
	if p.Apply == nil && !p.OutboundOnly {
		return 0, fmt.Errorf("approvals: no Apply configured")
	}
	updates, err := p.getUpdates(ctx, p.readOffset())
	if err != nil {
		return 0, err
	}
	handled := 0
	var maxID, held int64
	for _, u := range updates {
		if u.UpdateID > maxID {
			maxID = u.UpdateID
		}
		cq := u.CallbackQuery
		if cq == nil {
			continue
		}
		if p.leaves(cq.Data) {
			// Another poller's tap: unanswered, and the watermark stops
			// before it so getUpdates never confirms it away.
			if held == 0 || u.UpdateID < held {
				held = u.UpdateID
			}
			continue
		}
		toast, ok := p.handle(cq)
		if ok {
			handled++
			if p.OutcomeButtons {
				p.markOutcome(ctx, cq)
			}
		} else if p.EphemeralRefusals && p.refusedTapper(cq) {
			_ = p.sendEphemeral(ctx, cq.ID, refusalText)
		}
		_ = p.answerCallback(ctx, cq.ID, toast)
	}
	next := maxID + 1
	if held > 0 {
		next = held
	}
	if maxID > 0 {
		p.next = next
	}
	if maxID > 0 && next > p.readOffset() {
		// Advance past the highest update handled so the next poll starts
		// after it.
		if err := p.writeOffset(next); err != nil {
			return handled, err
		}
	}
	return handled, nil
}

// Confirm tells Telegram that every update below the watermark the last
// PollOnce reached was handled (getUpdates with that offset). On a runner
// that keeps no offset file this is what stops the next job from reading the
// same taps again. Call it once the decisions those taps made are on origin;
// a tap left for another poller is above the watermark and stays.
func (p *Poller) Confirm(ctx context.Context) error {
	if p.next <= 0 || strings.TrimSpace(p.Token) == "" {
		return nil
	}
	_, err := p.getUpdates(ctx, p.next)
	return err
}

// leaves reports whether a callback is for another poller: a disclosure tap
// held for the dispatch path, a run approval tap held for the prs job, or a
// run approval tap on a poller that reads disclosure taps only.
func (p *Poller) leaves(data string) bool {
	disclosure := strings.HasPrefix(data, channels.CBSendPrefix) || strings.HasPrefix(data, channels.CBDeclinePrefix)
	if disclosure {
		return p.Outbound == nil && p.HoldOutbound
	}
	if p.HoldApprovals && (strings.HasPrefix(data, channels.CBApprovePrefix) || strings.HasPrefix(data, channels.CBRejectPrefix)) {
		return true
	}
	return p.OutboundOnly
}

// handle validates one callback and applies its decision. It returns the toast to
// show and whether a decision was applied. It rejects callbacks from any chat but
// the configured one, so a tap in another chat can never drive this instance,
// and from any tapper but an authorized approver (authorizedTapper), so a member
// of a group chat cannot merge a PR just by being in the chat.
func (p *Poller) handle(cq *tgCallbackQuery) (string, bool) {
	if fmt.Sprintf("%d", cq.Message.Chat.ID) != strings.TrimSpace(p.ChatID) {
		return "not authorized", false
	}
	if !p.authorizedTapper(cq.From.ID) {
		return "not authorized", false
	}
	operator := cq.From.Username
	if operator == "" {
		operator = "tg:" + strconv.FormatInt(cq.From.ID, 10)
	}
	var decision, runID string
	switch {
	case strings.HasPrefix(cq.Data, channels.CBSendPrefix), strings.HasPrefix(cq.Data, channels.CBDeclinePrefix):
		token, verdict := strings.TrimPrefix(cq.Data, channels.CBSendPrefix), "approve"
		if strings.HasPrefix(cq.Data, channels.CBDeclinePrefix) {
			token, verdict = strings.TrimPrefix(cq.Data, channels.CBDeclinePrefix), "reject"
		}
		if p.Outbound == nil {
			return "outbound approvals are off ([security] outbound is not approve)", false
		}
		detail, err := p.Outbound(token, verdict, operator)
		if err != nil {
			return truncateToast("not applied: " + err.Error()), false
		}
		return truncateToast(detail), true
	case strings.HasPrefix(cq.Data, channels.CBApprovePrefix):
		decision, runID = "approve", strings.TrimPrefix(cq.Data, channels.CBApprovePrefix)
	case strings.HasPrefix(cq.Data, channels.CBRejectPrefix):
		decision, runID = "reject", strings.TrimPrefix(cq.Data, channels.CBRejectPrefix)
	default:
		return "", false
	}
	if strings.TrimSpace(runID) == "" {
		return "bad run id", false
	}
	if channels.IsApprovalCallbackToken(runID) {
		id, err := p.resolveToken(runID)
		if err != nil {
			return truncateToast(decision + " failed: " + err.Error()), false
		}
		runID = id
	}
	detail, err := p.Apply(runID, decision, operator)
	if err != nil {
		return truncateToast(decision + " failed: " + err.Error()), false
	}
	if detail == "" {
		detail = decision + "d"
	}
	return truncateToast(detail), true
}

// refusalText is what a refused tapper reads in an ephemeral reply.
const refusalText = "Only approvers can approve this."

// refusedTapper reports a tap from the configured group chat by a user who is
// not an authorized approver. A private chat gets no ephemeral reply: its only
// tapper is the owner.
func (p *Poller) refusedTapper(cq *tgCallbackQuery) bool {
	return fmt.Sprintf("%d", cq.Message.Chat.ID) == strings.TrimSpace(p.ChatID) &&
		cq.Message.Chat.Type != "" && cq.Message.Chat.Type != "private" &&
		!p.authorizedTapper(cq.From.ID)
}

// outcomeLabel is the text of the disabled button an applied tap leaves on its
// card: "Approved by owner", "Rejected by alice", "Sent by owner".
func (p *Poller) outcomeLabel(cq *tgCallbackQuery) string {
	verb := "Approved"
	switch {
	case strings.HasPrefix(cq.Data, channels.CBRejectPrefix):
		verb = "Rejected"
	case strings.HasPrefix(cq.Data, channels.CBSendPrefix):
		verb = "Sent"
	case strings.HasPrefix(cq.Data, channels.CBDeclinePrefix):
		verb = "Declined"
	}
	who := cq.From.Username
	if chat, err := strconv.ParseInt(strings.TrimSpace(p.ChatID), 10, 64); err == nil && chat == cq.From.ID {
		who = "owner"
	}
	if who == "" {
		who = "tg:" + strconv.FormatInt(cq.From.ID, 10)
	}
	return verb + " by " + who
}

// markOutcome swaps the card's inline keyboard for one disabled button naming
// the outcome, so the card still shows what was decided. When Telegram refuses
// the disabled button (an older Bot API), the keyboard is removed instead, so a
// decided card never keeps live buttons. Best effort: the decision is already
// applied.
func (p *Poller) markOutcome(ctx context.Context, cq *tgCallbackQuery) {
	if cq.Message.MessageID == 0 {
		return
	}
	disabled := map[string]any{"inline_keyboard": [][]map[string]any{{
		{"text": p.outcomeLabel(cq), "disabled": map[string]any{}},
	}}}
	if p.editMarkup(ctx, cq, disabled) != nil {
		_ = p.editMarkup(ctx, cq, map[string]any{"inline_keyboard": [][]map[string]any{}})
	}
}

func (p *Poller) editMarkup(ctx context.Context, cq *tgCallbackQuery, markup map[string]any) error {
	return p.post(ctx, "editMessageReplyMarkup", map[string]any{
		"chat_id":      cq.Message.Chat.ID,
		"message_id":   cq.Message.MessageID,
		"reply_markup": markup,
	})
}

// sendEphemeral replies to a callback query so only the tapper sees it
// (ephemeral_message_parameters with callback_query_id and no receiver). The
// callback must still be answered after.
func (p *Poller) sendEphemeral(ctx context.Context, callbackID, text string) error {
	return p.post(ctx, "sendMessage", map[string]any{
		"text":                         text,
		"ephemeral_message_parameters": map[string]any{"callback_query_id": callbackID},
	})
}

// post calls a Bot API method with a JSON body and returns an error for any
// non-2xx answer.
func (p *Poller) post(ctx context.Context, method string, payload map[string]any) error {
	body, _ := json.Marshal(payload)
	u := fmt.Sprintf("%s/bot%s/%s", p.base(), p.Token, method)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return channels.BotRequestError(method, p.Token, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client().Do(req)
	if err != nil {
		return channels.BotRequestError(method, p.Token, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return channels.BotAPIError(method, resp)
	}
	return nil
}

// authorizedTapper reports whether the Telegram user who tapped may decide. In
// the normal setup TELEGRAM_CHAT_ID is the operator's private chat with the bot,
// whose id is the operator's own user id, so the tapper must be that user. Any
// other user must be listed in ApproverIDs (TELEGRAM_APPROVER_IDS); everyone
// else in a group chat is refused.
func (p *Poller) authorizedTapper(userID int64) bool {
	if userID == 0 {
		return false
	}
	if chat, err := strconv.ParseInt(strings.TrimSpace(p.ChatID), 10, 64); err == nil && chat == userID {
		return true
	}
	for _, id := range p.ApproverIDs {
		if id == userID {
			return true
		}
	}
	return false
}

// ParseApproverIDs parses TELEGRAM_APPROVER_IDS: a comma-separated list of
// Telegram user ids. Blank and non-numeric entries are skipped, so a typo never
// widens who may approve.
func ParseApproverIDs(s string) []int64 {
	var out []int64
	for _, f := range strings.Split(s, ",") {
		n, err := strconv.ParseInt(strings.TrimSpace(f), 10, 64)
		if err != nil || n == 0 {
			continue
		}
		out = append(out, n)
	}
	return out
}

// resolveToken maps a hashed callback token (a button for a run id too long for
// Telegram's 64-byte callback_data) back to the run id it stands for, by
// matching it against the runs awaiting approval. Only pending approvals can
// match, so a token never reaches a decided or unrelated run.
func (p *Poller) resolveToken(token string) (string, error) {
	recs, err := ledger.New(p.Workspace).List()
	if err != nil {
		return "", err
	}
	for _, r := range recs {
		if r == nil || r.Approval == nil || r.Approval.State != ledger.ApprovalPending {
			continue
		}
		if channels.ApprovalCallbackToken(r.ID) == token {
			return r.ID, nil
		}
	}
	return "", fmt.Errorf("no pending approval matches this button")
}

func (p *Poller) getUpdates(ctx context.Context, offset int64) ([]tgUpdate, error) {
	q := url.Values{}
	q.Set("timeout", "0")
	q.Set("allowed_updates", `["callback_query"]`)
	if offset > 0 {
		q.Set("offset", strconv.FormatInt(offset, 10))
	}
	u := fmt.Sprintf("%s/bot%s/getUpdates?%s", p.base(), p.Token, q.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, channels.BotRequestError("getUpdates", p.Token, err)
	}
	resp, err := p.client().Do(req)
	if err != nil {
		return nil, channels.BotRequestError("getUpdates", p.Token, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, channels.BotAPIError("getUpdates", resp)
	}
	var out struct {
		OK     bool       `json:"ok"`
		Result []tgUpdate `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out.Result, nil
}

func (p *Poller) answerCallback(ctx context.Context, id, text string) error {
	if strings.TrimSpace(id) == "" {
		return nil
	}
	q := url.Values{}
	q.Set("callback_query_id", id)
	if text != "" {
		q.Set("text", text)
	}
	u := fmt.Sprintf("%s/bot%s/answerCallbackQuery?%s", p.base(), p.Token, q.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return channels.BotRequestError("answerCallbackQuery", p.Token, err)
	}
	resp, err := p.client().Do(req)
	if err != nil {
		return channels.BotRequestError("answerCallbackQuery", p.Token, err)
	}
	resp.Body.Close()
	return nil
}

func (p *Poller) client() *http.Client {
	if p.Client != nil {
		return p.Client
	}
	return &http.Client{Timeout: 20 * time.Second}
}

// truncateToast keeps a callback answer within Telegram's ~200-char toast limit.
func truncateToast(s string) string {
	if len(s) <= 190 {
		return s
	}
	return s[:channels.RuneCut(s, 187)] + "..."
}
