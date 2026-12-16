package channels

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aeonfun/diel/internal/channels/format"
)

type Delivery struct {
	Telegram string `json:"telegram,omitempty"`
	Slack    string `json:"slack,omitempty"`
}

// Severity ranks a message so adapters can label it and the trace/scorer can see
// how urgent an outbound was (§13). Ordered low -> high.
type Severity string

const (
	Info  Severity = "info"
	Warn  Severity = "warn"
	Error Severity = "error"
)

// Normalize returns a known severity, defaulting an empty or unknown value to
// Info so a caller never has to set it.
func (s Severity) Normalize() Severity {
	switch Severity(strings.ToLower(strings.TrimSpace(string(s)))) {
	case Warn:
		return Warn
	case Error:
		return Error
	default:
		return Info
	}
}

// label is the rendered prefix for a non-info severity; info is unlabeled to keep
// routine output quiet.
func (s Severity) label() string {
	switch s.Normalize() {
	case Warn:
		return "[WARN] "
	case Error:
		return "[ERROR] "
	default:
		return ""
	}
}

// Message is one outbound notification. Severity labels urgency; ThreadKey groups
// related messages into a channel thread (a Telegram forum topic and/or reply
// chain). Workspace is where threading state persists; empty disables threading.
// Approval, when set, turns the message into an approval card: Telegram renders
// tappable Approve/Reject buttons (answered by the daemon's approval poller) and
// Slack renders an actions block with a link to the PR and the exact CLI commands.
type Message struct {
	Title string
	Body  string
	// Footer is the usage line already appended to Body; the Telegram rich
	// message draws it as a footer block. Empty for a message without one.
	Footer    string
	Telegram  bool
	Slack     bool
	Severity  Severity
	ThreadKey string
	Workspace string
	Approval  *ApprovalPrompt
}

// ApprovalPrompt is the go/no-go a message asks for. RunID is the run awaiting a
// decision (the callback target); PRURL, when set, is linked from a Slack button
// and the message body. A disclosure card (internal/outbound) sets Draft and
// Token instead: Draft is the staged draft's id, Token binds the buttons to the
// exact draft version and card (DeclineToken is the Decline button's), and
// Version is that version's short hash for the terminal command. A card with no Token has no buttons; Retry
// makes its command an explicit --retry.
type ApprovalPrompt struct {
	RunID string
	PRURL string
	Draft string
	Token string
	// DeclineToken is the Decline button's own token: a Decline tap never
	// carries the Send token.
	DeclineToken string
	Version      string
	Retry        bool
	// ApproveData and RejectData, when set, are the Approve and Reject
	// buttons' callback data as the sender signed them (the prs job's
	// approval cards), instead of the run id.
	ApproveData, RejectData string
}

// Callback data prefixes for Telegram inline approval buttons. The poller parses
// "<prefix><run-id>" back into an Approve decision, and "<prefix><token>" for a
// disclosure card into a send or decline decision.
const (
	CBApprovePrefix = "approve:"
	CBRejectPrefix  = "reject:"
	CBSendPrefix    = "send:"
	CBDeclinePrefix = "decline:"
)

// Aggregate delivery statuses a Result carries. They match the ledger's notify
// states. StatusPartial means at least one requested channel accepted the
// message and at least one failed; the failed ones stay queued for retry.
const (
	StatusDelivered = "delivered"
	StatusPartial   = "partial"
	StatusFailed    = "failed"
	StatusSkipped   = "skipped"
)

type Result struct {
	Status    string            `json:"status"`
	Severity  Severity          `json:"severity,omitempty"`
	ThreadKey string            `json:"thread_key,omitempty"`
	Receipts  map[string]string `json:"receipts,omitempty"`
	Errors    map[string]string `json:"errors,omitempty"`
	Rendered  Delivery          `json:"rendered"`
}

type Notifier interface {
	Send(ctx context.Context, m Message) Result
}

type HTTP struct {
	Client *http.Client
	// TelegramLinkPreviews lets Telegram show a preview card for the first link
	// in a message ([channels.telegram] link_previews). Off by default: a
	// digest full of links would otherwise end in an unrelated page's card.
	TelegramLinkPreviews bool
	// TelegramRichMessages sends Telegram messages as rich messages
	// (sendRichMessage) when they fit its limits ([channels.telegram]
	// rich_messages, on unless set to false). The zero value here is off; the
	// runner sets it from config. Any refusal falls back to the HTML path.
	TelegramRichMessages bool
	// TelegramToken, when set, is the bot that sends instead of
	// TELEGRAM_BOT_TOKEN (the prs job's approvals bot).
	TelegramToken string
}

