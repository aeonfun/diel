package outbound

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A terminal approval must name the carded version and that version must
// still be on disk: no version, a wrong one, or an edited draft whose new
// version has no card yet is refused with the current card, never approved.
func TestTerminalApprovalNeedsCardedVersion(t *testing.T) {
	cfg, n, s, d := setup(t, "")
	ctx := context.Background()
	if _, err := DecideID(cfg, sig(t, d), id, "approve", "operator", "", false, now0); err == nil || !strings.Contains(err.Error(), "--version") {
		t.Fatalf("approve without --version: %v", err)
	}
	if _, err := DecideID(cfg, sig(t, d), id, "approve", "operator", "0123abcd", false, now0); err == nil || !strings.Contains(err.Error(), "no card yet") {
		t.Fatalf("approve before any card: %v", err)
	}
	if _, _, err := Tick(ctx, cfg, d); err != nil {
		t.Fatal(err)
	}
	v1 := mustRecord(t, cfg, id).Hash
	var verr *VersionError
	if _, err := DecideID(cfg, sig(t, d), id, "approve", "operator", "0123abcd", false, now0); !errors.As(err, &verr) || verr.Rec == nil || verr.Draft == nil {
		t.Fatalf("wrong version: %v", err)
	}
	// v2 on disk, carded v1: approving v2 (what the operator may read on
	// disk) is refused until v2 has its own card.
	writeDraft(t, cfg.WorkspaceDir, id, strings.Replace(pvrDraft, "skips the auth check.", "skips the auth check, v2.", 1))
	dr, _ := ReadDraft(cfg.WorkspaceDir, id)
	if _, err := DecideID(cfg, sig(t, d), id, "approve", "operator", short(dr.Hash), false, now0); !errors.As(err, &verr) || !strings.Contains(err.Error(), "changed since its card") {
		t.Fatalf("approve of uncarded v2: %v", err)
	}
	if _, err := DecideID(cfg, sig(t, d), id, "approve", "operator", short(v1), false, now0); !errors.As(err, &verr) {
		t.Fatalf("approve of carded v1 after an edit: %v", err)
	}
	if r := mustRecord(t, cfg, id); r.State != StatePending || r.Decision != nil {
		t.Fatalf("a refused approval changed the record: %+v", r)
	}
	if _, _, err := Tick(ctx, cfg, d); err != nil {
		t.Fatal(err)
	}
	if len(n.cards()) != 2 || mustRecord(t, cfg, id).Hash != dr.Hash {
		t.Fatalf("v2 not carded: %d cards", len(n.cards()))
	}
	if _, err := DecideID(cfg, sig(t, d), id, "approve", "operator", short(dr.Hash), false, now0); err != nil {
		t.Fatal(err)
	}
	if sent, _, _ := Tick(ctx, cfg, d); sent != 1 || len(s.calls) != 1 || !strings.Contains(s.calls[0].Payload["description"].(string), "v2") {
		t.Fatalf("v2 send: %d %+v", sent, s.calls)
	}
}

