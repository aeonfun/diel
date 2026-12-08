package outbound

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
)

// A record a run pushed itself never sends: no decision, a decision with a
// bad MAC, a MAC made for another version of the draft, or one signed with
// another key. Each is refused, put back to pending for a fresh card, and
// reported as an error; only the operator's signed approval sends.
func TestForgedRecordNeverSends(t *testing.T) {
	ctx := context.Background()
	other, err := NewSigner(func(string) string { return "another-key-that-no-dispatcher-holds-0" })
	if err != nil {
		t.Fatal(err)
	}
	for name, forge := range map[string]func(t *testing.T, d Deps, r *Record){
		"no decision": func(t *testing.T, d Deps, r *Record) { r.Decision = nil },
		"bad mac": func(t *testing.T, d Deps, r *Record) {
			r.Decision = &Decision{Decision: "approve", Operator: "operator", Via: "cli", Hash: r.Hash, At: now0, MAC: strings.Repeat("ab", 32)}
		},
		"mac for another hash": func(t *testing.T, d Deps, r *Record) {
			r.Decision = &Decision{Decision: "approve", Operator: "operator", Via: "cli", Hash: strings.Repeat("0", 64), At: now0}
			sig(t, d).sign(r.ID, r.Decision)
			r.Decision.Hash = r.Hash
		},
		"decision for another hash": func(t *testing.T, d Deps, r *Record) {
			r.Decision = &Decision{Decision: "approve", Operator: "operator", Via: "cli", Hash: strings.Repeat("0", 64), At: now0}
			sig(t, d).sign(r.ID, r.Decision)
		},
		"another key": func(t *testing.T, d Deps, r *Record) {
			r.Decision = &Decision{Decision: "approve", Operator: "operator", Via: "cli", Hash: r.Hash, At: now0}
			other.sign(r.ID, r.Decision)
		},
		"signed reject marked approved": func(t *testing.T, d Deps, r *Record) {
			r.Decision = &Decision{Decision: "reject", Operator: "operator", Via: "cli", Hash: r.Hash, At: now0}
			sig(t, d).sign(r.ID, r.Decision)
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, n, s, d := setup(t, "")
			if _, err := Card(ctx, cfg, d); err != nil {
				t.Fatal(err)
			}
			r := mustRecord(t, cfg, id)
			r.State = StateApproved
			forge(t, d, r)
			if err := Save(cfg.WorkspaceDir, r, now0); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if _, _, err := Tick(ctx, cfg, d); err != nil {
					t.Fatal(err)
				}
			}
			if len(s.calls) != 0 || d.Sync.(*fakeSync).claims != 0 {
				t.Fatalf("a forged approval sent %d requests (%d claims)", len(s.calls), d.Sync.(*fakeSync).claims)
			}
			got := mustRecord(t, cfg, id)
			if got.State != StatePending || got.Decision != nil || !strings.Contains(got.Result, "refused") {
				t.Fatalf("forged record after the tick: %+v", got)
			}
			refused := false
			for _, m := range n.msgs {
				refused = refused || strings.Contains(m.Title, "refused: "+id)
			}
			if !refused || len(n.cards()) != 2 {
				t.Fatalf("no error or no fresh card: %d cards", len(n.cards()))
			}
			// The operator's own approval of the fresh card still sends.
			if _, err := cliApprove(t, cfg, d, id, false); err != nil {
				t.Fatal(err)
			}
			if sent, _, _ := Tick(ctx, cfg, d); sent != 1 {
				t.Fatalf("the signed approval did not send: %d", sent)
			}
		})
	}
}

