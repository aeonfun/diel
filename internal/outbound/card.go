package outbound

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// sticky are the states a changed draft never resets: a send that went out,
// may have gone out, or was declined stays so, and only an explicit --retry
// decision on the new version moves it on. sending is terminal too, and is
// never moved on by a tick at all. withdrawn is not: a draft that comes back
// is carded again.
func sticky(state string) bool {
	return state == StateSent || state == StateFailed || state == StateDeclined
}

// Card brings the records in line with the staged drafts and delivers one
// card per draft version that has none yet. A draft whose content changed
// since its card gets a new card for the new version; the old card's
// buttons then match nothing. A re-staged draft whose earlier version was
// sent, failed or declined gets a card with no buttons that says so. Only
// the schedule owner cards (Tick): the committed CardedAt keeps it to one.
func Card(ctx context.Context, cfg *config.File, d Deps) (int, error) {
	d = d.withDefaults()
	var err error
	if d.Signer, err = Ready(cfg, d.Getenv, d.GOOS, d.Signer); err != nil {
		return 0, err
	}
	ws := cfg.WorkspaceDir
	drafts, err := ListDrafts(ws)
	if err != nil {
		return 0, err
	}
	now := d.Now()
	seen := map[string]bool{}
	n := 0
	for _, dr := range drafts {
		seen[dr.ID] = true
		rec, err := Load(ws, dr.ID)
		if err != nil {
			continue
		}
		if dr.Unrouted() || dr.Blocked() {
			if c, err := noteUnsendable(ctx, cfg, d, rec, dr, now); err != nil {
				return n, err
			} else if c {
				n++
			}
			continue
		}
		if !dr.Sendable() {
			if rec != nil && open(rec.State) {
				withdraw(rec, "the draft no longer awaits a send")
				_ = Save(ws, rec, now)
			}
			continue
		}
		if rec != nil && rec.State == StateDeclined && rec.Hash == dr.Hash && rec.Previous == "" {
			// A decline lives in the signed record; only this pass, on the
			// owner, writes it into the draft. An unsigned one is no
			// decision: the draft is carded again.
			if d.Signer.decisionOK(rec.ID, rec.Decision) && rec.Decision.Decision == "reject" && rec.Decision.Hash == dr.Hash {
				if err := setFrontmatter(ws, rec.Draft, [][2]string{{"status", DeclinedStatus}, {"declined_by", rec.Decision.Operator}, {"declined_at", rec.Decision.At.UTC().Format(time.RFC3339)}}); err != nil {
					rec.Result = "declined by " + rec.Decision.Operator + "; draft not updated: " + err.Error()
					_ = Save(ws, rec, now)
				}
				continue
			}
			refresh(rec, dr)
			rec.Result = "the decline carried no valid signed decision; carded again"
		}
		changed := false
		switch {
		case rec == nil:
			// No record is not proof of no send: a run can delete one.
			// When history shows a send claim for this draft, it gets the
			// re-staged card, no buttons, and only --retry sends it.
			claimed, err := claimedBefore(d, ws, dr.ID)
			if err != nil {
				continue
			}
			rec = &Record{ID: dr.ID}
			refresh(rec, dr)
			if claimed {
				rec.State, rec.PreviousState = StateSent, StateSent
				rec.Previous = "sent before (its record is gone; git history shows a send claim)"
			}
			changed = true
		case rec.State == StateSending:
			// Outcome unknown: only the operator moves it on.
			continue
		case sticky(rec.State):
			if rec.Hash != dr.Hash {
				restage(rec, dr)
				changed = true
			}
		case rec.Hash != dr.Hash, rec.State == StateUnrouted, rec.State == StateWithdrawn:
			refresh(rec, dr)
			changed = true
		}
		if rec.CardedAt.IsZero() && (rec.State == StatePending || sticky(rec.State)) {
			// A new card, a new nonce: no tap on an earlier card matches it.
			rec.CardNonce = newNonce()
		}
		if rec.CardedAt.IsZero() && (rec.State == StatePending || sticky(rec.State)) && cardDelivered(ctx, cfg, d, rec, dr) {
			rec.CardedAt = now
			n++
			changed = true
		}
		// An unchanged record is not rewritten, so a quiet tick commits nothing.
		if changed {
			if err := Save(ws, rec, now); err != nil {
				return n, err
			}
		}
	}
	recs, err := List(ws)
	if err != nil {
		return n, err
	}
	for _, rec := range recs {
		if !seen[rec.ID] && open(rec.State) {
			withdraw(rec, "the draft left the queue")
			_ = Save(ws, rec, now)
		}
	}
	return n, nil
}

