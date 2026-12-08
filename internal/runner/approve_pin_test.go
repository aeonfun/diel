package runner

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// branchingPRGit is the real gitpub.Git, except Propose creates the proposal
// branch locally (as the real Propose does through its worktree) and reports an
// opened PR instead of pushing and calling gh.
type branchingPRGit struct {
	gitpub.Git
	t *testing.T
}

func (g branchingPRGit) Propose(ws string, p gitpub.Proposal) (string, error) {
	runGit(g.t, ws, "branch", "-f", p.Branch, "HEAD")
	return "https://github.com/example-org/instance/pull/12", nil
}

// A self-evolution approval records the head the run pushed and is marked
// pinned, so the eventual merge lands exactly the commit sent for review.
func TestSelfEvolutionApprovalPinsPushedHead(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "evolve", "skill.toml"), "name = \"evolve\"\nwrite_scope = \"skills\"\nrole = \"thinker\"\n")
	mustWrite(t, filepath.Join(root, "skills", "evolve", "SKILL.md"), "# evolve\n")
	initRepo(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Maintenance.AllowPRs = true
	cfg.Skills["evolve"] = config.SkillConfig{Enabled: true, WriteScope: "skills", Role: "thinker"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "evolve", NoScore: true, NoNotify: true}, Deps{
		OMP:    &fakeOMP{writeOK: filepath.Join(root, "skills", "evolve", "SKILL.md"), text: "EVOLVE_OK"},
		Git:    branchingPRGit{t: t},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 18, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Approval == nil || !rec.Approval.PinHead {
		t.Fatalf("approval not pinned: %+v (err %q)", rec.Approval, rec.Error)
	}
	want := strings.TrimSpace(runGit(t, root, "rev-parse", "refs/heads/"+proposalBranch(rec.ID)))
	if rec.ProposalSHA != want {
		t.Fatalf("proposal_sha = %q, want the pushed branch head %q", rec.ProposalSHA, want)
	}

	m := &fakeMerger{mergeSHA: "deadbeef"}
	if _, err := Approve(cfg, rec.ID, "approve", "operator", time.Now(), m, nil, true); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if m.lastSHA != want {
		t.Fatalf("merge pinned to %q, want %q", m.lastSHA, want)
	}
}

// A pinned approval whose head could not be recorded fails closed: no merge is
// attempted and the approval stays pending for a reject or a manual merge.
func TestApproveRefusesPinnedApprovalWithoutHead(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
	store := seedPendingApproval(t, ws, "run_p", "https://github.com/o/r/pull/7")
	pre, _ := store.Load("run_p")
	pre.Approval.PinHead = true
	_ = store.Save(pre)
	m := &fakeMerger{mergeSHA: "deadbeef"}

	rec, err := Approve(cfg, "run_p", "approve", "operator", time.Now(), m, nil, true)
	if err == nil || !strings.Contains(err.Error(), "unpinned") {
		t.Fatalf("approve of a pinned approval with no head must fail closed, got %v", err)
	}
	if len(m.merged) != 0 {
		t.Fatalf("merge attempted without a head: %+v", m.merged)
	}
	if rec.Approval.State != ledger.ApprovalPending {
		t.Fatalf("state = %s, want still pending", rec.Approval.State)
	}
	// Rejecting still works, so the operator can clear it.
	if _, err := Approve(cfg, "run_p", "reject", "operator", time.Now(), m, nil, true); err != nil {
		t.Fatalf("reject: %v", err)
	}
	if len(m.closed) != 1 {
		t.Fatal("reject should close the PR")
	}
}

func TestApprovePinnedApprovalMergesRecordedHead(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
	store := seedPendingApproval(t, ws, "run_q", "https://github.com/o/r/pull/8")
	pre, _ := store.Load("run_q")
	pre.Approval.PinHead = true
	pre.ProposalSHA = strings.Repeat("a", 40)
	_ = store.Save(pre)
	m := &fakeMerger{mergeSHA: "deadbeef"}
	if _, err := Approve(cfg, "run_q", "approve", "operator", time.Now(), m, nil, true); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if m.lastSHA != strings.Repeat("a", 40) {
		t.Fatalf("merge pinned to %q", m.lastSHA)
	}
}

// proposalHeadSHA reads nothing from a publisher that cannot report a branch,
// or a branch that does not exist, leaving the approval to fail closed.
func TestProposalHeadSHAMissing(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	initRepo(t, root)
	if got := proposalHeadSHA(gitpub.Git{}, root, "run_none"); got != "" {
		t.Fatalf("missing branch head = %q, want empty", got)
	}
	if got := proposalHeadSHA(&newSkillGit{}, root, "run_none"); got != "" {
		t.Fatalf("publisher without BranchSHA head = %q, want empty", got)
	}
}