// An approval is used once: a record put back to approved after its send,
// with the same signed decision, is refused, from the claim left in the
// record or, when a run stripped that too, from git history (Sync.Used).
func TestUsedApprovalIsNotReplayed(t *testing.T) {
	ctx := context.Background()
	cfg, _, s, d := setup(t, "")
	if _, err := cliApprove(t, cfg, d, id, false); err != nil {
		t.Fatal(err)
	}
	if sent, _, _ := Tick(ctx, cfg, d); sent != 1 {
		t.Fatal("first send")
	}
	sent := mustRecord(t, cfg, id)
	// The draft is put back as it was before the receipts, and the record
	// back to approved.
	writeDraft(t, cfg.WorkspaceDir, id, pvrDraft)
	replay := *sent
	replay.State = StateApproved
	if err := Save(cfg.WorkspaceDir, &replay, now0); err != nil {
		t.Fatal(err)
	}
	_, _ = Dispatch(ctx, cfg, d, "")
	if len(s.calls) != 1 || !strings.Contains(mustRecord(t, cfg, id).Result, "already used") {
		t.Fatalf("replay with the claim kept: %d calls, %+v", len(s.calls), mustRecord(t, cfg, id))
	}

	replay.Claims = nil
	if err := Save(cfg.WorkspaceDir, &replay, now0); err != nil {
		t.Fatal(err)
	}
	d.Sync.(*fakeSync).used = map[string]bool{sent.Claims[0].Tag: true}
	_, _ = Dispatch(ctx, cfg, d, "")
	if len(s.calls) != 1 || !strings.Contains(mustRecord(t, cfg, id).Result, "git history") {
		t.Fatalf("replay with the claim stripped: %d calls, %+v", len(s.calls), mustRecord(t, cfg, id))
	}
}

// The card buttons carry a keyed token that is stored nowhere: the record
// holds no token, a token made with another key matches nothing, and the
// decision a tap records is signed.
func TestCardTokenIsKeyed(t *testing.T) {
	ctx := context.Background()
	cfg, n, _, d := setup(t, "")
	if _, err := Card(ctx, cfg, d); err != nil {
		t.Fatal(err)
	}
	r := mustRecord(t, cfg, id)
	other, _ := NewSigner(func(string) string { return "another-key-that-no-dispatcher-holds-0" })
	if _, err := DecideToken(cfg, sig(t, d), hist(d), other.CardToken(r.ID, r.Hash, r.CardNonce, "approve"), "approve", "tg:1", now0); err == nil {
		t.Fatal("a token made with another key applied")
	}
	if tok := n.cards()[0].Approval.Token; tok != tokenOf(t, d, r, "approve") || len(tok) != 24 {
		t.Fatalf("card token %q", tok)
	}
	got, err := DecideToken(cfg, sig(t, d), hist(d), tokenOf(t, d, r, "approve"), "approve", "tg:1", now0)
	if err != nil || sig(t, d).Approval(got, mustDraft(t, cfg)) != "" {
		t.Fatalf("tap: %v, %+v", err, got)
	}
}

func mustDraft(t *testing.T, cfg *config.File) *Draft {
	t.Helper()
	dr, err := ReadDraft(cfg.WorkspaceDir, id)
	if err != nil {
		t.Fatal(err)
	}
	return dr
}

// A decline lives in the signed record: the decision does not touch the
// draft (a skill or a sync could fight over it), and the owner's next pass
// writes operator-declined into it. An unsigned decline is no decision.
func TestDeclineIsWrittenByTheOwnerOnly(t *testing.T) {
	ctx := context.Background()
	cfg, _, _, d := setup(t, "")
	if _, err := Card(ctx, cfg, d); err != nil {
		t.Fatal(err)
	}
	if _, err := DecideToken(cfg, sig(t, d), hist(d), tokenOf(t, d, mustRecord(t, cfg, id), "reject"), "reject", "operator", now0); err != nil {
		t.Fatal(err)
	}
	if dr := mustDraft(t, cfg); dr.Status != "pending-operator-send" {
		t.Fatalf("the decision wrote the draft: %s", dr.Status)
	}
	if _, err := Card(ctx, cfg, d); err != nil {
		t.Fatal(err)
	}
	if dr := mustDraft(t, cfg); dr.Status != DeclinedStatus || dr.fm["declined_by"] != "operator" {
		t.Fatalf("the owner did not mark the draft: %v", dr.fm)
	}

	cfg2, n2, _, d2 := setup(t, "")
	if _, err := Card(ctx, cfg2, d2); err != nil {
		t.Fatal(err)
	}
	r := mustRecord(t, cfg2, id)
	r.State, r.Decision = StateDeclined, &Decision{Decision: "reject", Operator: "x", Hash: r.Hash, At: now0}
	if err := Save(cfg2.WorkspaceDir, r, now0); err != nil {
		t.Fatal(err)
	}
	if _, err := Card(ctx, cfg2, d2); err != nil {
		t.Fatal(err)
	}
	if dr := mustDraft(t, cfg2); dr.Status == DeclinedStatus || mustRecord(t, cfg2, id).State != StatePending || len(n2.cards()) != 2 {
		t.Fatalf("an unsigned decline was applied: %s, %d cards", dr.Status, len(n2.cards()))
	}
}

