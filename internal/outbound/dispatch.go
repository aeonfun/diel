package outbound

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scope"
)

// DefaultDailyCap bounds sends per day on an outbound_send grant that sets no
// max_daily_actions of its own.
const DefaultDailyCap = 3

// The receipt logs the security pack keeps; the dispatcher appends to them as
// the skills do, so pvr-triage and vuln-tracker see engine sends too.
const (
	PVRLog   = "memory/pvr-log.json"
	EmailLog = "memory/email-log.json"
)

// DeclinedStatus is the draft status a decline writes: the operator chose not
// to disclose, which no skill should read as a maintainer's answer.
const DeclinedStatus = "operator-declined"

// Deps are the dispatcher's outside world; tests swap every one. Sync has
// no default: without one nothing is ever sent (cards still go out).
// Signer, when nil, is read from Getenv (KeyEnv); GOOS defaults to this
// machine's.
type Deps struct {
	Notify channels.Notifier
	Sender Sender
	Sync   Sync
	Now    func() time.Time
	Getenv func(string) string
	Signer *Signer
	GOOS   string
}

func (d Deps) withDefaults() Deps {
	if d.GOOS == "" {
		d.GOOS = runtime.GOOS
	}
	if d.Notify == nil {
		d.Notify = channels.New()
	}
	if d.Sender == nil {
		d.Sender = HTTPSender{}
	}
	if d.Now == nil {
		d.Now = func() time.Time { return time.Now().UTC() }
	}
	if d.Getenv == nil {
		d.Getenv = os.Getenv
	}
	return d
}

// Paths are the workspace paths the dispatcher writes, for a commit.
func Paths() []string {
	return []string{Dir, DraftDir, PVRLog, EmailLog, config.GrantUsageFile}
}

// Commit commits the dispatcher's paths, unless git is nil.
func Commit(cfg *config.File, git gitpub.Publisher, msg string) error {
	if git == nil {
		return nil
	}
	_, err := git.Commit(cfg.WorkspaceDir, Paths(), msg)
	return err
}

// OwnsSends reports whether this process runs on the executor that sends:
// the [scheduler] owner as configured, never an inferred one (config refuses
// approve without it).
func OwnsSends(cfg *config.File) bool {
	o := strings.TrimSpace(cfg.Scheduler.Owner)
	return o != "" && o == ledger.CurrentExecutor()
}

// maxClaimAttempts bounds how often one dispatch pass re-pulls and claims a
// send again after origin moved under it.
const maxClaimAttempts = 3

// Tick is one dispatcher pass on the schedule owner: send every draft with a
// signed approval of its current bytes, then card every staged draft version
// that has no card yet. A failed pull skips the sends but not the cards.
// Anywhere else, and unless outbound = "approve", it does nothing: a
// decision recorded elsewhere reaches the owner through git. Without the
// signing key, or on a local owner whose skill runs are not all sandboxed,
// it does nothing and says why.
func Tick(ctx context.Context, cfg *config.File, d Deps) (sent, carded int, err error) {
	if !cfg.OutboundApprove() || !OwnsSends(cfg) {
		return 0, 0, nil
	}
	d = d.withDefaults()
	if d.Signer, err = Ready(cfg, d.Getenv, d.GOOS, d.Signer); err != nil {
		return 0, 0, err
	}
	sent, derr := Dispatch(ctx, cfg, d, "")
	carded, cerr := Card(ctx, cfg, d)
	return sent, carded, errors.Join(derr, cerr)
}

// Ready returns the signer the owner works with, or why it may not card,
// sign or send: a local owner must keep every skill run sandboxed, so no run
// can read the key from daemon.env (LocalSandboxGap), and the key must be
// set. have, when not nil, is the signer to use.
func Ready(cfg *config.File, getenv func(string) string, goos string, have *Signer) (*Signer, error) {
	if strings.TrimSpace(cfg.Scheduler.Owner) == "local" {
		if gap := LocalSandboxGap(cfg, goos); gap != "" {
			return nil, fmt.Errorf("outbound: refused: under outbound = \"approve\" a local owner needs every skill run sandboxed, so none can read %s from daemon.env, but %s; nothing is carded or sent until [sandbox] mode = \"macos\" covers them", KeyEnv, gap)
		}
	}
	if have != nil {
		return have, nil
	}
	s, err := NewSigner(getenv)
	if err != nil {
		return nil, fmt.Errorf("outbound: nothing carded or sent: %w", err)
	}
	return s, nil
}

