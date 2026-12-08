package outbound

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
)

const pvrDraft = `---
repo: acme/widget
severity: high
confidence: high
fingerprint: acme/widget|authz|src/a.go|handle|missing-check
channel: pvr
title: "Widget: handler skips the auth check"
status: pending-operator-send
auto_send: false
cwe: CWE-862
detected_at: 2026-10-09
---

Operator note: never sent.

<!-- REPORT-BODY-START -->
The handler skips the auth check.
<!-- REPORT-BODY-END -->
`

type fakeNotify struct{ msgs []channels.Message }

func (f *fakeNotify) Send(_ context.Context, m channels.Message) channels.Result {
	f.msgs = append(f.msgs, m)
	return channels.Result{Status: channels.StatusDelivered}
}

func (f *fakeNotify) cards() []channels.Message {
	var out []channels.Message
	for _, m := range f.msgs {
		if m.Approval != nil {
			out = append(out, m)
		}
	}
	return out
}

type fakeSender struct {
	calls []Request
	err   error
}

func (f *fakeSender) Send(_ context.Context, req Request, cred string) (string, error) {
	f.calls = append(f.calls, req)
	if cred == "" {
		return "", errors.New("no credential")
	}
	if f.err != nil {
		return "", f.err
	}
	return "GHSA-aaaa-bbbb-cccc", nil
}

var now0 = time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)

// fakeSync is origin for a test: every pull and claim succeeds unless set
// to fail.
type fakeSync struct {
	pullErr, claimErr        error
	pulls, claims, publishes int
	used                     map[string]bool // tags git history shows
	claimLog                 []string        // claim commit subjects today
}

func (f *fakeSync) Pull() error { f.pulls++; return f.pullErr }

func (f *fakeSync) Claim([]string, string) error { f.claims++; return f.claimErr }

func (f *fakeSync) Publish([]string, string) error { f.publishes++; return nil }

func (f *fakeSync) Used(_, tag string) (bool, error) { return f.used[tag], nil }

func (f *fakeSync) ClaimsSince(time.Time) ([]string, error) { return f.claimLog, nil }

// testKey is the signing key every test workspace's dispatcher holds.
const testKey = "test-outbound-key-0123456789abcdef0123"