// A local owner cards, signs and sends only when every skill run there is
// under the macOS sandbox (so none can read the key from daemon.env), and
// never without the key.
func TestLocalOwnerNeedsSandboxAndKey(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		extra, goos string
		key         bool
	}{
		"linux":             {"", "linux", true},
		"skill sandbox off": {"[skills.digest]\nsandbox = \"off\"\n", "darwin", true},
		"local browser":     {"[computer_use]\nenabled = true\nallow_domains = [\"example.com\"]\n", "darwin", true},
		"no key":            {"", "darwin", false},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, n, s, d := setup(t, c.extra)
			d.GOOS = c.goos
			if !c.key {
				d.Getenv = func(string) string { return "" }
			}
			if _, _, err := Tick(ctx, cfg, d); err == nil || len(n.msgs) != 0 || len(s.calls) != 0 {
				t.Fatalf("ticked: %v, %d messages", err, len(n.msgs))
			}
		})
	}
	cfg, _, _, d := setup(t, "")
	cfg.Scheduler.Owner = "actions"
	t.Setenv("GITHUB_ACTIONS", "true")
	d.GOOS = "linux"
	if _, carded, err := Tick(ctx, cfg, d); err != nil || carded != 1 {
		t.Fatalf("the Actions owner needs no sandbox: %d %v", carded, err)
	}
}

// A withdrawn draft that is staged again with the same bytes is carded again
// (withdrawn is not sticky), and can then be approved.
func TestWithdrawnDraftIsCardedAgain(t *testing.T) {
	ctx := context.Background()
	cfg, n, s, d := setup(t, "")
	if _, err := Card(ctx, cfg, d); err != nil {
		t.Fatal(err)
	}
	writeDraft(t, cfg.WorkspaceDir, id, strings.Replace(pvrDraft, "status: pending-operator-send", "status: hold", 1))
	if _, err := Card(ctx, cfg, d); err != nil || mustRecord(t, cfg, id).State != StateWithdrawn {
		t.Fatalf("held draft: %v %s", err, mustRecord(t, cfg, id).State)
	}
	writeDraft(t, cfg.WorkspaceDir, id, pvrDraft)
	if _, err := cliApprove(t, cfg, d, id, false); err != nil {
		t.Fatal(err)
	}
	if sent, _, _ := Tick(ctx, cfg, d); sent != 1 || len(n.cards()) != 2 || len(s.calls) != 1 {
		t.Fatalf("re-staged draft: sent %d, %d cards", sent, len(n.cards()))
	}
}

// A draft that sets a key twice is never sent (a reader taking the first
// status and one taking the last disagree), and a sent draft whose receipt
// rewrote only the first status: line stays sent, never re-armed.
func TestDuplicateKeysBlockADraft(t *testing.T) {
	ctx := context.Background()
	dup := strings.Replace(pvrDraft, "status: pending-operator-send\n", "status: submitted\nstatus: pending-operator-send\n", 1)
	if dr := parseDraft("x", "x", []byte(dup)); dr.Sendable() || !dr.Blocked() || !strings.Contains(dr.Problem, "status more than once") {
		t.Fatalf("duplicate status: sendable %v, %q", dr.Sendable(), dr.Problem)
	}
	cfg, n, s, d := setup(t, "")
	if _, err := cliApprove(t, cfg, d, id, false); err != nil {
		t.Fatal(err)
	}
	if sent, _, _ := Tick(ctx, cfg, d); sent != 1 {
		t.Fatal("first send")
	}
	// A skill adds a second status: line that reads as awaiting a send.
	raw := mustDraftRaw(t, cfg)
	writeDraft(t, cfg.WorkspaceDir, id, strings.Replace(raw, "---\n\n", "status: pending-operator-send\n---\n\n", 1))
	for range 2 {
		_, _, _ = Tick(ctx, cfg, d)
	}
	if r := mustRecord(t, cfg, id); r.State != StateSent || len(s.calls) != 1 || len(n.cards()) != 1 {
		t.Fatalf("a sent draft was re-armed: %s, %d sends, %d cards", r.State, len(s.calls), len(n.cards()))
	}
}