// credential returns the secret a channel sends with, or the name of what is
// missing. Locally GH_GLOBAL falls back to the operator's gh login (the CLI
// fills it); a skill run never sees either.
func credential(channel string, getenv func(string) string) (value, missing string) {
	switch channel {
	case ChannelPVR:
		if v := strings.TrimSpace(getenv("GH_GLOBAL")); v != "" {
			return v, ""
		}
		return "", "GH_GLOBAL"
	case ChannelEmail:
		if strings.TrimSpace(getenv("RESEND_FROM")) == "" {
			return "", "RESEND_FROM"
		}
		if v := strings.TrimSpace(getenv("RESEND_API_KEY")); v != "" {
			return v, ""
		}
		return "", "RESEND_API_KEY"
	}
	return "", "a supported channel"
}

// Dispatch sends every approved record (only the one with id, when set), on
// the schedule owner only. It pulls first and sends nothing when that fails,
// so a decline that reached origin is seen. Each send is claimed on origin
// first (Sync.Claim): the record goes there as sending, with a signed claim
// that uses up the approval and counts against the daily cap, as a plain
// fast-forward push, and only a claim that landed is sent. Every other owner process, or this one with a stale checkout,
// then either sees sending or has its own claim refused. A sending record is
// never picked up again on its own.
func Dispatch(ctx context.Context, cfg *config.File, d Deps, id string) (int, error) {
	if !OwnsSends(cfg) {
		return 0, nil
	}
	d = d.withDefaults()
	var err error
	if d.Signer, err = Ready(cfg, d.Getenv, d.GOOS, d.Signer); err != nil {
		return 0, err
	}
	if d.Sync == nil {
		return 0, errors.New("outbound: no git sync, nothing sent")
	}
	if err := d.Sync.Pull(); err != nil {
		return 0, fmt.Errorf("outbound: pull before sending failed, nothing sent: %w", err)
	}
	recs, err := List(cfg.WorkspaceDir)
	if err != nil {
		return 0, err
	}
	exec := ledger.CurrentExecutor()
	// The state is only a work list: dispatchOne sends nothing without a
	// signed approval of the draft's current bytes.
	n := 0
	for _, listed := range recs {
		if listed.State != StateApproved || (id != "" && listed.ID != id) {
			continue
		}
		// Read again: an earlier record's refused claim pulled origin since
		// the list was made, and a decline may have come with it.
		rec, err := Load(cfg.WorkspaceDir, listed.ID)
		if err != nil || rec == nil || rec.State != StateApproved {
			continue
		}
		if dispatchOne(ctx, cfg, d, rec, exec) {
			n++
		}
	}
	return n, nil
}

// Preview is what dispatching rec would do now: the request it would send,
// or why it would hold. It changes nothing.
func Preview(cfg *config.File, rec *Record, getenv func(string) string, now time.Time) (Request, string) {
	dr, err := ReadDraft(cfg.WorkspaceDir, rec.ID)
	if err != nil || !dr.Sendable() {
		return Request{}, "the draft no longer awaits a send"
	}
	if dr.Hash != rec.Hash && rec.State != StatePending {
		return Request{}, "the draft changed since it was approved; it would be re-carded"
	}
	var s *Signer
	if signer, err := NewSigner(getenv); err == nil {
		s = signer
		if why := s.Approval(rec, dr); why != "" && rec.State == StateApproved {
			return BuildRequest(dr, getenv("RESEND_FROM"), getenv("RESEND_REPLY_TO")), "would refuse: " + why
		}
	}
	_, _, held := preflight(cfg, s, nil, dr, ledger.CurrentExecutor(), now, getenv)
	return BuildRequest(dr, getenv("RESEND_FROM"), getenv("RESEND_REPLY_TO")), held
}

