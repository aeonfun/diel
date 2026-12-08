package runner

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// fakeMerger records calls and returns canned results so Approve is tested without
// any network or real PR.
type fakeMerger struct {
	mergeSHA   string
	mergeErr   error
	closeErr   error
	merged     []string
	closed     []string
	lastMethod string
	lastSHA    string
}

func (f *fakeMerger) MergePR(workspace, prURL, method, headSHA string) (string, error) {
	f.merged = append(f.merged, prURL)
	f.lastMethod = method
	f.lastSHA = headSHA
	return f.mergeSHA, f.mergeErr
}

func (f *fakeMerger) ClosePR(workspace, prURL string) error {
	f.closed = append(f.closed, prURL)
	return f.closeErr
}

// branchMerger is fakeMerger that also deletes branches, recording each call.
type branchMerger struct {
	fakeMerger
	deleteErr error
	deleted   []string
	heads     []string
}

func (b *branchMerger) DeleteBranch(workspace, prURL, branch, headSHA string) (bool, error) {
	b.deleted = append(b.deleted, branch)
	b.heads = append(b.heads, headSHA)
	return b.deleteErr == nil, b.deleteErr
}

func seedPendingApproval(t *testing.T, ws, runID, prURL string) *ledger.Store {
	t.Helper()
	store := ledger.New(ws)
	rec := &ledger.Record{
		ID:     runID,
		Skill:  "evolve",
		Status: ledger.StatusCompleted,
		Approval: &ledger.Approval{
			State:  ledger.ApprovalPending,
			Kind:   ledger.ApprovalProposal,
			Ref:    prURL,
			Prompt: "Merge the evolve self-evolution PR?",
		},
		CreatedAt: time.Now().UTC(),
	}
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestApproveMergesPendingPR(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
	store := seedPendingApproval(t, ws, "run_a", "https://github.com/o/r/pull/7")
	// The skill chose rebase; Approve must thread it to the merger.
	pre, _ := store.Load("run_a")
	pre.Approval.MergeMethod = "rebase"
	_ = store.Save(pre)
	m := &fakeMerger{mergeSHA: "deadbeef"}
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

	rec, err := Approve(cfg, "run_a", "approve", "operator", now, m, nil, true)
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if len(m.merged) != 1 || m.merged[0] != "https://github.com/o/r/pull/7" {
		t.Fatalf("merge not called: %+v", m.merged)
	}
	if m.lastMethod != "rebase" {
		t.Fatalf("merge method not threaded: %q", m.lastMethod)
	}
	if m.lastSHA != "" {
		t.Fatalf("a proposal with no recorded head must merge unpinned, got %q", m.lastSHA)
	}
	if rec.Approval.State != ledger.ApprovalApproved {
		t.Fatalf("state = %s", rec.Approval.State)
	}
	if rec.Approval.Operator != "operator" || rec.Approval.MergeSHA != "deadbeef" {
		t.Fatalf("approval fields: %+v", rec.Approval)
	}
	// Persisted.
	reloaded, _ := store.Load("run_a")
	if reloaded.Approval.State != ledger.ApprovalApproved {
		t.Fatal("approval not persisted")
	}
	// Re-approving is rejected: no longer pending.
	if _, err := Approve(cfg, "run_a", "approve", "operator", now, m, nil, true); err == nil {
		t.Fatal("second approve should error: not pending")
	}
}

// TestApproveKeepsTheRunCommitSHA: the merge commit is recorded on the
// approval. CommitSHA is the commit the run itself published, its snapshot for
// rewind, and approving must not overwrite it.
func TestApproveKeepsTheRunCommitSHA(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
	store := seedPendingApproval(t, ws, "run_c", "https://github.com/o/r/pull/9")
	pre, _ := store.Load("run_c")
	pre.CommitSHA = "runcommit"
	_ = store.Save(pre)

	rec, err := Approve(cfg, "run_c", "approve", "operator", time.Now(), &fakeMerger{mergeSHA: "mergecommit"}, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if rec.CommitSHA != "runcommit" || rec.Approval.MergeSHA != "mergecommit" {
		t.Fatalf("commit_sha %q merge_sha %q, want the run's commit kept and the merge on the approval", rec.CommitSHA, rec.Approval.MergeSHA)
	}
}

func TestApproveMergeFailureStaysPending(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
	store := seedPendingApproval(t, ws, "run_b", "https://github.com/o/r/pull/9")
	m := &fakeMerger{mergeErr: fmt.Errorf("merge conflict")}
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

	rec, err := Approve(cfg, "run_b", "approve", "operator", now, m, nil, true)
	if err == nil {
		t.Fatal("expected merge error")
	}
	if rec.Approval.State != ledger.ApprovalPending {
		t.Fatalf("failed merge must stay pending, got %s", rec.Approval.State)
	}
	reloaded, _ := store.Load("run_b")
	if reloaded.Approval.State != ledger.ApprovalPending {
		t.Fatal("must persist as still pending")
	}
	if reloaded.Approval.Detail == "" {
		t.Fatal("failure detail should be recorded")
	}
}

// TestFailedApproveIsCommitted: a merge that fails keeps the approval pending
// with the error, and that record is committed ("aeon: approve failed
// <id>"). It used to be saved only on disk, so an Actions checkout lost it.
func TestFailedApproveIsCommitted(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	initRepo(t, ws)
	cfg := &config.File{WorkspaceDir: ws}
	seedPendingApproval(t, ws, "run_f", "https://github.com/o/r/pull/9")
	m := &fakeMerger{mergeErr: fmt.Errorf("merge conflict")}

	rec, err := Approve(cfg, "run_f", "approve", "operator", time.Now(), m, gitpub.Git{}, false)
	if err == nil || !strings.Contains(err.Error(), "merge conflict") {
		t.Fatalf("want the merge error returned, got %v", err)
	}
	if rec.Approval.State != ledger.ApprovalPending {
		t.Fatalf("a failed merge must stay pending, got %s", rec.Approval.State)
	}
	if subject := strings.TrimSpace(runGit(t, ws, "log", "-1", "--format=%s")); subject != "aeon: approve failed run_f" {
		t.Fatalf("last commit %q, want the failed approve committed", subject)
	}
	got := committedEvent(t, ws, "run_f")
	if got.Approval == nil || got.Approval.State != ledger.ApprovalPending || !strings.Contains(got.Approval.Detail, "merge failed: merge conflict") {
		t.Fatalf("committed approval = %+v", got.Approval)
	}
	if dirty := dirtyOutside(t, ws); len(dirty) > 0 {
		t.Fatalf("event left uncommitted:\n%s", strings.Join(dirty, "\n"))
	}
}

func TestApproveRejectClosesPR(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
	seedPendingApproval(t, ws, "run_c", "https://github.com/o/r/pull/3")
	m := &fakeMerger{}
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

	rec, err := Approve(cfg, "run_c", "reject", "operator", now, m, nil, true)
	if err != nil {
		t.Fatalf("reject: %v", err)
	}
	if rec.Approval.State != ledger.ApprovalRejected {
		t.Fatalf("state = %s", rec.Approval.State)
	}
	if len(m.closed) != 1 {
		t.Fatal("reject should close the PR")
	}
	if len(m.merged) != 0 {
		t.Fatal("reject must not merge")
	}
}

func TestApproveNoPendingApproval(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
	store := ledger.New(ws)
	if err := store.Save(&ledger.Record{ID: "run_plain", Skill: "digest", Status: ledger.StatusCompleted, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if _, err := Approve(cfg, "run_plain", "approve", "operator", time.Now(), &fakeMerger{}, nil, true); err == nil {
		t.Fatal("a run with no pending approval should error")
	}
	if _, err := Approve(cfg, "run_plain", "sideways", "operator", time.Now(), &fakeMerger{}, nil, true); err == nil {
		t.Fatal("an invalid decision should error")
	}
}

func TestPendingApprovals(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
	seedPendingApproval(t, ws, "run_p1", "https://github.com/o/r/pull/1")
	seedPendingApproval(t, ws, "run_p2", "https://github.com/o/r/pull/2")
	// One already-approved must not appear.
	store := ledger.New(ws)
	rec, _ := store.Load("run_p2")
	rec.Approval.State = ledger.ApprovalApproved
	_ = store.Save(rec)

	pending, err := PendingApprovals(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].ID != "run_p1" {
		t.Fatalf("expected only run_p1 pending, got %+v", pending)
	}
}

// TestApproveDeletesTheProposalBranch: once the PR is merged or closed, the
// run's aeon/evolve-<id> branch is deleted at the reviewed head. A failed
// delete is noted on the approval and never fails the decision; a record
// with no reviewed head deletes nothing.
func TestApproveDeletesTheProposalBranch(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{"approve", "reject"} {
		t.Run(decision, func(t *testing.T) {
			ws := t.TempDir()
			cfg := &config.File{WorkspaceDir: ws}
			store := seedPendingApproval(t, ws, "run_d", "https://github.com/o/r/pull/4")
			pre, _ := store.Load("run_d")
			pre.ProposalSHA = "reviewed"
			_ = store.Save(pre)
			m := &branchMerger{fakeMerger: fakeMerger{mergeSHA: "m1"}}
			rec, err := Approve(cfg, "run_d", decision, "operator", time.Now(), m, nil, true)
			if err != nil {
				t.Fatal(err)
			}
			if len(m.deleted) != 1 || m.deleted[0] != "aeon/evolve-run_d" || m.heads[0] != "reviewed" {
				t.Fatalf("deleted %v at %v, want aeon/evolve-run_d at the reviewed head", m.deleted, m.heads)
			}
			if !strings.Contains(rec.Approval.Detail, "deleted branch aeon/evolve-run_d") {
				t.Fatalf("detail %q", rec.Approval.Detail)
			}
		})
	}
	t.Run("failure is noted", func(t *testing.T) {
		ws := t.TempDir()
		cfg := &config.File{WorkspaceDir: ws}
		store := seedPendingApproval(t, ws, "run_e", "https://github.com/o/r/pull/5")
		pre, _ := store.Load("run_e")
		pre.ProposalSHA = "reviewed"
		_ = store.Save(pre)
		m := &branchMerger{fakeMerger: fakeMerger{mergeSHA: "m1"}, deleteErr: fmt.Errorf("delete branch: moved")}
		rec, err := Approve(cfg, "run_e", "approve", "operator", time.Now(), m, nil, true)
		if err != nil {
			t.Fatalf("a failed delete must not fail the approval: %v", err)
		}
		if rec.Approval.State != ledger.ApprovalApproved || !strings.Contains(rec.Approval.Detail, "branch not deleted: delete branch: moved") {
			t.Fatalf("approval %+v", rec.Approval)
		}
	})
	t.Run("no reviewed head", func(t *testing.T) {
		ws := t.TempDir()
		cfg := &config.File{WorkspaceDir: ws}
		seedPendingApproval(t, ws, "run_g", "https://github.com/o/r/pull/6")
		m := &branchMerger{fakeMerger: fakeMerger{mergeSHA: "m1"}}
		if _, err := Approve(cfg, "run_g", "approve", "operator", time.Now(), m, nil, true); err != nil {
			t.Fatal(err)
		}
		if len(m.deleted) != 0 {
			t.Fatalf("deleted %v with no reviewed head", m.deleted)
		}
	})
}