// claimedBefore reports whether git history shows a send claim commit for
// draft id, read through d's sync, else the workspace's own git.
func claimedBefore(d Deps, ws, id string) (bool, error) {
	var sync Sync = GitSync{Workspace: ws}
	if d.Sync != nil {
		sync = d.Sync
	}
	subjects, err := sync.ClaimsSince(time.Time{})
	if err != nil {
		return false, err
	}
	for _, s := range subjects {
		if strings.HasPrefix(s, claimSubject+id+" grant ") {
			return true, nil
		}
	}
	return false, nil
}

// open are the states a draft leaving the queue withdraws: nothing was
// decided for good or sent yet.
func open(state string) bool {
	return state == StatePending || state == StateApproved || state == StateUnrouted || state == StateBlocked
}

// refresh points rec at draft's current version as a fresh pending record:
// any decision or card for an earlier version no longer applies. Claims stay:
// they are what was sent.
func refresh(rec *Record, dr *Draft) {
	rec.Draft, rec.Hash = dr.Path, dr.Hash
	rec.Channel, rec.Repo, rec.To, rec.Severity, rec.Title = dr.Channel, dr.Repo, dr.To, dr.Severity, dr.Title
	rec.State, rec.CardedAt, rec.CardNonce, rec.Decision, rec.Held = StatePending, time.Time{}, "", nil, ""
}

// restage points a sticky record at the draft's new version without
// leaving its state: Previous keeps what happened to the earlier version,
// and the card for the new one carries it.
func restage(rec *Record, dr *Draft) {
	prev := fmt.Sprintf("%s (version %s)", rec.State, short(rec.Hash))
	if rec.Ref != "" {
		prev += ": " + rec.Ref
	} else if rec.Result != "" {
		prev += ": " + rec.Result
	}
	state := rec.State
	refresh(rec, dr)
	rec.State, rec.Previous, rec.PreviousState = state, prev, state
}

func withdraw(rec *Record, why string) {
	rec.State, rec.Held, rec.Result = StateWithdrawn, "", why+"; nothing sent"
}

func short(hash string) string {
	if len(hash) > 8 {
		return hash[:8]
	}
	return hash
}

// noteUnsendable records a draft that awaits a send but cannot be carded:
// it names no channel (unrouted), or names pvr or email with a problem
// (blocked: a duplicate key, a control character, a summary too long, an
// unknown ecosystem). The operator hears it once per version, so it is never
// silently skipped. It reports whether a notice went out.
func noteUnsendable(ctx context.Context, cfg *config.File, d Deps, rec *Record, dr *Draft, now time.Time) (bool, error) {
	state, title := StateUnrouted, "disclosure draft has no channel"
	body := fmt.Sprintf("%s for %s awaits a send but has no `channel:` field, so the engine neither cards nor sends it. %s.",
		code(dr.Path), code(orDash(dr.Repo)), ChannelHint)
	if dr.Blocked() {
		state, title = StateBlocked, "disclosure draft cannot be carded"
		body = fmt.Sprintf("%s for %s (%s) awaits a send but cannot be carded or sent: %s. Fix the draft; its next version is carded.",
			code(dr.Path), code(orDash(dr.Repo)), dr.Channel, dr.Problem)
	}
	switch {
	case rec == nil:
		rec = &Record{ID: dr.ID}
	case rec.State == StateSending || sticky(rec.State):
		// An outcome stands; only the operator moves it on.
		return false, nil
	case rec.State == state && rec.Hash == dr.Hash && !rec.CardedAt.IsZero():
		return false, nil
	}
	if rec.State != state || rec.Hash != dr.Hash {
		refresh(rec, dr)
		rec.State = state
		rec.Result = dr.Problem
	}
	sent := true
	if tg, sl, grant := channelsFor(cfg, now); tg || sl {
		res := d.Notify.Send(ctx, channels.Message{
			Title: instanceTitle(cfg, title), Body: body,
			Telegram: tg, Slack: sl, Severity: channels.Warn, ThreadKey: "outbound", Workspace: cfg.WorkspaceDir,
		})
		sent = delivered(cfg, res, grant, now)
	}
	if sent {
		rec.CardedAt = now
	}
	return sent, Save(cfg.WorkspaceDir, rec, now)
}