// sig is the signer d's environment holds.
func sig(t *testing.T, d Deps) *Signer {
	t.Helper()
	s, err := NewSigner(d.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// tokenOf is what r's card button for verdict carries.
func tokenOf(t *testing.T, d Deps, r *Record, verdict string) string {
	t.Helper()
	return sig(t, d).CardToken(r.ID, r.Hash, r.CardNonce, verdict)
}

// hist is the record history d's sync reads.
func hist(d Deps) func(id, tag string) (bool, error) {
	if d.Sync == nil {
		return func(string, string) (bool, error) { return false, nil }
	}
	return d.Sync.Used
}

// cliApprove is `aeon outbound approve <id> --version <carded>`: the
// draft is carded first (as the owner's tick would), then approved by the
// version its card shows.
func cliApprove(t *testing.T, cfg *config.File, d Deps, ref string, retry bool) (*Record, error) {
	t.Helper()
	if _, err := Card(context.Background(), cfg, d); err != nil {
		t.Fatal(err)
	}
	version := "00000000"
	if r, _ := Load(cfg.WorkspaceDir, ref); r != nil {
		version = short(r.Hash)
	}
	return DecideID(cfg, sig(t, d), ref, "approve", "operator", version, retry, now0)
}

// setup is an approve-mode workspace owned by this (local, sandboxed macOS)
// executor with one staged PVR draft, a grant covering its repo, and the
// signing key.
func setup(t *testing.T, extra string) (*config.File, *fakeNotify, *fakeSender, Deps) {
	t.Helper()
	t.Setenv("GITHUB_ACTIONS", "")
	ws := t.TempDir()
	toml := "version = 1\n[security]\noutbound = \"approve\"\n[scheduler]\nowner = \"local\"\n[sandbox]\nmode = \"macos\"\n" +
		"[channels.telegram]\nenabled = true\n[grants.notify]\ncapabilities = [\"sends_notifications\"]\n" +
		"[grants.disclose]\ncapabilities = [\"outbound_send\"]\ntargets = [\"acme/widget\"]\n" + extra
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(ws, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	writeDraft(t, ws, "acme-widget-2026-10-09-auth", pvrDraft)
	n, s := &fakeNotify{}, &fakeSender{}
	env := map[string]string{"GH_GLOBAL": "ghp-test-pat-value", KeyEnv: testKey}
	d := Deps{Notify: n, Sender: s, Sync: &fakeSync{}, Now: func() time.Time { return now0 }, Getenv: func(k string) string { return env[k] }, GOOS: "darwin"}
	return cfg, n, s, d
}

func writeDraft(t *testing.T, ws, id, body string) {
	t.Helper()
	dir := filepath.Join(ws, filepath.FromSlash(DraftDir))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustRecord(t *testing.T, cfg *config.File, id string) *Record {
	t.Helper()
	r, err := Load(cfg.WorkspaceDir, id)
	if err != nil || r == nil {
		t.Fatalf("record %s: %v %v", id, r, err)
	}
	return r
}

const id = "acme-widget-2026-10-09-auth"

// One card per draft version: a second tick, and a tick on an executor that
// does not own the schedule, send nothing more.
func TestCardIsIdempotent(t *testing.T) {
	cfg, n, s, d := setup(t, "")
	for range 3 {
		if _, _, err := Tick(context.Background(), cfg, d); err != nil {
			t.Fatal(err)
		}
	}
	cards := n.cards()
	if len(cards) != 1 {
		t.Fatalf("cards = %d, want 1", len(cards))
	}
	rec := mustRecord(t, cfg, id)
	if rec.State != StatePending || rec.CardedAt.IsZero() {
		t.Fatalf("record after card: %+v", rec)
	}
	c := cards[0]
	if c.Approval.Token != tokenOf(t, d, rec, "approve") || c.Approval.Draft != id || !strings.Contains(c.Body, "acme/widget") ||
		!strings.Contains(c.Body, "private vulnerability report") || !strings.Contains(c.Body, "Severity `high`") {
		t.Fatalf("card: %+v\n%s", c.Approval, c.Body)
	}
	if strings.Contains(c.Body, "Operator note") {
		t.Fatal("card shows operator-only text outside the body markers")
	}
	if len(s.calls) != 0 {
		t.Fatal("carding sent something")
	}

	// A fresh pending record on another executor's checkout: the owner is
	// Actions, so this local tick cards nothing.
	if err := os.Remove(filepath.Join(cfg.WorkspaceDir, filepath.FromSlash(recordRel(id)))); err != nil {
		t.Fatal(err)
	}
	cfg.Scheduler.Owner = "actions"
	if _, carded, _ := Tick(context.Background(), cfg, d); carded != 0 || len(n.cards()) != 1 {
		t.Fatalf("a non-owner carded: %d", carded)
	}
}

// A tap is applied once: the second tap and every later dispatch find the
// record decided and send nothing again.
func TestTapAppliedExactlyOnce(t *testing.T) {
	cfg, n, s, d := setup(t, "")
	ctx := context.Background()
	if _, _, err := Tick(ctx, cfg, d); err != nil {
		t.Fatal(err)
	}
	tok := tokenOf(t, d, mustRecord(t, cfg, id), "approve")
	if _, err := DecideToken(cfg, sig(t, d), hist(d), tok, "approve", "operator", now0); err != nil {
		t.Fatal(err)
	}
	if _, err := DecideToken(cfg, sig(t, d), hist(d), tok, "approve", "operator", now0); err == nil || !strings.Contains(err.Error(), "already approved") {
		t.Fatalf("second tap: %v", err)
	}
	for range 3 {
		if _, _, err := Tick(ctx, cfg, d); err != nil {
			t.Fatal(err)
		}
	}
	if len(s.calls) != 1 {
		t.Fatalf("sends = %d, want exactly 1", len(s.calls))
	}
	rec := mustRecord(t, cfg, id)
	if rec.State != StateSent || rec.Ref != "GHSA-aaaa-bbbb-cccc" || rec.Decision == nil || rec.Decision.Operator != "operator" || rec.Decision.Hash != rec.Hash {
		t.Fatalf("record: %+v", rec)
	}
	if _, err := DecideToken(cfg, sig(t, d), hist(d), tok, "approve", "operator", now0); err == nil {
		t.Fatal("a tap on a sent card was applied")
	}
	if got := claimsToday(t, cfg, d); got != 1 {
		t.Fatalf("signed send claims today = %d, want 1", got)
	}
	// Receipts: the pack's log and the draft itself.
	raw, err := os.ReadFile(filepath.Join(cfg.WorkspaceDir, filepath.FromSlash(PVRLog)))
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) != 1 || rows[0]["ghsa"] != "GHSA-aaaa-bbbb-cccc" || rows[0]["advisory_state"] != "triage" {
		t.Fatalf("pvr-log: %s %v", raw, err)
	}
	dr, err := ReadDraft(cfg.WorkspaceDir, id)
	if err != nil {
		t.Fatal(err)
	}
	if dr.Status != "submitted" || dr.fm["ghsa"] != "GHSA-aaaa-bbbb-cccc" || dr.fm["channel"] != "pvr" || dr.Awaiting() {
		t.Fatalf("draft after send: %+v", dr.fm)
	}
	if !strings.Contains(dr.Body, "skips the auth check") {
		t.Fatal("draft body changed")
	}
	var sentReply bool
	for _, m := range n.msgs {
		sentReply = sentReply || strings.Contains(m.Title, "sent: "+id)
	}
	if !sentReply {
		t.Fatal("no Telegram reply after the send")
	}
}

// A record left in sending (the process died mid-send) is never sent again
// on its own; a failed send needs an explicit --retry approval.
func TestSendingIsNeverRetriedAlone(t *testing.T) {
	cfg, _, s, d := setup(t, "")
	ctx := context.Background()
	if _, err := cliApprove(t, cfg, d, id, false); err != nil {
		t.Fatal(err)
	}
	rec := mustRecord(t, cfg, id)
	rec.State = StateSending
	if err := Save(cfg.WorkspaceDir, rec, now0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Tick(ctx, cfg, d); err != nil {
		t.Fatal(err)
	}
	if len(s.calls) != 0 {
		t.Fatal("a sending record was sent again")
	}
	if _, err := cliApprove(t, cfg, d, id, false); err == nil || !strings.Contains(err.Error(), "--retry") {
		t.Fatalf("re-approve without --retry: %v", err)
	}
	if _, err := cliApprove(t, cfg, d, id, true); err != nil {
		t.Fatal(err)
	}
	if n, _ := Dispatch(ctx, cfg, d, ""); n != 1 || len(s.calls) != 1 {
		t.Fatalf("retry sent %d (%d calls)", n, len(s.calls))
	}

	// A failed send is recorded failed and not retried by later ticks.
	cfg2, _, s2, d2 := setup(t, "")
	s2.err = errors.New("HTTP 502")
	if _, err := cliApprove(t, cfg2, d2, id, false); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		_, _, _ = Tick(ctx, cfg2, d2)
	}
	if len(s2.calls) != 1 || mustRecord(t, cfg2, id).State != StateFailed {
		t.Fatalf("failed send: %d calls, state %s", len(s2.calls), mustRecord(t, cfg2, id).State)
	}
}

// An edit to the draft after its card voids the card and any approval of
// it: the old buttons match nothing, a new card goes out, and the approved
// old version is never sent.
func TestChangedDraftIsRecardedNeverSentStale(t *testing.T) {
	cfg, n, s, d := setup(t, "")
	ctx := context.Background()
	if _, _, err := Tick(ctx, cfg, d); err != nil {
		t.Fatal(err)
	}
	old := mustRecord(t, cfg, id)
	writeDraft(t, cfg.WorkspaceDir, id, strings.Replace(pvrDraft, "skips the auth check.", "skips the auth check on every route.", 1))
	if _, err := DecideToken(cfg, sig(t, d), hist(d), tokenOf(t, d, old, "approve"), "approve", "operator", now0); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("tap on a card for an edited draft: %v", err)
	}
	if _, _, err := Tick(ctx, cfg, d); err != nil {
		t.Fatal(err)
	}
	cards := n.cards()
	cur := mustRecord(t, cfg, id)
	if len(cards) != 2 || tokenOf(t, d, cur, "approve") == tokenOf(t, d, old, "approve") || cards[1].Approval.Token != tokenOf(t, d, cur, "approve") || !strings.Contains(cards[1].Body, "every route") {
		t.Fatalf("re-card: %d cards, token %s -> %s", len(cards), tokenOf(t, d, old, "approve"), tokenOf(t, d, cur, "approve"))
	}
	if _, err := DecideToken(cfg, sig(t, d), hist(d), tokenOf(t, d, old, "approve"), "approve", "operator", now0); err == nil || !strings.Contains(err.Error(), "out of date") {
		t.Fatalf("old card applied after re-card: %v", err)
	}

	// Approved, then edited before the dispatcher ran: not sent, re-carded.
	if _, err := DecideToken(cfg, sig(t, d), hist(d), tokenOf(t, d, cur, "approve"), "approve", "operator", now0); err != nil {
		t.Fatal(err)
	}
	writeDraft(t, cfg.WorkspaceDir, id, strings.Replace(pvrDraft, "skips the auth check.", "skips it twice.", 1))
	if _, _, err := Tick(ctx, cfg, d); err != nil {
		t.Fatal(err)
	}
	if len(s.calls) != 0 {
		t.Fatal("the stale approved version was sent")
	}
	if r := mustRecord(t, cfg, id); r.State != StatePending || r.Decision != nil || len(n.cards()) != 3 {
		t.Fatalf("after an edit past approval: state %s, %d cards", r.State, len(n.cards()))
	}
}

// Without a grant covering the target, or past the daily cap, an approved
// draft is held, reported once, and nothing is sent.
func TestCapAndTargetRefusal(t *testing.T) {
	ctx := context.Background()
	cfg, n, s, d := setup(t, "")
	writeDraft(t, cfg.WorkspaceDir, "other-repo", strings.Replace(pvrDraft, "repo: acme/widget", "repo: someone/else", 1))
	if _, err := cliApprove(t, cfg, d, "other-repo", false); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		_, _ = Dispatch(ctx, cfg, d, "")
	}
	rec := mustRecord(t, cfg, "other-repo")
	if len(s.calls) != 0 || rec.State != StateApproved || !strings.Contains(rec.Held, "someone/else") {
		t.Fatalf("untargeted repo: %d sends, %+v", len(s.calls), rec)
	}
	held := 0
	for _, m := range n.msgs {
		if strings.Contains(m.Title, "held: other-repo") {
			held++
		}
	}
	if held != 1 {
		t.Fatalf("held reported %d times, want once", held)
	}

	// The default cap (no max_daily_actions) is DefaultDailyCap signed
	// claims; grant-usage.json, which a run could reset, is not consulted.
	spendCap(t, cfg, d, DefaultDailyCap)
	if err := os.Remove(filepath.Join(cfg.WorkspaceDir, filepath.FromSlash(config.GrantUsageFile))); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err := cliApprove(t, cfg, d, id, false); err != nil {
		t.Fatal(err)
	}
	_, _ = Dispatch(ctx, cfg, d, "")
	if r := mustRecord(t, cfg, id); len(s.calls) != 0 || !strings.Contains(r.Held, "daily cap of 3") {
		t.Fatalf("over the default cap: %d sends, held %q", len(s.calls), r.Held)
	}

	// An explicit max_daily_actions spent.
	cfg2, _, s2, d2 := setup(t, "max_daily_actions = 1\n")
	spendCap(t, cfg2, d2, 1)
	if _, err := cliApprove(t, cfg2, d2, id, false); err != nil {
		t.Fatal(err)
	}
	_, _ = Dispatch(ctx, cfg2, d2, "")
	if r := mustRecord(t, cfg2, id); len(s2.calls) != 0 || !strings.Contains(r.Held, "daily cap of 1") {
		t.Fatalf("spent grant: %d sends, held %q", len(s2.calls), r.Held)
	}

	// Claims a run forged (no valid signature) do not count.
	cfg3, _, s3, d3 := setup(t, "max_daily_actions = 1\n")
	forged := &Record{ID: "forged", State: StateSent, Claims: []Claim{{Grant: "disclose", At: now0, MAC: "00"}}}
	if err := Save(cfg3.WorkspaceDir, forged, now0); err != nil {
		t.Fatal(err)
	}
	if _, err := cliApprove(t, cfg3, d3, id, false); err != nil {
		t.Fatal(err)
	}
	if n, _ := Dispatch(ctx, cfg3, d3, ""); n != 1 || len(s3.calls) != 1 {
		t.Fatalf("a forged claim counted against the cap: sent %d", n)
	}
}

// spendCap leaves n signed send claims under the disclose grant today, as
// n earlier sends would have.
func spendCap(t *testing.T, cfg *config.File, d Deps, n int) {
	t.Helper()
	s := sig(t, d)
	for i := range n {
		r := &Record{ID: fmt.Sprintf("earlier-%d", i), State: StateSent}
		c := Claim{Hash: "h", Decision: "d", Tag: "t", Grant: "disclose", At: now0.Add(-time.Hour)}
		c.MAC = s.claimMAC(r.ID, c)
		r.Claims = []Claim{c}
		if err := Save(cfg.WorkspaceDir, r, now0); err != nil {
			t.Fatal(err)
		}
	}
}

// claimsToday counts the valid signed claims under the disclose grant.
func claimsToday(t *testing.T, cfg *config.File, d Deps) int {
	t.Helper()
	recs, err := List(cfg.WorkspaceDir)
	if err != nil {
		t.Fatal(err)
	}
	return sig(t, d).sentToday(recs, "disclose", now0)
}

// Only the schedule owner sends. A non-owner that holds the credential still
// only records the decision; dry run on the owner holds instead of sending.
func TestNonOwnerNeverSendsAndDryRun(t *testing.T) {
	ctx := context.Background()
	cfg, n, s, d := setup(t, "")
	cfg.Scheduler.Owner = "actions"
	rec, err := cliApprove(t, cfg, d, id, false)
	if err != nil || rec.State != StateApproved {
		t.Fatalf("decision on a non-owner: %+v %v", rec, err)
	}
	for range 2 {
		if sent, carded, err := Tick(ctx, cfg, d); err != nil || sent != 0 || carded != 0 {
			t.Fatalf("non-owner tick: sent %d carded %d %v", sent, carded, err)
		}
		if n, _ := Dispatch(ctx, cfg, d, id); n != 0 {
			t.Fatal("non-owner dispatch sent")
		}
	}
	if len(s.calls) != 0 || len(n.msgs) != 1 {
		t.Fatalf("a non-owner holding GH_GLOBAL sent %d requests, %d messages (want only the card)", len(s.calls), len(n.msgs))
	}
	// The same record on the owner sends once.
	cfg.Scheduler.Owner = "local"
	if sent, _, _ := Tick(ctx, cfg, d); sent != 1 || len(s.calls) != 1 {
		t.Fatalf("owner tick sent %d", sent)
	}

	cfg2, _, s2, d2 := setup(t, "")
	cfg2.Security.OutboundDryRun = true
	if _, err := cliApprove(t, cfg2, d2, id, false); err != nil {
		t.Fatal(err)
	}
	_, _ = Dispatch(ctx, cfg2, d2, "")
	if r := mustRecord(t, cfg2, id); len(s2.calls) != 0 || !strings.Contains(r.Held, "dry run") || r.State != StateApproved {
		t.Fatalf("dry run: %d sends, %+v", len(s2.calls), r)
	}
}

// Two machines decide on one draft before either push lands: the sync
// merges the records with MergeRecord. Identical approvals become one
// approval and one send; approve against reject resolves to the reject,
// whichever side is upstream, and says so.
func TestConcurrentDecisionsMerge(t *testing.T) {
	ctx := context.Background()
	cfg, _, s, d := setup(t, "")
	if _, _, err := Tick(ctx, cfg, d); err != nil {
		t.Fatal(err)
	}
	ws := cfg.WorkspaceDir
	rel := filepath.Join(ws, filepath.FromSlash(recordRel(id)))
	draftPath := filepath.Join(ws, filepath.FromSlash(DraftDir), id+".md")
	base, _ := os.ReadFile(rel)
	baseDraft, _ := os.ReadFile(draftPath)
	side := func(decision, via string) []byte {
		t.Helper()
		_ = os.WriteFile(rel, base, 0o644)
		_ = os.WriteFile(draftPath, baseDraft, 0o644)
		var err error
		if via == "telegram" {
			_, err = DecideToken(cfg, sig(t, d), hist(d), tokenOf(t, d, mustRecord(t, cfg, id), decision), decision, "tg:1", now0)
		} else {
			_, err = DecideID(cfg, sig(t, d), id, decision, "operator", short(mustRecord(t, cfg, id).Hash), false, now0.Add(time.Minute))
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(rel)
		return b
	}
	tgApprove, cliApprove := side("approve", "telegram"), side("approve", "cli")
	cliReject := side("reject", "cli")
	tgReject := side("reject", "telegram")

	merged, note, err := MergeRecord(tgApprove, cliApprove)
	if err != nil || note != "" {
		t.Fatalf("identical approvals: note %q err %v", note, err)
	}
	_ = os.WriteFile(draftPath, baseDraft, 0o644)
	_ = os.WriteFile(rel, merged, 0o644)
	for range 3 {
		_, _, _ = Tick(ctx, cfg, d)
	}
	if len(s.calls) != 1 || mustRecord(t, cfg, id).State != StateSent {
		t.Fatalf("identical approvals sent %d times", len(s.calls))
	}
	if got := claimsToday(t, cfg, d); got != 1 {
		t.Fatalf("signed send claims today = %d, want 1", got)
	}

	for _, pair := range [][2][]byte{{tgApprove, cliReject}, {tgReject, cliApprove}} {
		merged, note, err := MergeRecord(pair[0], pair[1])
		var r Record
		if err != nil || json.Unmarshal(merged, &r) != nil || r.State != StateDeclined || decisionOf(&r) != "reject" {
			t.Fatalf("approve vs reject kept %s (%v)", r.State, err)
		}
		if !strings.Contains(note, "declined") {
			t.Fatalf("approve vs reject raised no note: %q", note)
		}
	}

	// A send the owner already made stands, and the late decline is noted.
	sent, _ := os.ReadFile(rel)
	merged, note, _ = MergeRecord(sent, cliReject)
	var r Record
	_ = json.Unmarshal(merged, &r)
	if r.State != StateSent || !strings.Contains(note, "too late") {
		t.Fatalf("sent vs decline: %s %q", r.State, note)
	}
	if !IsRecordPath(recordRel(id)) || IsRecordPath(DraftDir+"/"+id+".md") || IsRecordPath(Dir+"/sub/x.json") {
		t.Fatal("IsRecordPath")
	}
}

// Decline marks the draft operator-declined and it is never carded again.
func TestRejectDeclines(t *testing.T) {
	cfg, n, s, d := setup(t, "")
	ctx := context.Background()
	_, _, _ = Tick(ctx, cfg, d)
	if _, err := DecideToken(cfg, sig(t, d), hist(d), tokenOf(t, d, mustRecord(t, cfg, id), "reject"), "reject", "operator", now0); err != nil {
		t.Fatal(err)
	}
	_, _, _ = Tick(ctx, cfg, d)
	dr, _ := ReadDraft(cfg.WorkspaceDir, id)
	if r := mustRecord(t, cfg, id); r.State != StateDeclined || dr.Status != DeclinedStatus || len(s.calls) != 0 || len(n.cards()) != 1 {
		t.Fatalf("decline: state %s, draft %s, %d sends, %d cards", r.State, dr.Status, len(s.calls), len(n.cards()))
	}
}

// Drafts the dispatcher cannot send are never carded: a portal route, a
// held status, a body with no markers. One that awaits a pvr or email send
// but cannot be sent as written (no body) gets a single notice, no buttons.
func TestUnsendableDraftsAreNotCarded(t *testing.T) {
	cfg, n, _, d := setup(t, "")
	ws := cfg.WorkspaceDir
	_ = os.Remove(filepath.Join(ws, filepath.FromSlash(DraftDir), id+".md"))
	writeDraft(t, ws, "portal", strings.Replace(pvrDraft, "channel: pvr", "channel: portal", 1))
	writeDraft(t, ws, "held", strings.Replace(pvrDraft, "status: pending-operator-send", "status: hold", 1))
	writeDraft(t, ws, "nobody", strings.Replace(pvrDraft, "REPORT-BODY", "OTHER", -1))
	writeDraft(t, ws, "human", strings.Replace(pvrDraft, "auto_send: false", "human_only: true", 1))
	writeDraft(t, ws, "public-issue", strings.Replace(pvrDraft, "channel: pvr", "channel: issue", 1))
	for range 2 {
		if _, _, err := Tick(context.Background(), cfg, d); err != nil {
			t.Fatal(err)
		}
	}
	if len(n.cards()) != 0 || len(n.msgs) != 1 || !strings.Contains(n.msgs[0].Body, "nobody") || !strings.Contains(n.msgs[0].Body, "no body between the body markers") {
		t.Fatalf("unsendable drafts: %d cards, %d messages", len(n.cards()), len(n.msgs))
	}
	if r := mustRecord(t, cfg, "nobody"); r.State != StateBlocked {
		t.Fatalf("nobody: %s", r.State)
	}
	if dr, _ := ReadDraft(ws, "public-issue"); dr.Channel != ChannelManual || dr.Sendable() {
		t.Fatalf("an issue draft is manual, got %q", dr.Channel)
	}
}

// A draft that awaits a send but names no channel is never guessed at: it
// gets one notice per version (no buttons), stays unsendable, and is carded
// once it names a channel.
func TestUnroutedDraftIsNoticedOnce(t *testing.T) {
	cfg, n, s, d := setup(t, "")
	ws := cfg.WorkspaceDir
	noChannel := strings.Replace(pvrDraft, "channel: pvr\n", "", 1)
	writeDraft(t, ws, id, noChannel)
	ctx := context.Background()
	for range 3 {
		if _, _, err := Tick(ctx, cfg, d); err != nil {
			t.Fatal(err)
		}
	}
	if len(n.msgs) != 1 || n.msgs[0].Approval != nil || !strings.Contains(n.msgs[0].Body, "no `channel:` field") {
		t.Fatalf("unrouted notices: %d %+v", len(n.msgs), n.msgs)
	}
	if r := mustRecord(t, cfg, id); r.State != StateUnrouted {
		t.Fatalf("record state %s", r.State)
	}
	if _, err := DecideID(cfg, sig(t, d), id, "approve", "operator", "deadbeef", false, now0); err == nil || !strings.Contains(err.Error(), "channel") {
		t.Fatalf("approving an unrouted draft: %v", err)
	}
	writeDraft(t, ws, id, pvrDraft)
	_, _, _ = Tick(ctx, cfg, d)
	if len(n.cards()) != 1 || mustRecord(t, cfg, id).State != StatePending || len(s.calls) != 0 {
		t.Fatalf("after naming a channel: %d cards", len(n.cards()))
	}
}

// The security pack's email draft (the shape the pack stages)
// parses as an email to its contact, body from the markers only.
func TestParseEmailDraft(t *testing.T) {
	raw := `---
repo: Acme/Gadget
severity: low
confidence: medium
status: pending-operator-send
channel: email
auto_send: false
contact_email: psirt@acme.dev
email_subject: "Gadget: staged path dials another endpoint's addresses"
disclosure_class: possibly-known
known_links:
  - https://github.com/Acme/Gadget/issues/1
---

Operator note: do not send this line.

<!-- EMAIL-BODY-START -->
TL;DR: the staged path dials the union.
<!-- EMAIL-BODY-END -->
`
	d := parseDraft("x", DraftDir+"/x.md", []byte(raw))
	if !d.Sendable() || d.Channel != ChannelEmail || d.To != "psirt@acme.dev" || d.Repo != "Acme/Gadget" ||
		d.Body != "TL;DR: the staged path dials the union." || d.Note == "" || d.RepoKey != "acme/gadget" {
		t.Fatalf("parsed: %+v (problem %q)", d, d.Problem)
	}
	req := BuildRequest(d, "Aeon <security@example.com>", "")
	if req.Payload["subject"] != d.Title || req.Payload["text"] != d.Body {
		t.Fatalf("email request: %+v", req)
	}
}

// The production sender posts the PVR with the credential only in the
// header and always carries a vulnerabilities array.
func TestHTTPSenderPVR(t *testing.T) {
	var got map[string]any
	var auth, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, path = r.Header.Get("Authorization"), r.URL.Path
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ghsa_id":"GHSA-1111-2222-3333","html_url":"https://github.com/acme/widget/security/advisories/GHSA-1111-2222-3333"}`))
	}))
	defer srv.Close()
	old := githubAPI
	githubAPI = srv.URL
	defer func() { githubAPI = old }()
	d := parseDraft(id, DraftDir+"/"+id+".md", []byte(pvrDraft))
	ref, err := HTTPSender{}.Send(context.Background(), BuildRequest(d, "", ""), "ghp-secret")
	if err != nil || ref != "GHSA-1111-2222-3333" {
		t.Fatalf("send: %q %v", ref, err)
	}
	if auth != "Bearer ghp-secret" || path != "/repos/acme/widget/security-advisories/reports" {
		t.Fatalf("auth %q path %q", auth, path)
	}
	vulns, _ := got["vulnerabilities"].([]any)
	if len(vulns) != 1 || got["severity"] != "high" || got["summary"] != d.Title {
		t.Fatalf("payload: %v", got)
	}
	if b, _ := json.Marshal(got); strings.Contains(string(b), "ghp-secret") || strings.Contains(string(b), "Operator note") {
		t.Fatalf("payload leaks: %s", b)
	}
}