// preflight checks everything a send needs before anything is written: a
// grant whose targets cover the repo (and whose recipients, if set, cover an
// email's address), room under its daily cap, the channel credential, and a
// receipt log the result can be appended to. The cap counts sends from what
// a run cannot take back: the larger of the signed send claims in the
// records (Signer.sentToday) and the claim commits git history shows today
// (Sync.ClaimsSince), never grant-usage.json. With a nil signer (a preview)
// every record claim counts; with a nil sync, history is not read.
func preflight(cfg *config.File, s *Signer, sync Sync, dr *Draft, exec string, now time.Time, getenv func(string) string) (grant, cred, held string) {
	ws := cfg.WorkspaceDir
	names := cfg.GrantsFor(config.GrantWant{Cap: config.OutboundSendCap, Runtime: exec, Target: dr.RepoKey}, now)
	if len(names) == 0 {
		return "", "", fmt.Sprintf("no active %s grant covers %s on %s", config.OutboundSendCap, dr.RepoKey, exec)
	}
	recs, err := List(ws)
	if err != nil {
		return "", "", err.Error()
	}
	var history []string
	if sync != nil {
		day := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
		if history, err = sync.ClaimsSince(day); err != nil {
			return "", "", "could not count today's sends from git history: " + err.Error()
		}
	}
	var why []string
	for _, name := range names {
		g := cfg.Grants[name]
		if dr.Channel == ChannelEmail && !g.RecipientAllowed(dr.To) {
			why = append(why, fmt.Sprintf("grant %s does not list %s in its recipients", name, dr.To))
			continue
		}
		limit := g.MaxDailyActions
		if limit <= 0 {
			limit = DefaultDailyCap
		}
		used := s.sentToday(recs, name, now)
		inLog := 0
		for _, subj := range history {
			if strings.HasSuffix(subj, " grant "+name) {
				inLog++
			}
		}
		if used = max(used, inLog); used >= limit {
			why = append(why, fmt.Sprintf("grant %s reached its daily cap of %d sends", name, limit))
			continue
		}
		grant = name
		break
	}
	if grant == "" {
		return "", "", strings.Join(why, "; ")
	}
	cred, missing := credential(dr.Channel, getenv)
	if missing != "" {
		return grant, "", missing + " is not set on " + exec
	}
	if log := receiptLog(dr.Channel); log != "" {
		if _, err := readLog(ws, log); err != nil {
			return grant, "", err.Error()
		}
	}
	return grant, cred, ""
}

// hold records why an approved record is not sent yet, telling the operator
// once per reason.
func (d Deps) hold(ctx context.Context, cfg *config.File, rec *Record, why string) {
	if rec.Held == why {
		return
	}
	rec.Held = why
	_ = Save(cfg.WorkspaceDir, rec, d.Now())
	d.reply(ctx, cfg, channels.Warn, "held: "+rec.ID, why)
}