func New() HTTP {
	return HTTP{Client: &http.Client{Timeout: 20 * time.Second}}
}

func (h HTTP) Send(ctx context.Context, m Message) Result {
	sev := m.Severity.Normalize()
	res := Result{
		Status:    StatusSkipped,
		Severity:  sev,
		ThreadKey: strings.TrimSpace(m.ThreadKey),
		Receipts:  map[string]string{},
		Errors:    map[string]string{},
		Rendered: Delivery{
			Telegram: RenderTelegram(m.Title, m.Body, sev),
			Slack:    RenderSlack(m.Title, m.Body, sev),
		},
	}
	sent := 0
	failed := 0
	if m.Telegram {
		token := os.Getenv("TELEGRAM_BOT_TOKEN")
		if h.TelegramToken != "" {
			token = h.TelegramToken
		}
		chat := os.Getenv("TELEGRAM_CHAT_ID")
		if token == "" || chat == "" {
			// An enabled channel with no credentials is a failed delivery, not a
			// skip: counting it failed keeps the item in the outbox (and, once its
			// attempts run out, in the dead-letter store) instead of silently
			// dropping a message the operator turned a channel on for.
			res.Errors["telegram"] = "telegram is enabled but TELEGRAM_BOT_TOKEN or TELEGRAM_CHAT_ID is unset"
			failed++
		} else if id, receipt, err := h.telegram(ctx, token, chat, res.Rendered.Telegram, m); err != nil {
			res.Errors["telegram"] = err.Error()
			failed++
		} else {
			res.Receipts["telegram"] = receipt
			_ = saveMessageID(m.Workspace, "telegram", m.ThreadKey, id)
			sent++
		}
	}
	if m.Slack {
		hook := os.Getenv("SLACK_WEBHOOK_URL")
		if hook == "" {
			res.Errors["slack"] = "slack is enabled but SLACK_WEBHOOK_URL is unset"
			failed++
		} else if err := h.slack(ctx, hook, res.Rendered.Slack, m); err != nil {
			res.Errors["slack"] = err.Error()
			failed++
		} else {
			// Slack incoming webhooks cannot thread (no returned ts, no thread_ts
			// support); record the key so a later bot-token adapter can thread and
			// the trace still shows the intended grouping.
			res.Receipts["slack"] = "ok"
			sent++
		}
	}
	res.Status = aggregate(sent, failed)
	return res
}

// aggregate folds per-channel outcomes into one status: delivered only when
// every requested channel accepted the message, partial when some did and some
// failed, failed when none did, and skipped when no channel was requested.
func aggregate(sent, failed int) string {
	switch {
	case failed == 0 && sent > 0:
		return StatusDelivered
	case failed > 0 && sent > 0:
		return StatusPartial
	case failed > 0:
		return StatusFailed
	default:
		return StatusSkipped
	}
}

// RenderTelegram renders the canonical content as the Telegram HTML that is
// sent (parse_mode HTML): the title in bold, prefixed with a severity label for
// non-info messages (§13), then the markdown body converted by
// format.MarkdownToTelegramHTML. The text is not cut here: a body longer than
// one Telegram message is sent as ordered parts (format.SplitTelegramHTML).
func RenderTelegram(title, body string, sev Severity) string {
	head := ""
	if t := strings.TrimSpace(sev.label() + strings.TrimSpace(title)); t != "" {
		head = "<b>" + format.EscapeHTML(t) + "</b>\n\n"
	}
	return strings.TrimSpace(head + format.MarkdownToTelegramHTML(body))
}

// RenderSlack renders the canonical content as the Slack mrkdwn text that is
// sent as the message's notification fallback: the title in bold, prefixed with
// a severity label for non-info messages (§13), then the markdown body
// converted by format.MarkdownToSlackMrkdwn. The blocks carry the same body.
func RenderSlack(title, body string, sev Severity) string {
	return format.SlackText(title, sev.label(), body)
}

// telegramLimit is the most bytes one Telegram message carries. Telegram caps a
// message at 4096 characters of text after its markup is parsed, so a byte
// budget below that on the HTML never overflows it however many bytes each
// character takes.
const telegramLimit = 3900

// TelegramParts splits rendered Telegram HTML into the ordered messages
// telegram sends (format.SplitTelegramHTML at telegramLimit).
func TelegramParts(text string) []string {
	return format.SplitTelegramHTML(text, telegramLimit)
}