// ChannelHint is what to do about a draft with no channel: the draft's own
// intake notes say which route the project takes.
const ChannelHint = "Set channel: email, pvr or portal, per the draft's intake (portal is a route you send by hand)"

// channelsFor is where the dispatcher's messages go: the enabled channels,
// when a sends_notifications grant covers this executor, as for every
// engine alert, and that grant to charge on delivery.
func channelsFor(cfg *config.File, now time.Time) (tg, sl bool, grant string) {
	grant = cfg.FindGrant(config.GrantWant{Cap: "sends_notifications", Runtime: ledger.CurrentExecutor()}, now)
	if grant == "" {
		return false, false, ""
	}
	return cfg.Channels.Telegram.Enabled, cfg.Channels.Slack.Enabled, grant
}

// delivered reports whether res reached a channel, charging grant if so.
func delivered(cfg *config.File, res channels.Result, grant string, now time.Time) bool {
	if res.Status != channels.StatusDelivered && res.Status != channels.StatusPartial {
		return false
	}
	if grant != "" {
		_ = config.IncrDaily(cfg.WorkspaceDir, grant, now)
	}
	return true
}

// cardDelivered sends the card for rec and reports whether it is out. With
// no channel enabled the card is `aeon outbound show`, so it counts as
// delivered.
func cardDelivered(ctx context.Context, cfg *config.File, d Deps, rec *Record, dr *Draft) bool {
	now := d.Now()
	tg, sl, grant := channelsFor(cfg, now)
	if !tg && !sl {
		return true
	}
	send := d.Signer.CardToken(rec.ID, rec.Hash, rec.CardNonce, "approve")
	decline := d.Signer.CardToken(rec.ID, rec.Hash, rec.CardNonce, "reject")
	return delivered(cfg, d.Notify.Send(ctx, cardMessage(cfg, rec, dr, tg, sl, send, decline)), grant, now)
}

// newNonce is a fresh random card nonce.
func newNonce() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func cardMessage(cfg *config.File, rec *Record, dr *Draft, tg, sl bool, send, decline string) channels.Message {
	title, ap := "disclosure: send?", &channels.ApprovalPrompt{Draft: rec.ID, Token: send, DeclineToken: decline, Version: short(rec.Hash)}
	if sticky(rec.State) {
		// No buttons: only an explicit --retry may send it again.
		title, ap = "disclosure: re-staged after "+rec.State, &channels.ApprovalPrompt{Draft: rec.ID, Version: short(rec.Hash), Retry: true}
	}
	return channels.Message{
		Title:     instanceTitle(cfg, title),
		Body:      CardText(rec, dr),
		Telegram:  tg,
		Slack:     sl,
		Severity:  channels.Warn,
		ThreadKey: "outbound",
		Workspace: cfg.WorkspaceDir,
		Approval:  ap,
	}
}