// dispatchOne sends one approved record and reports whether it went out.
// Its state only put it on the work list: the send needs a signed approval
// of the draft's current bytes that no earlier claim used (Signer.Approval),
// and an approval git history shows as used is refused too.
func dispatchOne(ctx context.Context, cfg *config.File, d Deps, rec *Record, exec string) bool {
	ws := cfg.WorkspaceDir
	var dr *Draft
	var req Request
	var cred string
	for attempt := 1; ; attempt++ {
		now := d.Now()
		var err error
		dr, err = ReadDraft(ws, rec.ID)
		if err != nil || !dr.Sendable() {
			withdraw(rec, "the draft no longer awaits a send")
			_ = Save(ws, rec, now)
			d.reply(ctx, cfg, channels.Warn, "not sent: "+rec.ID, rec.Result)
			return false
		}
		if dr.Hash != rec.Hash {
			// Never the stale version: the approval was for the old bytes.
			if prev, state := rec.Previous, rec.PreviousState; prev != "" {
				// A retry approval: the earlier outcome stands until the
				// operator approves the new version with --retry.
				if state == "" {
					state = StateFailed
				}
				refresh(rec, dr)
				rec.State, rec.Previous, rec.PreviousState = state, prev, state
			} else {
				refresh(rec, dr)
			}
			rec.Result = "the draft changed after approval; not sent, a new card follows"
			_ = Save(ws, rec, now)
			d.reply(ctx, cfg, channels.Warn, "not sent: "+rec.ID, rec.Result)
			return false
		}
		if why := d.Signer.Approval(rec, dr); why != "" {
			d.refuse(ctx, cfg, rec, dr, why)
			return false
		}
		var grant, held string
		grant, cred, held = preflight(cfg, d.Signer, d.Sync, dr, exec, now, d.Getenv)
		req = BuildRequest(dr, d.Getenv("RESEND_FROM"), d.Getenv("RESEND_REPLY_TO"))
		if held == "" && cfg.Security.OutboundDryRun {
			held = "dry run ([security] outbound_dry_run): would " + req.Method + " " + req.URL
		}
		if held != "" {
			d.hold(ctx, cfg, rec, held)
			return false
		}
		tag := d.Signer.tag(rec.ID, rec.Decision.MAC)
		if used, err := d.Sync.Used(rec.ID, tag); err != nil {
			d.hold(ctx, cfg, rec, "could not read the record's git history, nothing sent: "+err.Error())
			return false
		} else if used {
			d.refuse(ctx, cfg, rec, dr, "git history shows this approval was already used for a send (the record was put back after it)")
			return false
		}
		// The claim: the record as sending with a signed claim naming the
		// approval and the grant it counts against, pushed to origin before
		// the request goes out.
		claimPaths := []string{recordRel(rec.ID)}
		before := snapshot(ws, claimPaths)
		c := Claim{Hash: rec.Hash, Decision: rec.Decision.MAC, Tag: tag, Grant: grant, At: now.UTC()}
		c.MAC = d.Signer.claimMAC(rec.ID, c)
		rec.State, rec.Held = StateSending, ""
		rec.Attempts++
		rec.Claims = append(rec.Claims, c)
		cerr := Save(ws, rec, now)
		if cerr == nil {
			cerr = d.Sync.Claim(claimPaths, claimSubject+rec.ID+" grant "+grant)
		}
		if cerr == nil {
			break
		}
		restore(ws, before)
		fresh, lerr := Load(ws, rec.ID)
		if lerr != nil || fresh == nil {
			return false
		}
		rec = fresh
		// Origin moved (or the push failed): look again from origin's state,
		// where a decline that just landed now shows.
		if err := d.Sync.Pull(); err != nil {
			d.hold(ctx, cfg, rec, "pull failed after a refused claim, nothing sent: "+err.Error())
			return false
		}
		if rec, lerr = Load(ws, rec.ID); lerr != nil || rec == nil {
			return false
		}
		if ownClaim(rec, c) {
			// The push reported an error but landed: origin holds this
			// very claim, so the send is this process's to make.
			break
		}
		if rec.State != StateApproved {
			return false
		}
		if attempt >= maxClaimAttempts {
			d.hold(ctx, cfg, rec, "could not claim the send on origin, nothing sent: "+cerr.Error())
			return false
		}
	}
	now := d.Now()
	ref, err := d.Sender.Send(ctx, req, cred)
	if err != nil {
		rec.State = StateFailed
		rec.Result = strings.ReplaceAll(err.Error(), cred, "[redacted]")
		_ = Save(ws, rec, now)
		publish(cfg, d, rec)
		d.reply(ctx, cfg, channels.Error, "send failed: "+rec.ID, rec.Result+"\n\nNot retried on its own; it may have landed. Check "+rec.Repo+" for it, then `aeon outbound approve "+rec.ID+" --version "+short(rec.Hash)+" --retry` or `reject`.")
		return false
	}
	rec.State, rec.Ref, rec.SentAt, rec.Result = StateSent, ref, now.UTC(), "sent"
	_ = Save(ws, rec, now)
	if err := recordReceipts(ws, rec, dr, now); err != nil {
		rec.Result = "sent; receipts incomplete: " + err.Error()
		_ = Save(ws, rec, now)
	}
	publish(cfg, d, rec)
	d.reply(ctx, cfg, channels.Info, "sent: "+rec.ID, channelLabel(dr)+" for "+rec.Repo+": "+ref)
	return true
}

// ownClaim reports whether rec is sending under exactly claim c, the one
// this process signed (its MAC covers the moment it was made).
func ownClaim(rec *Record, c Claim) bool {
	if rec.State != StateSending || len(rec.Claims) == 0 {
		return false
	}
	last := rec.Claims[len(rec.Claims)-1]
	return last.MAC != "" && hmac.Equal([]byte(last.MAC), []byte(c.MAC))
}

// refuse turns down an approved record whose decision does not authorize
// the send (no decision, a bad signature, another version, an approval
// already used): nothing is sent, the record goes back to pending for a
// fresh card, and the operator hears it as an error, since only a forged or
// rolled back record gets here.
func (d Deps) refuse(ctx context.Context, cfg *config.File, rec *Record, dr *Draft, why string) {
	refresh(rec, dr)
	rec.Result = "refused, nothing sent: " + why
	_ = Save(cfg.WorkspaceDir, rec, d.Now())
	d.reply(ctx, cfg, channels.Error, "refused: "+rec.ID, "Nothing sent: the record was marked approved but "+why+". A fresh card follows; approve that one if you mean to send.")
}