// RuneCut returns the largest byte offset at or below n that does not fall
// inside a UTF-8 rune, so s[:RuneCut(s, n)] is always whole characters.
func RuneCut(s string, n int) int {
	if n >= len(s) {
		return len(s)
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return n
}

// telegram sends text (Telegram HTML, see RenderTelegram) and returns the id of
// the last message sent (for reply-chain threading) and the channel's receipt. It sets message_thread_id
// for a configured forum topic and reply_to_message_id for the previous message
// on this thread key. A text longer than one Telegram message goes out as
// ordered parts: each later part replies to the part before it on a threaded
// key, every part keeps the forum topic, and an approval card's buttons ride on
// the last part under the full text. A part whose markup Telegram refuses is
// sent again as plain text, so it arrives readable rather than not at all, and
// the receipt says so (see PlainFallback) for doctor to report. A failed part
// fails the channel, so the outbox retries the message.
func (h HTTP) telegram(ctx context.Context, token, chat, text string, m Message) (int64, string, error) {
	rich := ""
	if h.TelegramRichMessages {
		id, reason, err := h.telegramRich(ctx, token, chat, m)
		if err != nil {
			return 0, "", err
		}
		if reason == "" {
			return id, "ok", nil
		}
		rich = reason
	}
	parts := TelegramParts(text)
	reply := lastMessageID(m.Workspace, "telegram", m.ThreadKey)
	threaded := m.Workspace != "" && strings.TrimSpace(m.ThreadKey) != ""
	var last int64
	plain := 0
	for i, part := range parts {
		payload := map[string]any{
			"chat_id":    chat,
			"text":       part,
			"parse_mode": "HTML",
		}
		if !h.TelegramLinkPreviews {
			payload["link_preview_options"] = map[string]any{"is_disabled": true}
		}
		if topic := telegramTopicID(m.ThreadKey); topic != 0 {
			payload["message_thread_id"] = topic
		}
		if reply != 0 {
			payload["reply_to_message_id"] = reply
			payload["allow_sending_without_reply"] = true
		}
		if i == len(parts)-1 {
			if rm := approvalReplyMarkup(m.Approval); rm != nil {
				payload["reply_markup"] = rm
			}
		}
		body, _ := json.Marshal(payload)
		url := "https://api.telegram.org/bot" + token + "/sendMessage"
		raw, err := h.postRead(ctx, url, body)
		if isParseError(err) {
			delete(payload, "parse_mode")
			payload["text"] = format.TelegramPlain(part)
			body, _ = json.Marshal(payload)
			raw, err = h.postRead(ctx, url, body)
			if err == nil {
				plain++
			}
		}
		if err != nil {
			err = BotRequestError("sendMessage", token, err)
			if len(parts) > 1 {
				return last, "", fmt.Errorf("part %d/%d: %w", i+1, len(parts), err)
			}
			return last, "", err
		}
		var out struct {
			Result struct {
				MessageID int64 `json:"message_id"`
			} `json:"result"`
		}
		_ = json.Unmarshal(raw, &out)
		if id := out.Result.MessageID; id != 0 {
			last = id
			if threaded {
				reply = id
			}
		}
	}
	if plain > 0 {
		return last, fmt.Sprintf("%s%d of %d parts)", plainFallbackReceipt, plain, len(parts)), nil
	}
	if rich != "" {
		return last, richFallbackReceipt + rich + ")", nil
	}
	return last, "ok", nil
}

// RenderTelegramRich renders the canonical content as the rich message blocks
// sendRichMessage takes: the labeled title as a heading, then the markdown body
// (format.MarkdownToRich). The reason is non-empty when the result does not fit
// Telegram's rich message limits and must go out as HTML parts instead.
//
// footer is the usage line the engine appended to body (Message.Footer). When
// body ends with it, it is cut off and sent as a divider and a footer block. A
// title that repeats the body's first heading (case and a trailing date
// ignored) is not drawn twice.
func RenderTelegramRich(title, body, footer string, sev Severity) (format.Rich, string) {
	footer = strings.TrimSpace(footer)
	if footer != "" {
		if trimmed := strings.TrimRight(body, "\n"); strings.HasSuffix(trimmed, footer) {
			body = strings.TrimRight(strings.TrimSuffix(trimmed, footer), "\n")
		} else {
			footer = ""
		}
	}
	blocks, reason := format.MarkdownToRich(body)
	blocks = format.RichOutcomeQuote(blocks)
	title = strings.TrimSpace(title)
	emoji := format.RichTitleEmoji(title)
	if sev.label() == "" && format.RichSameTitle(title, format.RichFirstHeading(body)) {
		title = ""
		blocks = format.RichPrefixHeading(blocks, emoji)
	} else if title != "" && emoji != "" {
		title = emoji + " " + title
	}
	if t := strings.TrimSpace(sev.label() + title); t != "" {
		blocks = append(format.Rich{format.RichHeading(t)}, blocks...)
	}
	if footer != "" {
		blocks = append(blocks, format.RichFooter(footer)...)
	}
	if len(blocks) > 0 {
		reason = format.RichOverLimit(blocks)
	}
	if len(blocks) == 0 {
		return nil, "empty"
	}
	return blocks, reason
}

// telegramRich sends m as one rich message. It returns the message id when
// Telegram took it. A non-empty reason means the message was not sent as a rich
// message (over the limits, or Telegram answered with an API error) and the
// caller sends the HTML path; a transport error, where the message may have
// arrived, is returned as an error instead so it is never sent twice.
func (h HTTP) telegramRich(ctx context.Context, token, chat string, m Message) (int64, string, error) {
	blocks, reason := RenderTelegramRich(m.Title, m.Body, m.Footer, m.Severity.Normalize())
	if reason != "" {
		return 0, reason, nil
	}
	payload := map[string]any{
		"chat_id":      chat,
		"rich_message": map[string]any{"blocks": blocks},
	}
	if topic := telegramTopicID(m.ThreadKey); topic != 0 {
		payload["message_thread_id"] = topic
	}
	if reply := lastMessageID(m.Workspace, "telegram", m.ThreadKey); reply != 0 {
		payload["reply_parameters"] = map[string]any{"message_id": reply, "allow_sending_without_reply": true}
	}
	if rm := approvalReplyMarkup(m.Approval); rm != nil {
		payload["reply_markup"] = rm
	}
	body, _ := json.Marshal(payload)
	raw, err := h.postRead(ctx, "https://api.telegram.org/bot"+token+"/sendRichMessage", body)
	if err != nil {
		if strings.HasPrefix(err.Error(), "http ") {
			return 0, "api error", nil
		}
		return 0, "", BotRequestError("sendRichMessage", token, err)
	}
	var out struct {
		Result struct {
			MessageID int64 `json:"message_id"`
		} `json:"result"`
	}
	_ = json.Unmarshal(raw, &out)
	return out.Result.MessageID, "", nil
}

// richFallbackReceipt starts the Telegram receipt of a message that was meant
// to go out as a rich message but was sent as HTML: "ok (rich fallback: api
// error)". Over the limits is a normal case, so it is not an error.
const richFallbackReceipt = "ok (rich fallback: "

// plainFallbackReceipt starts the Telegram receipt of a message that arrived
// but had at least one part resent as plain text.
const plainFallbackReceipt = "ok (plain fallback: "

// PlainFallback reports a channel receipt for a message Telegram refused the
// HTML markup of, so at least one part went out as plain text, and returns how
// many: "ok (plain fallback: 1 of 2 parts)" gives "1 of 2 parts". The message
// was delivered, but its formatting was lost, which a converter bug would
// otherwise hide behind a plain "ok".
func PlainFallback(receipt string) (string, bool) {
	rest, ok := strings.CutPrefix(receipt, plainFallbackReceipt)
	return strings.TrimSuffix(rest, ")"), ok
}

// isParseError reports a sendMessage that Telegram refused because it could not
// parse the message's markup (HTTP 400 "can't parse entities").
func isParseError(err error) bool {
	return err != nil && strings.HasPrefix(err.Error(), "http 400:") &&
		strings.Contains(strings.ToLower(err.Error()), "can't parse entities")
}

// BotAPIError turns a non-2xx Telegram Bot API reply into an error that carries
// Telegram's own description. A 409 means the bot has a webhook set or another
// process is calling getUpdates with the same token, so no update is read here
// until that stops.
func BotAPIError(method string, resp *http.Response) error {
	var body struct {
		Description string `json:"description"`
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_ = json.Unmarshal(b, &body)
	msg := fmt.Sprintf("%s http %d", method, resp.StatusCode)
	if d := strings.TrimSpace(body.Description); d != "" {
		msg += ": " + d
	}
	if resp.StatusCode == http.StatusConflict {
		msg += " (either a webhook is set on this bot, so clear it with Telegram's deleteWebhook and confirm with getWebhookInfo, or another poller is running with the same token, so stop it; approval taps are not read here until then)"
	}
	return errors.New(msg)
}

// BotRequestError reports a Bot API call that failed before any reply (network
// error, timeout). Go's *url.Error carries the full request URL, which embeds
// bot<TOKEN>, so only the underlying cause is kept and any leftover copy of the
// token is scrubbed. The cause stays wrapped when it holds no token, so
// errors.Is(err, context.Canceled) still works. It also covers a request that
// could not be built (a token with a stray newline fails URL parsing, and that
// error quotes the URL too) and any call whose URL is itself the secret, such as
// a Slack incoming webhook.
func BotRequestError(method, token string, err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	if token != "" && strings.Contains(err.Error(), token) {
		return fmt.Errorf("%s: %s", method, strings.ReplaceAll(err.Error(), token, "<redacted>"))
	}
	return fmt.Errorf("%s: %w", method, err)
}

// approvalReplyMarkup builds the Telegram inline keyboard for an approval card:
// tappable Approve/Reject buttons whose callback_data addresses the run, or
// Send/Decline buttons addressing one disclosure draft version. The daemon's
// approval poller reads the callback_query and routes it to runner.Approve or
// the outbound dispatcher. Returns nil when the message is not an approval card.
func approvalReplyMarkup(a *ApprovalPrompt) map[string]any {
	if a != nil && strings.TrimSpace(a.Token) != "" {
		return map[string]any{
			"inline_keyboard": [][]map[string]string{{
				{"text": "✅ Send", "callback_data": ApprovalCallbackData(CBSendPrefix, a.Token)},
				{"text": "❌ Decline", "callback_data": ApprovalCallbackData(CBDeclinePrefix, a.DeclineToken)},
			}},
		}
	}
	if a == nil || strings.TrimSpace(a.RunID) == "" {
		return nil
	}
	if a.ApproveData != "" && a.RejectData != "" {
		return map[string]any{
			"inline_keyboard": [][]map[string]string{{
				{"text": "✅ Approve", "callback_data": a.ApproveData},
				{"text": "❌ Reject", "callback_data": a.RejectData},
			}},
		}
	}
	return map[string]any{
		"inline_keyboard": [][]map[string]string{{
			{"text": "✅ Approve", "callback_data": ApprovalCallbackData(CBApprovePrefix, a.RunID)},
			{"text": "❌ Reject", "callback_data": ApprovalCallbackData(CBRejectPrefix, a.RunID)},
		}},
	}
}

// SlackPayload is the webhook body slack posts for m: Block Kit with a header,
// the body as mrkdwn sections, and an approval card's link and commands
// (format.SlackBlocks), plus RenderSlack's text as the notification fallback.
func SlackPayload(m Message) format.SlackPayload {
	// An incoming webhook cannot receive button clicks (that needs a Slack app
	// interactivity endpoint Diel does not run), so the approval card links to
	// the PR and states the exact CLI commands rather than faking interactive
	// buttons.
	var tail []map[string]any
	if m.Approval != nil && (strings.TrimSpace(m.Approval.RunID) != "" || strings.TrimSpace(m.Approval.Draft) != "") {
		tail = slackApprovalBlocks(*m.Approval)
	}
	return format.SlackBlocks(m.Title, m.Severity.label(), m.Body, tail...)
}

func (h HTTP) slack(ctx context.Context, hook, text string, m Message) error {
	msg := SlackPayload(m)
	msg.Text = text
	payload, _ := json.Marshal(msg)
	// The webhook URL is itself the secret, so it gets the same scrub as a bot
	// token when the post fails before any reply.
	if _, err := h.postRead(ctx, hook, payload); err != nil {
		return BotRequestError("webhook", hook, err)
	}
	return nil
}

// slackApprovalBlocks builds the Block Kit an approval card adds under the
// message: a link button to the PR when present, and the exact approve/reject
// commands the operator runs.
func slackApprovalBlocks(a ApprovalPrompt) []map[string]any {
	var blocks []map[string]any
	if url := strings.TrimSpace(a.PRURL); url != "" {
		blocks = append(blocks, map[string]any{
			"type": "actions",
			"elements": []map[string]any{{
				"type": "button",
				"text": map[string]any{"type": "plain_text", "text": "View PR"},
				"url":  url,
			}},
		})
	}
	cmds := fmt.Sprintf("Approve: `diel approve %s`   Reject: `diel approve %s --reject`", a.RunID, a.RunID)
	if a.Draft != "" {
		retry := ""
		if a.Retry {
			retry = " --retry"
		}
		cmds = fmt.Sprintf("Send: `diel outbound approve %s --version %s%s`   Decline: `diel outbound reject %s`", a.Draft, a.Version, retry, a.Draft)
	}
	blocks = append(blocks, map[string]any{
		"type":     "context",
		"elements": []map[string]any{{"type": "mrkdwn", "text": cmds}},
	})
	return blocks
}

// postRead posts payload and returns the response body, erroring on a non-2xx
// status.
func (h HTTP) postRead(ctx context.Context, url string, payload []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("http %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return b, nil
}
