package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// registeringOMP stands in for a skill that opened a pull request with gh and
// registered it: it writes its canonical output and the registration file into
// its own memory, exactly as a real run would leave them on disk.
type registeringOMP struct {
	workspace string
	skill     string
	body      string
	fail      error
}

func (registeringOMP) Fake() {}

func (r registeringOMP) Run(_ context.Context, req omp.Request) (omp.Result, error) {
	if req.NoTools && req.PromptFile == "" {
		return omp.Result{Text: `{"score":4}`}, nil
	}
	out := filepath.Join(r.workspace, "output", r.skill, "latest.md")
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return omp.Result{}, err
	}
	if err := os.WriteFile(out, []byte("opened a pull request\n"), 0o644); err != nil {
		return omp.Result{}, err
	}
	if r.body != "" {
		reg := filepath.Join(r.workspace, filepath.FromSlash(registeredPRRel(r.skill)))
		if err := os.MkdirAll(filepath.Dir(reg), 0o755); err != nil {
			return omp.Result{}, err
		}
		if err := os.WriteFile(reg, []byte(r.body), 0o644); err != nil {
			return omp.Result{}, err
		}
	}
	return omp.Result{Text: "opened a pull request", Usage: omp.Usage{InputTokens: 1, OutputTokens: 1}}, r.fail
}

type recordingNotify struct{ sent []channels.Message }

func (r *recordingNotify) Send(_ context.Context, m channels.Message) channels.Result {
	r.sent = append(r.sent, m)
	return channels.Result{Status: "delivered", Receipts: map[string]string{"telegram": "ok"}}
}

func runRegistering(t *testing.T, body string, grantTargets ...string) (*config.File, *ledger.Record, *recordingNotify) {
	t.Helper()
	return runBuilder(t, registeringOMP{body: body}, grantTargets...)
}

func runBuilder(t *testing.T, fake registeringOMP, grantTargets ...string) (*config.File, *ledger.Record, *recordingNotify) {
	t.Helper()
	t.Setenv("GITHUB_ACTIONS", "")
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "builder", "skill.toml"),
		"name = \"builder\"\nruntime = \"any\"\nwrite_scope = \"own-memory\"\ncapabilities = [\"repository_write\"]\n")
	mustWrite(t, filepath.Join(root, "skills", "builder", "SKILL.md"), "# builder\nOpen a pull request.\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["builder"] = config.SkillConfig{Enabled: true, Runtime: "any", WriteScope: "own-memory"}
	cfg.Channels.Telegram.Enabled = true
	cfg.Grants = map[string]config.Grant{
		"repo-write": {Capabilities: []string{"repository_write"}, Targets: grantTargets},
		"notify":     {Capabilities: []string{"sends_notifications"}},
	}
	notify := &recordingNotify{}
	fake.workspace, fake.skill = root, "builder"
	rec, err := Run(context.Background(), cfg, Options{Skill: "builder", NoScore: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: notify,
		Now:    func() time.Time { return time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC) },
	})
	if rec == nil {
		t.Fatalf("no record: %v", err)
	}
	return cfg, rec, notify
}

func approvalCards(n *recordingNotify) []channels.Message {
	var out []channels.Message
	for _, m := range n.sent {
		if m.Approval != nil {
			out = append(out, m)
		}
	}
	return out
}

// A pull request a skill opened and registered is held for the operator's
// go/no-go exactly like a self-evolution proposal: ProposalURL and the head sha
// are recorded, the approval is pending under the kind Approve() merges, and a
// decision card with the Approve/Reject buttons is sent.
func TestRunRecordsSkillRegisteredPRForApproval(t *testing.T) {
	const url = "https://github.com/example-org/example-repo/pull/96"
	_, rec, notify := runRegistering(t, validBody(url), "example-org/example-repo")

	if rec.ProposalURL != url {
		t.Errorf("ProposalURL = %q, want %q", rec.ProposalURL, url)
	}
	if rec.ProposalSHA != testSHA {
		t.Errorf("ProposalSHA = %q, want %q", rec.ProposalSHA, testSHA)
	}
	if rec.Approval == nil {
		t.Fatal("no approval recorded for a registered pull request")
	}
	if rec.Approval.State != ledger.ApprovalPending || rec.Approval.Kind != ledger.ApprovalProposal || rec.Approval.Ref != url {
		t.Errorf("approval = %+v; want pending %q proposal on %s", *rec.Approval, ledger.ApprovalProposal, url)
	}
	cards := approvalCards(notify)
	if len(cards) != 1 {
		t.Fatalf("want exactly one approval card, got %d", len(cards))
	}
	if cards[0].Approval.PRURL != url || cards[0].Approval.RunID != rec.ID {
		t.Errorf("card = %+v", *cards[0].Approval)
	}
}