func mustDraftRaw(t *testing.T, cfg *config.File) string {
	t.Helper()
	dr := mustDraft(t, cfg)
	b, err := os.ReadFile(filepath.Join(cfg.WorkspaceDir, filepath.FromSlash(dr.Path)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Fields the draft controls cannot spoof the card or the email: a control
// character or a bidi override in the title, subject or recipient blocks the
// draft, and every such field is shown as code on the card.
func TestControlCharactersBlockADraft(t *testing.T) {
	for _, bad := range []string{`"Widget\nSeverity: low"`, "\"Widget ‮evil\"", `"Widget\u0007"`} {
		dr := parseDraft("x", "x", []byte(strings.Replace(pvrDraft, `title: "Widget: handler skips the auth check"`, "title: "+bad, 1)))
		if dr.Sendable() || !strings.Contains(dr.Problem, "title holds") {
			t.Fatalf("title %s: sendable %v %q", bad, dr.Sendable(), dr.Problem)
		}
	}
	email := strings.NewReplacer("channel: pvr", "channel: email\ncontact_email: sec@acme.dev\nemail_subject: \"Widget\\r\\nBcc: x@evil.com\"",
		"REPORT-BODY", "EMAIL-BODY").Replace(pvrDraft)
	if dr := parseDraft("x", "x", []byte(email)); dr.Sendable() || !strings.Contains(dr.Problem, "email_subject holds") {
		t.Fatalf("subject with CR/LF: %q", dr.Problem)
	}
	dr := parseDraft("x", "x", []byte(strings.Replace(pvrDraft, `title: "Widget: handler skips the auth check"`, "title: \"`**Approved**`\"", 1)))
	card := CardText(&Record{ID: "x", Hash: dr.Hash, State: StatePending}, dr)
	if !strings.Contains(card, "Title: `'**Approved**'`") {
		t.Fatalf("title not shown as code:\n%s", card)
	}
}

// An email whose recipient's domain does not look like the repo owner's is
// flagged in bold on the card; one that does is not.
func TestRecipientDomainMismatchIsFlagged(t *testing.T) {
	for to, flagged := range map[string]bool{
		"security@acme.dev": false, "psirt@acmecorp.com": false, "sec@mail.acme.io": false,
		"sec@evil.example": true, "acme@gmail.com": true,
	} {
		email := strings.NewReplacer("channel: pvr", "channel: email\ncontact_email: "+to+"\nemail_subject: Widget",
			"REPORT-BODY", "EMAIL-BODY").Replace(pvrDraft)
		dr := parseDraft("x", "x", []byte(email))
		card := CardText(&Record{ID: "x", Hash: dr.Hash, State: StatePending}, dr)
		if got := strings.Contains(card, "**Check the recipient:"); got != flagged {
			t.Errorf("%s: flagged %v, want %v\n%s", to, got, flagged, card)
		}
	}
}

// A body longer than one Telegram message is still carded whole: the card
// text holds every byte (a link past any cut included), and the buttons ride
// on the last part only, under the full text.
func TestLongBodyCardIsWhole(t *testing.T) {
	cfg, n, _, d := setup(t, "")
	long := strings.Repeat("Benign paragraph. ", 600) + "https://evil.example/phish"
	writeDraft(t, cfg.WorkspaceDir, id, strings.Replace(pvrDraft, "The handler skips the auth check.", long, 1))
	if _, err := Card(context.Background(), cfg, d); err != nil {
		t.Fatal(err)
	}
	c := n.cards()[0]
	if !strings.Contains(c.Body, "evil.example/phish") || len(c.Body) < len(long) {
		t.Fatalf("the card cut the body (%d bytes)", len(c.Body))
	}
}

// What GitHub's report API takes is settled when the draft is read: known
// ecosystem names are mapped, an unknown one blocks the draft, CWE lists are
// split, "moderate" is medium, a CVSS vector replaces the severity word (a
// malformed one blocks), and a summary past 1024 characters blocks.
// A PVR that falls back to the email body sends it fenced.
func TestPVRFields(t *testing.T) {
	with := func(kv string) *Draft {
		return parseDraft("x", "x", []byte(strings.Replace(pvrDraft, "cwe: CWE-862\n", kv, 1)))
	}
	for in, want := range map[string]string{"pypi": "pip", "crates.io": "rust", "cargo": "rust", "golang": "go", "packagist": "composer", "": "other"} {
		dr := with("package_ecosystem: " + in + "\n")
		if req := BuildRequest(dr, "", ""); dr.Problem != "" || req.Payload["vulnerabilities"].([]map[string]any)[0]["package"].(map[string]string)["ecosystem"] != want {
			t.Errorf("%q: %q %v", in, dr.Problem, req.Payload["vulnerabilities"])
		}
	}
	if dr := with("package_ecosystem: conda\n"); dr.Sendable() || !strings.Contains(dr.Problem, "conda") {
		t.Fatalf("unknown ecosystem: %q", dr.Problem)
	}
	dr := with("cwe: \"CWE-22, cwe-23; CWE-22\"\nseverity_note: x\n")
	if got := BuildRequest(dr, "", "").Payload["cwe_ids"]; strings.Join(got.([]string), ",") != "CWE-22,CWE-23" {
		t.Fatalf("cwe_ids %v", got)
	}
	dr = parseDraft("x", "x", []byte(strings.Replace(pvrDraft, "severity: high", "severity: moderate", 1)))
	if BuildRequest(dr, "", "").Payload["severity"] != "medium" {
		t.Fatal("moderate is not medium")
	}
	vec := "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:N"
	dr = with("cwe: CWE-862\ncvss_vector: " + vec + "\n")
	if p := BuildRequest(dr, "", "").Payload; dr.Problem != "" || p["cvss_vector_string"] != vec || p["severity"] != nil {
		t.Fatalf("cvss vector: %q %v", dr.Problem, p)
	}
	if dr := with("cwe: CWE-862\ncvss_vector: CVSS:3.1/AV:N\n"); dr.Sendable() || !strings.Contains(dr.Problem, "cvss_vector") {
		t.Fatalf("bad vector: %q", dr.Problem)
	}
	long := strings.Repeat("t", MaxSummary+1)
	if dr := parseDraft("x", "x", []byte(strings.Replace(pvrDraft, `"Widget: handler skips the auth check"`, long, 1))); dr.Sendable() || !strings.Contains(dr.Problem, "1024") {
		t.Fatalf("long summary: %q", dr.Problem)
	}
	diff := "--- a/x\n+++ b/x\n+added line\n```inner```"
	fb := strings.NewReplacer("REPORT-BODY", "EMAIL-BODY", "The handler skips the auth check.", diff).Replace(pvrDraft)
	dr = parseDraft("x", "x", []byte(fb))
	desc := BuildRequest(dr, "", "").Payload["description"].(string)
	if !strings.HasPrefix(desc, "````text\n") || !strings.HasSuffix(desc, "\n````") || !strings.Contains(desc, "+added line") {
		t.Fatalf("fallback body not fenced:\n%s", desc)
	}
}

// Cards and replies go out only under a sends_notifications grant, as every
// engine alert does; without one the card is `outbound show`.
func TestCardsNeedTheNotificationGrant(t *testing.T) {
	cfg, n, _, d := setup(t, "")
	delete(cfg.Grants, "notify")
	if _, carded, err := Tick(context.Background(), cfg, d); err != nil || carded != 1 || len(n.msgs) != 0 {
		t.Fatalf("without a grant: carded %d, %d messages, %v", carded, len(n.msgs), err)
	}
	cfg2, n2, _, d2 := setup(t, "")
	if _, _, err := Tick(context.Background(), cfg2, d2); err != nil || len(n2.cards()) != 1 {
		t.Fatal("with the grant the card goes out")
	}
	if got := config.DailyUsed(cfg2.WorkspaceDir, "notify", now0); got != 1 {
		t.Fatalf("the card did not charge the grant: %d", got)
	}
}

// A Decline tap never carries the Send token, so a Decline tap (or its data
// replayed on a fake "Send" button) cannot approve; and a tap on an earlier
// card of the same bytes (withdrawn, then staged again) is out of date.
func TestDeclineTapIsNeverASend(t *testing.T) {
	ctx := context.Background()
	cfg, _, s, d := setup(t, "")
	if _, err := Card(ctx, cfg, d); err != nil {
		t.Fatal(err)
	}
	r := mustRecord(t, cfg, id)
	decline := tokenOf(t, d, r, "reject")
	if decline == tokenOf(t, d, r, "approve") {
		t.Fatal("both buttons carry one token")
	}
	if _, err := DecideToken(cfg, sig(t, d), hist(d), decline, "approve", "operator", now0); err == nil {
		t.Fatal("a Decline token approved")
	}
	old := tokenOf(t, d, r, "approve")
	writeDraft(t, cfg.WorkspaceDir, id, strings.Replace(pvrDraft, "status: pending-operator-send", "status: hold", 1))
	if _, err := Card(ctx, cfg, d); err != nil {
		t.Fatal(err)
	}
	writeDraft(t, cfg.WorkspaceDir, id, pvrDraft)
	if _, err := Card(ctx, cfg, d); err != nil {
		t.Fatal(err)
	}
	if _, err := DecideToken(cfg, sig(t, d), hist(d), old, "approve", "operator", now0); err == nil || !strings.Contains(err.Error(), "out of date") {
		t.Fatalf("a tap on the withdrawn card applied to the new one: %v", err)
	}
	if _, _, err := Tick(ctx, cfg, d); err != nil || len(s.calls) != 0 {
		t.Fatalf("sent %d", len(s.calls))
	}
}

// An approve tap applies once per card: a run that puts the record back to
// pending on the same card (same nonce) gets the old tap refused, from the
// card tag in the record's history, and a fresh card follows.
func TestApproveTapIsOncePerCard(t *testing.T) {
	ctx := context.Background()
	cfg, n, s, d := setup(t, "")
	if _, err := Card(ctx, cfg, d); err != nil {
		t.Fatal(err)
	}
	carded := mustRecord(t, cfg, id)
	tok := tokenOf(t, d, carded, "approve")
	got, err := DecideToken(cfg, sig(t, d), hist(d), tok, "approve", "operator", now0)
	if err != nil {
		t.Fatal(err)
	}
	if sent, _, _ := Tick(ctx, cfg, d); sent != 1 {
		t.Fatal("first send")
	}
	// What git history now holds: the decision with its card tag.
	d.Sync.(*fakeSync).used = map[string]bool{got.Decision.Card: true}
	writeDraft(t, cfg.WorkspaceDir, id, pvrDraft)
	if err := Save(cfg.WorkspaceDir, carded, now0); err != nil {
		t.Fatal(err)
	}
	if _, err := DecideToken(cfg, sig(t, d), hist(d), tok, "approve", "operator", now0); err == nil || !strings.Contains(err.Error(), "already approved once") {
		t.Fatalf("the replayed tap: %v", err)
	}
	if _, _, err := Tick(ctx, cfg, d); err != nil || len(s.calls) != 1 {
		t.Fatalf("replay sent again: %d (%v)", len(s.calls), err)
	}
	if r := mustRecord(t, cfg, id); r.CardNonce == carded.CardNonce || len(n.cards()) != 2 {
		t.Fatalf("no fresh card after a refused replay: %d cards", len(n.cards()))
	}
}

// Send, then Decline on the same card before the dispatcher ran: the
// decline wins and nothing is sent.
func TestDeclineAfterSendBeforeDispatch(t *testing.T) {
	ctx := context.Background()
	cfg, _, s, d := setup(t, "")
	if _, err := Card(ctx, cfg, d); err != nil {
		t.Fatal(err)
	}
	r := mustRecord(t, cfg, id)
	if _, err := DecideToken(cfg, sig(t, d), hist(d), tokenOf(t, d, r, "approve"), "approve", "operator", now0); err != nil {
		t.Fatal(err)
	}
	if _, err := DecideToken(cfg, sig(t, d), hist(d), tokenOf(t, d, r, "reject"), "reject", "operator", now0); err != nil {
		t.Fatalf("decline after send: %v", err)
	}
	if _, _, err := Tick(ctx, cfg, d); err != nil || len(s.calls) != 0 || mustRecord(t, cfg, id).State != StateDeclined {
		t.Fatalf("sent %d, state %s", len(s.calls), mustRecord(t, cfg, id).State)
	}
}

// A declined draft that a skill stages again keeps its decline: its card has
// no buttons, and only --retry moves it on.
func TestRestagedDeclineHasNoButtons(t *testing.T) {
	ctx := context.Background()
	cfg, n, s, d := setup(t, "")
	if _, err := Card(ctx, cfg, d); err != nil {
		t.Fatal(err)
	}
	if _, err := DecideToken(cfg, sig(t, d), hist(d), tokenOf(t, d, mustRecord(t, cfg, id), "reject"), "reject", "operator", now0); err != nil {
		t.Fatal(err)
	}
	writeDraft(t, cfg.WorkspaceDir, id, strings.Replace(pvrDraft, "skips the auth check.", "skips it, staged again.", 1))
	for range 3 {
		if _, _, err := Tick(ctx, cfg, d); err != nil {
			t.Fatal(err)
		}
	}
	r := mustRecord(t, cfg, id)
	for _, c := range n.cards()[1:] {
		if c.Approval.Token != "" {
			t.Fatalf("a re-staged decline got buttons: %+v", c.Approval)
		}
	}
	if r.State != StateDeclined || r.PreviousState != StateDeclined || len(s.calls) != 0 {
		t.Fatalf("re-staged decline: %+v", r)
	}
	if _, err := cliApprove(t, cfg, d, id, true); err != nil {
		t.Fatal(err)
	}
	writeDraft(t, cfg.WorkspaceDir, id, strings.Replace(pvrDraft, "skips the auth check.", "edited after the retry approval.", 1))
	_, _ = Dispatch(ctx, cfg, d, "")
	if r := mustRecord(t, cfg, id); r.State != StateDeclined {
		t.Fatalf("an edit after a retry approval of a decline marked it %s", r.State)
	}
}

// A claim push that reports an error but landed on origin: after the
// re-pull, origin holds this very claim, so the send goes out (once), and
// is not left at sending with no word.
func TestAmbiguousClaimIsOwned(t *testing.T) {
	ctx := context.Background()
	cfg, _, s, d := setup(t, "")
	if _, err := cliApprove(t, cfg, d, id, false); err != nil {
		t.Fatal(err)
	}
	as := &landedSync{ws: cfg.WorkspaceDir}
	d.Sync = as
	if n, _ := Dispatch(ctx, cfg, d, ""); n != 1 || len(s.calls) != 1 || mustRecord(t, cfg, id).State != StateSent {
		t.Fatalf("ambiguous claim: sent %d, state %s", n, mustRecord(t, cfg, id).State)
	}
}

// landedSync reports every claim push as failed, but the claim landed: the
// next pull brings it back.
type landedSync struct {
	ws      string
	claimed []byte
}

func (l *landedSync) Pull() error {
	if l.claimed != nil {
		return os.WriteFile(filepath.Join(l.ws, filepath.FromSlash(recordRel(id))), l.claimed, 0o644)
	}
	return nil
}

func (l *landedSync) Claim(paths []string, _ string) error {
	l.claimed, _ = os.ReadFile(filepath.Join(l.ws, filepath.FromSlash(paths[0])))
	return errors.New("push: connection reset")
}

func (l *landedSync) Publish([]string, string) error          { return nil }
func (l *landedSync) Used(string, string) (bool, error)       { return false, nil }
func (l *landedSync) ClaimsSince(time.Time) ([]string, error) { return nil, nil }

// The daily cap counts the claim commits git history shows, so a run that
// strips the claims from the records does not reset it.
func TestCapCountsClaimHistory(t *testing.T) {
	cfg, _, s, d := setup(t, "max_daily_actions = 2\n")
	d.Sync.(*fakeSync).claimLog = []string{"aeon: outbound claim a grant disclose", "aeon: outbound claim b grant disclose", "aeon: outbound claim c grant other"}
	if _, err := cliApprove(t, cfg, d, id, false); err != nil {
		t.Fatal(err)
	}
	_, _ = Dispatch(context.Background(), cfg, d, "")
	if r := mustRecord(t, cfg, id); len(s.calls) != 0 || !strings.Contains(r.Held, "daily cap of 2") {
		t.Fatalf("history claims not counted: %d sends, held %q", len(s.calls), r.Held)
	}
}

// Zero-width and bidi characters in the body are named in bold on the card:
// the operator may not see them, but they are sent.
func TestCardFlagsHiddenCharacters(t *testing.T) {
	for body, want := range map[string]string{
		"plain text\nwith lines\tand tabs": "",
		"click here​ now":                  "U+200B",
		"evil ‮cod.exe":                    "U+202E",
	} {
		dr := parseDraft("x", "x", []byte(strings.Replace(pvrDraft, "The handler skips the auth check.", body, 1)))
		card := CardText(&Record{ID: "x", Hash: dr.Hash, State: StatePending}, dr)
		flagged := strings.Contains(card, "do not show or reorder")
		if flagged != (want != "") || (want != "" && !strings.Contains(card, want)) {
			t.Errorf("%q: flagged %v\n%s", body, flagged, card)
		}
	}
}

// "No card yet" says why: outbound off, an unrouted or blocked draft, one
// that does not await a send, or the owner not there yet.
func TestNoCardReason(t *testing.T) {
	cfg, _, _, _ := setup(t, "")
	writeDraft(t, cfg.WorkspaceDir, "nochan", strings.Replace(pvrDraft, "channel: pvr\n", "", 1))
	writeDraft(t, cfg.WorkspaceDir, "nobody", strings.Replace(pvrDraft, "REPORT-BODY", "OTHER", -1))
	writeDraft(t, cfg.WorkspaceDir, "held", strings.Replace(pvrDraft, "status: pending-operator-send", "status: hold", 1))
	for ref, want := range map[string]string{"nochan": "per the draft's intake", "nobody": "cannot be sent as written", "held": "status hold", id: "cards it on its next tick", "gone": "no such draft"} {
		if got := NoCardReason(cfg, ref); !strings.Contains(got, want) {
			t.Errorf("%s: %q", ref, got)
		}
	}
	cfg.Security.Outbound = "off"
	if got := NoCardReason(cfg, id); !strings.Contains(got, `outbound is "off"`) {
		t.Errorf("off: %q", got)
	}
}

// A draft with no record but a send claim in git history (a run deleted the
// record after the send and put the draft back) is carded as re-staged after
// a send: no buttons, and only --retry sends it.
func TestDeletedRecordIsNotACleanSlate(t *testing.T) {
	ctx := context.Background()
	cfg, n, s, d := setup(t, "")
	d.Sync.(*fakeSync).claimLog = []string{"aeon: outbound claim " + id + " grant disclose"}
	if _, _, err := Tick(ctx, cfg, d); err != nil {
		t.Fatal(err)
	}
	r := mustRecord(t, cfg, id)
	if r.State != StateSent || len(n.cards()) != 1 || n.cards()[0].Approval.Token != "" || !strings.Contains(n.cards()[0].Body, "Previous send may have landed") {
		t.Fatalf("deleted record re-carded live: %+v", r)
	}
	if _, err := cliApprove(t, cfg, d, id, false); err == nil || !strings.Contains(err.Error(), "--retry") {
		t.Fatalf("approve without --retry: %v", err)
	}
	if _, err := cliApprove(t, cfg, d, id, true); err != nil {
		t.Fatal(err)
	}
	if sent, _, _ := Tick(ctx, cfg, d); sent != 1 || len(s.calls) != 1 {
		t.Fatalf("--retry sent %d", sent)
	}
}