// CardText is the card for rec's version of dr, the same text the channels
// get and `aeon outbound show` prints. It carries the full text that
// would be sent: an approval covers every byte of that version.
func CardText(rec *Record, dr *Draft) string {
	var b strings.Builder
	if sticky(rec.State) {
		fmt.Fprintf(&b, "**Previous send may have landed:** %s. Check %s before sending this version too.\n\n", code(orDash(rec.Previous)), code(dr.Repo))
	}
	// Every field the draft controls is shown as code, so none can pass for
	// a line of the card.
	fmt.Fprintf(&b, "**%s** for %s\n", channelLabel(dr), code(dr.Repo))
	if dr.Channel == ChannelEmail {
		if dom := recipientMismatch(dr); dom != "" {
			fmt.Fprintf(&b, "**Check the recipient: %s does not look like a domain of %s.**\n", code(dom), code(dr.Repo[:strings.Index(dr.Repo, "/")]))
		}
		fmt.Fprintf(&b, "To: %s\nSubject: %s\n", code(dr.To), code(dr.Title))
	} else {
		fmt.Fprintf(&b, "Title: %s\n", code(dr.Title))
	}
	if dr.Severity != "" || dr.Confidence != "" {
		fmt.Fprintf(&b, "Severity %s, confidence %s\n", code(orDash(dr.Severity)), code(orDash(dr.Confidence)))
	}
	if dr.Note != "" {
		fmt.Fprintf(&b, "Note: %s\n", dr.Note)
	}
	if hidden := hiddenChars(dr.Body); hidden != "" {
		fmt.Fprintf(&b, "**The text holds characters that do not show or reorder the line (%s): what you read may not be what is sent.**\n", hidden)
	}
	fmt.Fprintf(&b, "Draft: %s (version %s)\n\nFull text that would be sent:\n", code(dr.Path), short(rec.Hash))
	body := dr.Body
	if strings.Contains(body, "```") {
		body = strings.ReplaceAll(body, "```", "'''")
		b.WriteString("(``` in the text is shown as ''' here; it is sent unchanged)\n")
	}
	b.WriteString("```\n" + body + "\n```\n\n")
	if sticky(rec.State) {
		fmt.Fprintf(&b, "To send this version anyway: `aeon outbound approve %s --version %s --retry` (it records the decision; the schedule owner sends). To drop it: `aeon outbound reject %s`.", rec.ID, short(rec.Hash), rec.ID)
	} else {
		fmt.Fprintf(&b, "Send files exactly this version, the full text above; an edit to the draft voids this card. Terminal: `aeon outbound approve %s --version %s` or `aeon outbound reject %s`", rec.ID, short(rec.Hash), rec.ID)
	}
	return b.String()
}

// hiddenChars lists, as U+XXXX, the first few zero-width, bidi or other
// format characters in text, "" when there is none.
func hiddenChars(text string) string {
	var out []string
	for _, r := range text {
		if r == '\n' || r == '\t' || !(unicode.Is(unicode.Cf, r) || unicode.IsControl(r)) {
			continue
		}
		if c := fmt.Sprintf("U+%04X", r); !slices.Contains(out, c) {
			out = append(out, c)
			if len(out) == 3 {
				break
			}
		}
	}
	return strings.Join(out, ", ")
}

// code shows a draft-controlled value as inline code: a backtick in it
// would end the span, so it is shown as a quote.
func code(s string) string {
	return "`" + strings.ReplaceAll(s, "`", "'") + "`"
}

// recipientMismatch is the email recipient's domain when none of its labels
// looks like the repo owner's name, "" when one does: a recipient at an
// unrelated domain is flagged on the card in bold.
func recipientMismatch(dr *Draft) string {
	owner, _, _ := strings.Cut(dr.Repo, "/")
	_, domain, _ := strings.Cut(strings.ToLower(dr.To), "@")
	norm := strings.NewReplacer("-", "", "_", "", ".", "")
	o := norm.Replace(strings.ToLower(owner))
	labels := strings.Split(domain, ".")
	if len(labels) > 1 {
		labels = labels[:len(labels)-1] // the TLD names no one
	}
	for _, l := range labels {
		l = norm.Replace(l)
		if l == o || (len(l) >= 4 && strings.Contains(o, l)) || (len(o) >= 4 && strings.Contains(l, o)) {
			return ""
		}
	}
	return domain
}

func channelLabel(dr *Draft) string {
	switch dr.Channel {
	case ChannelPVR:
		return "GitHub private vulnerability report"
	case ChannelEmail:
		return "Email"
	}
	return dr.Channel
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// instanceTitle names the instance in a message title, as run messages do.
func instanceTitle(cfg *config.File, title string) string {
	name := strings.TrimSuffix(gitpub.OriginRepo(cfg.WorkspaceDir), ".git")
	name = name[strings.LastIndex(name, "/")+1:]
	if name == "" {
		name = filepath.Base(cfg.WorkspaceDir)
	}
	return title + " · " + name
}
