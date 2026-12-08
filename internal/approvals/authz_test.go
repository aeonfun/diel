package approvals

import (
	"context"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

func pollOnce(t *testing.T, p *Poller, upd []any) (*tgServer, int) {
	t.Helper()
	fs := &tgServer{updates: mustJSON(t, upd)}
	srv := httptest.NewServer(fs.handler())
	t.Cleanup(srv.Close)
	p.APIBase, p.Token = srv.URL, "T"
	n, err := p.PollOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return fs, n
}

// A group chat is the configured chat, but its members are not approvers: a tap
// by anyone not listed in TELEGRAM_APPROVER_IDS must not merge or close a PR.
func TestPollRefusesGroupMemberWhoIsNotAnApprover(t *testing.T) {
	applied := false
	p := &Poller{
		ChatID: "-1001234", Workspace: t.TempDir(),
		Apply: func(string, string, string) (string, error) { applied = true; return "", nil },
	}
	fs, n := pollOnce(t, p, []any{callbackUpdateFrom(1, -1001234, 555, channels.CBApprovePrefix+"run_x", "mallory")})
	if n != 0 || applied {
		t.Fatal("a tap by a non-approver group member must not apply")
	}
	if len(fs.answered) != 1 || fs.answered[0] != "not authorized" {
		t.Fatalf("toast = %+v, want not authorized", fs.answered)
	}
}

func TestPollAllowsListedApproverInGroup(t *testing.T) {
	var gotRun string
	p := &Poller{
		ChatID: "-1001234", ApproverIDs: []int64{777, 555}, Workspace: t.TempDir(),
		Apply: func(runID, _, _ string) (string, error) { gotRun = runID; return "merged", nil },
	}
	_, n := pollOnce(t, p, []any{callbackUpdateFrom(1, -1001234, 555, channels.CBApprovePrefix+"run_x", "operator")})
	if n != 1 || gotRun != "run_x" {
		t.Fatalf("listed approver tap: n=%d run=%q", n, gotRun)
	}
}

// In a private chat a different user id than the chat's owner (which Telegram
// never sends, but a forged or misrouted update could) is still refused.
func TestPollRefusesTapperOtherThanPrivateChatOwner(t *testing.T) {
	applied := false
	p := &Poller{
		ChatID: "42", Workspace: t.TempDir(),
		Apply: func(string, string, string) (string, error) { applied = true; return "", nil },
	}
	if _, n := pollOnce(t, p, []any{callbackUpdateFrom(1, 42, 43, channels.CBApprovePrefix+"run_x", "x")}); n != 0 || applied {
		t.Fatal("a tapper who is not the private-chat owner must not apply")
	}
}

func TestParseApproverIDs(t *testing.T) {
	got := ParseApproverIDs(" 123, ,abc,456 ,0,-789")
	want := []int64{123, 456, -789}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseApproverIDs = %v, want %v", got, want)
	}
	if ParseApproverIDs("") != nil {
		t.Fatal("empty list must parse to nil")
	}
}

func seedPending(t *testing.T, ws, id, state string) {
	t.Helper()
	rec := &ledger.Record{
		ID: id, Skill: "s", Status: ledger.StatusCompleted, CreatedAt: time.Now().UTC(),
		Approval: &ledger.Approval{State: state, Kind: ledger.ApprovalProposal, Ref: "https://github.com/o/r/pull/1"},
	}
	if err := ledger.New(ws).Save(rec); err != nil {
		t.Fatal(err)
	}
}

// A run id with a long skill name does not fit Telegram's 64-byte callback_data,
// so its buttons carry a hashed token; the poller resolves it back to the
// pending run and applies the decision to that run id.
func TestPollResolvesHashedCallbackToken(t *testing.T) {
	ws := t.TempDir()
	longID := ledger.NewID(strings.Repeat("a", 64), time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC))
	seedPending(t, ws, longID, ledger.ApprovalPending)
	seedPending(t, ws, "run_other", ledger.ApprovalPending)

	data := channels.ApprovalCallbackData(channels.CBRejectPrefix, longID)
	if len(data) > 64 || !strings.HasPrefix(data, channels.CBRejectPrefix+channels.CBTokenMarker) {
		t.Fatalf("long run id callback_data = %q (%d bytes), want a hashed token within 64 bytes", data, len(data))
	}
	var gotRun, gotDecision string
	p := &Poller{
		ChatID: "42", Workspace: ws,
		Apply: func(runID, decision, _ string) (string, error) {
			gotRun, gotDecision = runID, decision
			return "closed", nil
		},
	}
	if _, n := pollOnce(t, p, []any{callbackUpdate(1, 42, data, "operator")}); n != 1 {
		t.Fatalf("hashed token tap not applied (n=%d)", n)
	}
	if gotRun != longID || gotDecision != "reject" {
		t.Fatalf("applied run=%q decision=%q, want %q reject", gotRun, gotDecision, longID)
	}
}

// A token only resolves to a run still awaiting a decision; a decided run (or an
// unknown token) is reported and never applied.
func TestPollHashedTokenIgnoresDecidedRuns(t *testing.T) {
	ws := t.TempDir()
	longID := ledger.NewID(strings.Repeat("b", 64), time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC))
	seedPending(t, ws, longID, ledger.ApprovalApproved)
	applied := false
	p := &Poller{
		ChatID: "42", Workspace: ws,
		Apply: func(string, string, string) (string, error) { applied = true; return "", nil },
	}
	fs, n := pollOnce(t, p, []any{callbackUpdate(1, 42, channels.ApprovalCallbackData(channels.CBApprovePrefix, longID), "operator")})
	if n != 0 || applied {
		t.Fatal("a token for a decided run must not apply")
	}
	if len(fs.answered) != 1 || !strings.Contains(fs.answered[0], "no pending approval") {
		t.Fatalf("toast = %+v", fs.answered)
	}
}
