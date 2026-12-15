package approvals

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/diel/internal/channels"
	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/ledger"
	"github.com/aeonfun/diel/internal/runner"
)

func pendingRun(t *testing.T, ws, run, url string) {
	t.Helper()
	rec := &ledger.Record{ID: run, Skill: "evolve", Status: ledger.StatusCompleted, CreatedAt: time.Now().UTC(),
		Approval: &ledger.Approval{State: ledger.ApprovalPending, Kind: ledger.ApprovalProposal, Ref: url, PinHead: true}}
	if err := ledger.New(ws).Save(rec); err != nil {
		t.Fatal(err)
	}
}

func approvalState(t *testing.T, ws, run string) string {
	t.Helper()
	rec, err := ledger.New(ws).Load(run)
	if err != nil {
		t.Fatal(err)
	}
	return rec.Approval.State
}

func fakeBot(t *testing.T, upd []any) *tgServer {
	t.Helper()
	fs := &tgServer{updates: mustJSON(t, upd)}
	srv := httptest.NewServer(fs.handler())
	t.Cleanup(srv.Close)
	old := telegramAPIBase
	telegramAPIBase = srv.URL
	t.Cleanup(func() { telegramAPIBase = old })
	return fs
}

// On Actions the run job's bot (TELEGRAM_BOT_TOKEN, which a skill there can
// read) never merges: an Approve tap is refused with how to merge instead,
// and a Reject is recorded, closing nothing.
func TestRunJobBotRefusesApprove(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv(runner.PublishEnv, runner.PublishDefer)
	t.Setenv("TELEGRAM_BOT_TOKEN", "T")
	t.Setenv("TELEGRAM_CHAT_ID", "42")
	t.Setenv("TELEGRAM_APPROVER_IDS", "")
	ws := t.TempDir()
	a, b := "run_20260831T180000Z_evolve_aaaaaa", "run_20260831T180000Z_evolve_bbbbbb"
	pendingRun(t, ws, a, "https://github.com/me/inst/pull/1")
	pendingRun(t, ws, b, "https://github.com/me/inst/pull/2")
	fs := fakeBot(t, []any{
		callbackUpdate(10, 42, channels.CBApprovePrefix+a, "operator"),
		callbackUpdate(11, 42, channels.CBRejectPrefix+b, "operator"),
	})
	cfg := &config.File{WorkspaceDir: ws, Scheduler: config.Scheduler{Owner: "actions"}}
	if _, err := Poll(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if got := approvalState(t, ws, a); got != ledger.ApprovalPending {
		t.Fatalf("an Approve tap on the run job's bot moved the record to %s", got)
	}
	if got := approvalState(t, ws, b); got != ledger.ApprovalRejected {
		t.Fatalf("a Reject tap was not recorded: %s", got)
	}
	if len(fs.answered) != 2 || !strings.Contains(fs.answered[0], "not merged from this bot") {
		t.Fatalf("answers = %q", fs.answered)
	}
}

// signed is a signed button reference as the prs job makes it (the runner's
// signedRef): the nonce, then an HMAC with the approvals bot's key.
func signed(token, decision, run string, o runner.OpenedPR) string {
	k := hmac.New(sha256.New, []byte(token))
	k.Write([]byte("diel approval card key"))
	m := hmac.New(sha256.New, k.Sum(nil))
	fmt.Fprintf(m, "%s\x00%s\x00%s\x00%s\x00%s", decision, run, o.URL, o.HeadSHA, o.Nonce)
	return "p." + o.Nonce + "." + hex.EncodeToString(m.Sum(nil)[:12])
}

// The prs job's approvals bot: a tap by someone not allowed to approve does
// not apply, even with a well signed button; a forged or reused button from an
// approver does not apply either. None reaches GitHub.
func TestPollApprovalsRefusesWrongUserAndForgedButtons(t *testing.T) {
	const token = "123:approvals"
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv(runner.ApprovalBotEnv, token)
	t.Setenv("TELEGRAM_CHAT_ID", "-1001234")
	t.Setenv("TELEGRAM_APPROVER_IDS", "7")
	ws := t.TempDir()
	run := "run_20260831T180000Z_evolve_aaaaaa"
	url := "https://github.com/me/inst/pull/1"
	pendingRun(t, ws, run, url)
	o := runner.OpenedPR{URL: url, Branch: "diel/evolve-" + run, HeadSHA: strings.Repeat("a", 40), MergeMethod: "squash", Nonce: "0011223344aa"}
	body := mustJSON(t, map[string]runner.OpenedPR{run: o})
	if err := os.MkdirAll(filepath.Join(ws, "memory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, filepath.FromSlash(runner.OpenedPRsFile)), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	good := signed(token, "approve", run, o)
	moved := o
	moved.HeadSHA = strings.Repeat("b", 40)
	used := o
	used.Nonce = "ffffffffffff"
	fs := fakeBot(t, []any{
		callbackUpdateFrom(1, -1001234, 555, channels.CBApprovePrefix+good, "mallory"),
		callbackUpdateFrom(2, -1001234, 7, channels.CBApprovePrefix+signed("999:other", "approve", run, o), "op"),
		callbackUpdateFrom(3, -1001234, 7, channels.CBApprovePrefix+signed(token, "approve", run, moved), "op"),
		callbackUpdateFrom(4, -1001234, 7, channels.CBApprovePrefix+signed(token, "approve", run, used), "op"),
		callbackUpdateFrom(5, -1001234, 7, channels.CBApprovePrefix+run, "op"),
	})
	cfg := &config.File{WorkspaceDir: ws, Scheduler: config.Scheduler{Owner: "actions"}}
	n, _, err := PollApprovals(context.Background(), cfg, "me/inst", "main")
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 || approvalState(t, ws, run) != ledger.ApprovalPending {
		t.Fatalf("applied %d taps; state %s", n, approvalState(t, ws, run))
	}
	t.Logf("answers: %q", fs.answered)
	if len(fs.answered) != 5 || fs.answered[0] != "not authorized" {
		t.Fatalf("answers = %q", fs.answered)
	}
	for i, a := range fs.answered[1:] {
		if !strings.HasPrefix(a, "approve failed: ") {
			t.Errorf("tap %d answered %q", i+2, a)
		}
	}
}

// Without the approvals bot the prs job polls nothing.
func TestPollApprovalsNeedsTheApprovalsBot(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv(runner.ApprovalBotEnv, "")
	fakeBot(t, []any{callbackUpdate(1, 42, channels.CBApprovePrefix+"run_x", "op")})
	cfg := &config.File{WorkspaceDir: t.TempDir(), Scheduler: config.Scheduler{Owner: "actions"}}
	if n, _, err := PollApprovals(context.Background(), cfg, "me/inst", "main"); n != 0 || err != nil {
		t.Fatalf("n=%d err=%v", n, err)
	}
}