// failed, sent and declined stick. A failed send whose draft is then edited
// gets a card without buttons that says the earlier send may have landed;
// neither a tap nor a plain approval sends it, only --retry on that version.
func TestFailedSendIsSticky(t *testing.T) {
	cfg, n, s, d := setup(t, "")
	ctx := context.Background()
	s.err = errors.New("HTTP 502")
	if _, err := cliApprove(t, cfg, d, id, false); err != nil {
		t.Fatal(err)
	}
	_, _, _ = Tick(ctx, cfg, d)
	old := mustRecord(t, cfg, id)
	if old.State != StateFailed || len(s.calls) != 1 {
		t.Fatalf("first send: %s, %d calls", old.State, len(s.calls))
	}
	s.err = nil
	writeDraft(t, cfg.WorkspaceDir, id, strings.Replace(pvrDraft, "skips the auth check.", "skips the auth check (edited).", 1))
	for range 2 {
		_, _, _ = Tick(ctx, cfg, d)
	}
	r := mustRecord(t, cfg, id)
	if r.State != StateFailed || !strings.Contains(r.Previous, "HTTP 502") || r.CardedAt.IsZero() {
		t.Fatalf("after an edit: %+v", r)
	}
	last := n.cards()[len(n.cards())-1]
	if last.Approval.Token != "" || !last.Approval.Retry || !strings.Contains(last.Body, "Previous send may have landed") || !strings.Contains(last.Body, "--retry") {
		t.Fatalf("re-stage card: %+v\n%s", last.Approval, last.Body)
	}
	if _, err := DecideToken(cfg, sig(t, d), hist(d), tokenOf(t, d, old, "approve"), "approve", "operator", now0); err == nil {
		t.Fatal("a tap on the old card applied")
	}
	if _, err := DecideToken(cfg, sig(t, d), hist(d), tokenOf(t, d, r, "approve"), "approve", "operator", now0); err == nil {
		t.Fatal("a tap on a buttonless re-stage card applied")
	}
	if _, err := DecideID(cfg, sig(t, d), id, "approve", "operator", short(r.Hash), false, now0); err == nil || !strings.Contains(err.Error(), "--retry") {
		t.Fatalf("approve without --retry: %v", err)
	}
	_, _, _ = Tick(ctx, cfg, d)
	if len(s.calls) != 1 {
		t.Fatalf("a failed send went out again without --retry: %d", len(s.calls))
	}
	if _, err := DecideID(cfg, sig(t, d), id, "approve", "operator", short(r.Hash), true, now0); err != nil {
		t.Fatal(err)
	}
	if sent, _, _ := Tick(ctx, cfg, d); sent != 1 || len(s.calls) != 2 {
		t.Fatalf("--retry: sent %d, calls %d", sent, len(s.calls))
	}

	// A sent draft that a skill stages again stays sent until --retry.
	writeDraft(t, cfg.WorkspaceDir, id, strings.Replace(pvrDraft, "skips the auth check.", "skips it once more.", 1))
	_, _, _ = Tick(ctx, cfg, d)
	if r := mustRecord(t, cfg, id); r.State != StateSent || !strings.Contains(r.Previous, "GHSA-aaaa-bbbb-cccc") {
		t.Fatalf("re-staged sent draft: %+v", r)
	}
}

// A failed pull sends nothing (the owner may be behind a decline), but the
// cards still go out.
func TestPullFailureSendsNothing(t *testing.T) {
	cfg, n, s, d := setup(t, "")
	ctx := context.Background()
	if _, err := cliApprove(t, cfg, d, id, false); err != nil {
		t.Fatal(err)
	}
	writeDraft(t, cfg.WorkspaceDir, "second", strings.Replace(pvrDraft, "skips the auth check.", "second one.", 1))
	d.Sync.(*fakeSync).pullErr = errors.New("network down")
	sent, carded, err := Tick(ctx, cfg, d)
	if err == nil || sent != 0 || len(s.calls) != 0 || d.Sync.(*fakeSync).claims != 0 {
		t.Fatalf("pull failure: sent %d, err %v, %d calls", sent, err, len(s.calls))
	}
	if carded != 1 || len(n.cards()) != 2 {
		t.Fatalf("cards with a failed pull: %d", carded)
	}
	d.Sync = nil
	if sent, _, err := Tick(ctx, cfg, d); sent != 0 || err == nil {
		t.Fatalf("no sync must send nothing: %d %v", sent, err)
	}
}

// A refused claim is undone and nothing is sent.
func TestRefusedClaimSendsNothing(t *testing.T) {
	cfg, _, s, d := setup(t, "")
	if _, err := cliApprove(t, cfg, d, id, false); err != nil {
		t.Fatal(err)
	}
	fs := d.Sync.(*fakeSync)
	fs.claimErr = errors.New("rejected: non-fast-forward")
	if n, _ := Dispatch(context.Background(), cfg, d, ""); n != 0 || len(s.calls) != 0 {
		t.Fatal("sent without a claim")
	}
	r := mustRecord(t, cfg, id)
	if r.State != StateApproved || r.Attempts != 0 || !strings.Contains(r.Held, "could not claim") || fs.claims != maxClaimAttempts {
		t.Fatalf("after refused claims: %+v (%d claims)", r, fs.claims)
	}
	if got := claimsToday(t, cfg, d); got != 0 {
		t.Fatalf("a refused claim counted %d daily actions", got)
	}
}