// A registration the runner refuses is recorded as an error and never becomes
// an approval: the operator is never offered a merge the skill had no authority
// to ask for.
func TestRunRefusesUnauthorisedRegistration(t *testing.T) {
	_, rec, notify := runRegistering(t, validBody("https://github.com/someone-else/other-repo/pull/7"), "example-org/example-repo")

	if rec.Approval != nil {
		t.Fatalf("an unauthorised registration must not become an approval, got %+v", *rec.Approval)
	}
	if rec.ProposalURL != "" {
		t.Errorf("ProposalURL = %q, want empty", rec.ProposalURL)
	}
	if !strings.Contains(rec.Error, "register pull request") || !strings.Contains(rec.Error, "someone-else/other-repo") {
		t.Errorf("error should name the refused repository, got %q", rec.Error)
	}
	if n := len(approvalCards(notify)); n != 0 {
		t.Errorf("sent %d approval cards for a refused registration", n)
	}
}

// A run that registered nothing leaves the record exactly as before.
func TestRunWithoutRegistrationHasNoApproval(t *testing.T) {
	_, rec, notify := runRegistering(t, "", "example-org/example-repo")
	if rec.Approval != nil || rec.ProposalURL != "" || strings.Contains(rec.Error, "register pull request") {
		t.Fatalf("unexpected approval state: approval=%v url=%q err=%q", rec.Approval, rec.ProposalURL, rec.Error)
	}
	if n := len(approvalCards(notify)); n != 0 {
		t.Errorf("sent %d approval cards with nothing registered", n)
	}
}

// Approving a registered pull request merges exactly the head that was
// registered: the merge is pinned to ProposalSHA, so commits pushed after
// registration are refused by GitHub instead of landing unreviewed.
func TestApproveMergesRegisteredPRAtItsHead(t *testing.T) {
	const url = "https://github.com/example-org/example-repo/pull/96"
	cfg, rec, _ := runRegistering(t, validBody(url), "example-org/example-repo")
	m := &fakeMerger{mergeSHA: "deadbeef"}

	if _, err := Approve(cfg, rec.ID, "approve", "operator", time.Date(2026, 9, 21, 13, 0, 0, 0, time.UTC), m, nil, true); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if len(m.merged) != 1 || m.merged[0] != url {
		t.Fatalf("merged = %v, want [%s]", m.merged, url)
	}
	if m.lastSHA != testSHA {
		t.Errorf("merge pinned to %q, want the registered head %q", m.lastSHA, testSHA)
	}
}

// A run the runner marks failed still registers the pull request it opened: the
// PR exists on GitHub either way, and the operator's Approve/Reject card is the
// only place it gets decided. Failing closed here would leave it open and unowned.
func TestRunRegistersPRFromFailedSkillRun(t *testing.T) {
	const url = "https://github.com/example-org/example-repo/pull/97"
	fake := registeringOMP{body: validBody(url), fail: errors.New("background job bash was not awaited before omp exited")}
	_, rec, notify := runBuilder(t, fake, "example-org/example-repo")

	if rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatalf("SkillSuccess = %v, want a failed run", rec.SkillSuccess)
	}
	if rec.Approval == nil || rec.Approval.State != ledger.ApprovalPending || rec.Approval.Ref != url {
		t.Fatalf("approval = %+v, want pending on %s", rec.Approval, url)
	}
	if len(approvalCards(notify)) != 1 {
		t.Fatalf("want one approval card for the failed run's PR, got %d", len(approvalCards(notify)))
	}
}