// publish commits and pushes the outcome of one send right away. A failure
// leaves origin at sending, which no process sends again, and the commit for
// the next push.
func publish(cfg *config.File, d Deps, rec *Record) {
	if err := d.Sync.Publish(Paths(), "aeon: outbound "+rec.State+" "+rec.ID); err != nil {
		fmt.Fprintf(os.Stderr, "outbound: publish %s: %v; pushed with the next sync\n", rec.ID, err)
	}
}

// snapshot reads the files a claim writes, nil for one that is missing.
func snapshot(ws string, rels []string) map[string][]byte {
	out := map[string][]byte{}
	for _, rel := range rels {
		b, _, err := scope.ReadFileNoFollow(ws, rel)
		if err == nil {
			out[rel] = b
		} else {
			out[rel] = nil
		}
	}
	return out
}

// restore puts back what snapshot read, removing a file that was missing.
func restore(ws string, snap map[string][]byte) {
	for rel, b := range snap {
		if b == nil {
			_ = os.Remove(filepath.Join(ws, filepath.FromSlash(rel)))
			continue
		}
		_, _ = scope.WriteFileNoFollow(ws, rel, b)
	}
}

// reply tells the operator what happened to a decision, on the channels the
// cards go to. Best effort.
func (d Deps) reply(ctx context.Context, cfg *config.File, sev channels.Severity, title, body string) {
	tg, sl := cfg.Channels.Telegram.Enabled, cfg.Channels.Slack.Enabled
	if !tg && !sl {
		return
	}
	d.Notify.Send(ctx, channels.Message{
		Title: instanceTitle(cfg, "outbound "+title), Body: body,
		Telegram: tg, Slack: sl, Severity: sev, ThreadKey: "outbound", Workspace: cfg.WorkspaceDir,
	})
}

func receiptLog(channel string) string {
	switch channel {
	case ChannelPVR:
		return PVRLog
	case ChannelEmail:
		return EmailLog
	}
	return ""
}

// readLog reads a receipt log: a JSON array, or nothing yet.
func readLog(ws, rel string) ([]json.RawMessage, error) {
	raw, _, err := scope.ReadFileNoFollow(ws, rel)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", rel, err)
	}
	var rows []json.RawMessage
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &rows); err != nil {
			return nil, fmt.Errorf("%s is not a JSON array; fix it before sending", rel)
		}
	}
	return rows, nil
}

// recordReceipts appends the send to the pack's receipt log and moves the
// draft out of the queue, the way the pack's own senders do.
func recordReceipts(ws string, rec *Record, dr *Draft, now time.Time) error {
	at := now.UTC().Format(time.RFC3339)
	by := ""
	if rec.Decision != nil {
		by = rec.Decision.Operator
	}
	var errs []error
	kv := [][2]string{{"sent_at", at}, {"approved_by", by}}
	switch dr.Channel {
	case ChannelPVR:
		kv = append(kv, [2]string{"status", "submitted"}, [2]string{"channel", "pvr"}, [2]string{"ghsa", rec.Ref})
		errs = append(errs, appendLog(ws, PVRLog, map[string]any{
			"repo": rec.Repo, "ghsa": rec.Ref, "url": "https://github.com/" + rec.Repo + "/security/advisories/" + rec.Ref,
			"advisory_state": "triage", "slug": rec.ID, "fingerprint": dr.fm["fingerprint"], "submitted_at": at, "via": "aeon outbound",
		}))
	case ChannelEmail:
		kv = append(kv, [2]string{"status", "email-sent"}, [2]string{"provider_id", rec.Ref})
		errs = append(errs, appendLog(ws, EmailLog, map[string]any{
			"slug": rec.ID, "repo": rec.Repo, "to": dr.To, "subject": dr.Title, "provider_id": rec.Ref, "sent_at": at,
		}))
	}
	errs = append(errs, setFrontmatter(ws, rec.Draft, kv))
	return errors.Join(errs...)
}

func appendLog(ws, rel string, row map[string]any) error {
	rows, err := readLog(ws, rel)
	if err != nil {
		return err
	}
	b, err := json.Marshal(row)
	if err != nil {
		return err
	}
	rows = append(rows, b)
	out, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		return err
	}
	_, err = scope.WriteFileNoFollow(ws, rel, append(out, '\n'))
	return err
}