// The PVR POST never follows a redirect: the credential and report would go
// wherever Location points. A 3xx is a failure.
func TestHTTPSenderRefusesRedirects(t *testing.T) {
	var evil int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { evil++ }))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/repos/evil/other/security-advisories/reports", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	old := githubAPI
	githubAPI = srv.URL
	defer func() { githubAPI = old }()
	d := parseDraft(id, DraftDir+"/"+id+".md", []byte(pvrDraft))
	_, err := HTTPSender{}.Send(context.Background(), BuildRequest(d, "", ""), "ghp-secret")
	if err == nil || !strings.Contains(err.Error(), "redirect") || evil != 0 {
		t.Fatalf("redirect: err %v, followed %d times", err, evil)
	}
}

// An email recipient must be one plain address, shown on the card; a grant's
// recipients list, when set, must cover it.
func TestEmailRecipient(t *testing.T) {
	email := strings.NewReplacer("channel: pvr", "channel: email\ncontact_email: sec@acme.dev\nemail_subject: \"Widget auth\"",
		"REPORT-BODY", "EMAIL-BODY").Replace(pvrDraft)
	for _, bad := range []string{
		"a@acme.dev, b@acme.dev", "Security <sec@acme.dev>", `"sec@acme.dev\r\nBcc: x@evil.com"`, "sec@acme.dev;x@evil.com", "sec at acme.dev",
	} {
		d := parseDraft("x", "x", []byte(strings.Replace(email, "contact_email: sec@acme.dev", "contact_email: "+bad, 1)))
		if d.Sendable() {
			t.Fatalf("recipient %q accepted", bad)
		}
	}
	cfg, n, s, d := setup(t, "recipients = [\"@acme.dev\"]\n")
	env := map[string]string{"RESEND_API_KEY": "re-key-value", "RESEND_FROM": "Aeon <s@aeon.dev>", KeyEnv: testKey}
	d.Getenv = func(k string) string { return env[k] }
	writeDraft(t, cfg.WorkspaceDir, id, email)
	if _, err := cliApprove(t, cfg, d, id, false); err != nil {
		t.Fatal(err)
	}
	if c := n.cards()[0]; !strings.Contains(c.Body, "To: `sec@acme.dev`") || !strings.Contains(c.Body, "Subject: `Widget auth`") || strings.Contains(c.Body, "Check the recipient") {
		t.Fatalf("card does not show recipient and subject:\n%s", c.Body)
	}
	if sent, _, _ := Tick(context.Background(), cfg, d); sent != 1 || len(s.calls) != 1 {
		t.Fatalf("allowed recipient: sent %d", sent)
	}

	cfg2, _, s2, d2 := setup(t, "recipients = [\"psirt@acme.dev\"]\n")
	d2.Getenv = d.Getenv
	writeDraft(t, cfg2.WorkspaceDir, id, email)
	if _, err := cliApprove(t, cfg2, d2, id, false); err != nil {
		t.Fatal(err)
	}
	_, _ = Dispatch(context.Background(), cfg2, d2, "")
	if r := mustRecord(t, cfg2, id); len(s2.calls) != 0 || !strings.Contains(r.Held, "recipients") {
		t.Fatalf("unlisted recipient: %d sends, held %q", len(s2.calls), r.Held)
	}
}

// The card carries the full text that would be sent, not an excerpt.
func TestCardCarriesFullText(t *testing.T) {
	cfg, n, _, d := setup(t, "")
	long := strings.Repeat("A long finding paragraph. ", 200) + "THE LAST LINE"
	writeDraft(t, cfg.WorkspaceDir, id, strings.Replace(pvrDraft, "The handler skips the auth check.", long, 1))
	if _, _, err := Tick(context.Background(), cfg, d); err != nil {
		t.Fatal(err)
	}
	c := n.cards()[0]
	if !strings.Contains(c.Body, long) || !strings.Contains(c.Body, "Full text that would be sent") || !strings.Contains(c.Body, "--version "+short(mustRecord(t, cfg, id).Hash)) {
		t.Fatalf("card body is not the full text (%d bytes)", len(c.Body))
	}
}
