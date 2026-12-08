package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/rise"
)

const (
	choiceRunID   = "run_20260923T101010Z_digest_c0ffee"
	approvalRunID = "run_20260923T111111Z_evolve_a99a01"
	plainRunID    = "run_20260923T090000Z_heartbeat_d4e5f6"
	approvalPR    = "https://github.com/o/r/pull/7"
)

// feedbackModel is a scaffolded model whose ledger holds three runs: a
// choose-best awaiting a pick (with both variant files on disk), a run awaiting
// approval of a proposal PR, and a plain completed run. The snapshot is loaded
// through the real load() so the sidebar count comes from the same path as the
// 2s poll.
func feedbackModel(t *testing.T) model {
	t.Helper()
	m := newReactModel(t)
	ws := m.cfg.WorkspaceDir
	varDir := filepath.Join(ws, "output", "digest", "variants")
	if err := os.MkdirAll(varDir, 0o755); err != nil {
		t.Fatal(err)
	}
	a := filepath.Join(varDir, "a.md")
	b := filepath.Join(varDir, "b.md")
	if err := os.WriteFile(a, []byte("variant A body\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte("variant B body\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := ledger.New(ws)
	recs := []*ledger.Record{
		{ID: choiceRunID, Skill: "digest", Status: "acknowledged", Choice: "pending", VariantAPath: a, VariantBPath: b},
		{ID: approvalRunID, Skill: "evolve", Status: "acknowledged", Approval: &ledger.Approval{
			State: ledger.ApprovalPending, Kind: ledger.ApprovalProposal, Ref: approvalPR, Prompt: "Merge the tuned prompt?",
		}},
		{ID: plainRunID, Skill: "heartbeat", Status: "acknowledged"},
	}
	for _, r := range recs {
		if err := store.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	m.snap = load(m.cfg)
	m.snap.err = nil
	return m
}

// selectRun points the runs cursor at id so the "selected run" paths resolve it.
func selectRun(t *testing.T, m model, id string) model {
	t.Helper()
	m.focus = focusRuns
	for i, r := range m.filteredRuns() {
		if r.ID == id {
			m.cursor = i
			return m
		}
	}
	t.Fatalf("run %s not in snapshot", id)
	return m
}

// fakePub records commits without touching git (no Push, so publishPush is a no-op).
type fakePub struct{ commits []string }

func (f *fakePub) Commit(_ string, _ []string, msg string) (bool, error) {
	f.commits = append(f.commits, msg)
	return true, nil
}

// fakeMerger records merge/close calls without touching GitHub.
type fakeMerger struct{ merged, closed []string }

func (f *fakeMerger) MergePR(_, prURL, _, _ string) (string, error) {
	f.merged = append(f.merged, prURL)
	return "abc1234", nil
}

func (f *fakeMerger) ClosePR(_, prURL string) error {
	f.closed = append(f.closed, prURL)
	return nil
}

// TestChooseSlashGating: every pick asks first - a and b overwrite latest.md and
// all three commit and push - naming the skill, the short id, and the variant
// that becomes latest.md; y then dispatches. A run that is not awaiting a pick
// or a bad pick prints an error without dispatching.
func TestChooseSlashGating(t *testing.T) {
	m := selectRun(t, feedbackModel(t), choiceRunID)
	for _, pick := range []string{"a", "b"} {
		tm, cmd := m.execSlash("/choose " + pick)
		got := tm.(model)
		if !got.confirmActive || got.confirmKind != "choose-"+pick || got.confirmArg != choiceRunID || cmd != nil || got.inflight != 0 {
			t.Fatalf("/choose %s should open the confirm; active=%v kind=%q inflight=%d", pick, got.confirmActive, got.confirmKind, got.inflight)
		}
		for _, want := range []string{"digest", shortRunID(choiceRunID), "Variant " + strings.ToUpper(pick), "output/digest/latest.md"} {
			if !strings.Contains(got.confirmPrompt, want) {
				t.Fatalf("/choose %s prompt missing %q: %q", pick, want, got.confirmPrompt)
			}
		}
		tm, cmd = got.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
		got = tm.(model)
		if got.inflight != 1 || cmd == nil {
			t.Fatalf("confirming %s should dispatch; inflight=%d cmd=%v", pick, got.inflight, cmd)
		}
	}

	tm, cmd := m.execSlash("/choose neither")
	got := tm.(model)
	if !got.confirmActive || got.confirmKind != "choose-neither" || got.confirmArg != choiceRunID || cmd != nil {
		t.Fatalf("/choose neither should open the confirm; active=%v kind=%q arg=%q", got.confirmActive, got.confirmKind, got.confirmArg)
	}
	if !strings.Contains(got.confirmPrompt, "latest.md") {
		t.Fatalf("confirm prompt should warn about latest.md, got %q", got.confirmPrompt)
	}
	tm, cmd = got.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	got = tm.(model)
	if got.inflight != 1 || cmd == nil {
		t.Fatalf("confirming neither should dispatch; inflight=%d cmd=%v", got.inflight, cmd)
	}

	for _, line := range []string{"/choose a " + shortRunID(plainRunID), "/choose maybe", "/choose"} {
		tm, cmd = m.execSlash(line)
		got = tm.(model)
		if got.inflight != 0 || cmd != nil || got.confirmActive {
			t.Fatalf("%q should not dispatch; inflight=%d confirm=%v", line, got.inflight, got.confirmActive)
		}
	}
}

// TestChooseWithPromotesVariant runs the real runner.Choose path through the TUI
// action with a fake publisher: pick b copies variant B to latest.md, records the
// pick, and commits; neither then fails because the run is no longer pending.
func TestChooseWithPromotesVariant(t *testing.T) {
	m := feedbackModel(t)
	pub := &fakePub{}
	msg := chooseWith(m.cfg, choiceRunID, "b", pub)().(actionMsg)
	if msg.isErr {
		t.Fatalf("choose b failed: %s", msg.status)
	}
	latest, err := os.ReadFile(filepath.Join(m.cfg.WorkspaceDir, "output", "digest", "latest.md"))
	if err != nil || string(latest) != "variant B body\n" {
		t.Fatalf("latest.md = %q (%v), want variant B", latest, err)
	}
	rec, err := ledger.New(m.cfg.WorkspaceDir).Load(choiceRunID)
	if err != nil || rec.Choice != "b" {
		t.Fatalf("choice = %v (%v), want b", rec, err)
	}
	if len(pub.commits) != 1 || !strings.Contains(pub.commits[0], "choose") {
		t.Fatalf("expected one choose commit, got %v", pub.commits)
	}
	if again := chooseWith(m.cfg, choiceRunID, "neither", pub)().(actionMsg); !again.isErr {
		t.Fatal("a second pick on a settled run should fail")
	}
}

// TestRunsRowPendingMarkers: the runs list marks the pending pick with ? and the
// pending approval with !, leaves the plain run unmarked, and every row still
// fits the panel.
func TestRunsRowPendingMarkers(t *testing.T) {
	m := feedbackModel(t)
	m.focus = focusChat
	const w = 44
	view := m.viewRuns(w, 10)
	marks := map[string]string{
		shortRunID(choiceRunID):   markChoice,
		shortRunID(approvalRunID): markApproval,
		shortRunID(plainRunID):    " ",
	}
	for _, ln := range strings.Split(view, "\n") {
		for id, mark := range marks {
			i := strings.Index(ln, id)
			if i < 0 {
				continue
			}
			if !strings.HasSuffix(ln[:i], mark+" ") {
				t.Fatalf("row for %s should carry marker %q before the id: %q", id, mark, ln)
			}
			delete(marks, id)
		}
		if n := len([]rune(ln)); n > w {
			t.Fatalf("runs row is %d cols, wider than the %d-col panel: %q", n, w, ln)
		}
	}
	if len(marks) != 0 {
		t.Fatalf("rows not rendered: %v\n%s", marks, view)
	}
}

// TestRunDetailApprovalSection: the run-detail overlay shows an APPROVAL section
// with the prompt and ref when the run carries one, and none otherwise.
func TestRunDetailApprovalSection(t *testing.T) {
	m := feedbackModel(t)
	out := loadRunDetail(m.cfg, approvalRunID)
	for _, want := range []string{"APPROVAL", "pending", "proposal", approvalPR, "Merge the tuned prompt?"} {
		if !strings.Contains(out, want) {
			t.Fatalf("run detail should contain %q:\n%s", want, out)
		}
	}
	if strings.Contains(loadRunDetail(m.cfg, plainRunID), "APPROVAL") {
		t.Fatal("a run with no approval should have no APPROVAL section")
	}
}

// TestApprovalsOverlayAndSidebar: load() counts the one pending approval, the
// sidebar shows it, /approvals opens the overlay, and its loader lists the run.
func TestApprovalsOverlayAndSidebar(t *testing.T) {
	m := feedbackModel(t)
	if m.snap.pendingApprovals != 1 {
		t.Fatalf("pendingApprovals = %d, want 1", m.snap.pendingApprovals)
	}
	if side := m.viewSidebar(40, 20); !strings.Contains(side, "approvals: 1 pending") {
		t.Fatalf("sidebar should show the pending count:\n%s", side)
	}
	tm, _ := m.execSlash("/approvals")
	if got := tm.(model); got.activeOverlay != overlayApprovals {
		t.Fatalf("/approvals should open the approvals overlay, got %v", got.activeOverlay)
	}
	out := loadApprovals(m.cfg)
	for _, want := range []string{"1 pending", shortRunID(approvalRunID), "evolve", "Merge the tuned prompt?", approvalPR} {
		if !strings.Contains(out, want) {
			t.Fatalf("approvals overlay should contain %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "digest") {
		t.Fatalf("a pending pick is not a pending approval:\n%s", out)
	}
}

// TestApproveRejectAlwaysConfirm: /approve and /reject never fire directly; the
// prompt names the skill, prompt, and ref and says merge or close; y dispatches.
// A run with no pending approval is refused without a modal.
func TestApproveRejectAlwaysConfirm(t *testing.T) {
	m := feedbackModel(t)
	for _, tc := range []struct{ line, kind, verb string }{
		{"/approve " + shortRunID(approvalRunID), "approve", "merge the PR"},
		{"/reject " + shortRunID(approvalRunID), "reject", "close the PR"},
	} {
		tm, cmd := m.execSlash(tc.line)
		got := tm.(model)
		if !got.confirmActive || got.confirmKind != tc.kind || got.confirmArg != approvalRunID || cmd != nil || got.inflight != 0 {
			t.Fatalf("%s should only open the confirm; active=%v kind=%q", tc.line, got.confirmActive, got.confirmKind)
		}
		for _, want := range []string{"evolve", "Merge the tuned prompt?", approvalPR, tc.verb} {
			if !strings.Contains(got.confirmPrompt, want) {
				t.Fatalf("%s prompt should mention %q: %q", tc.line, want, got.confirmPrompt)
			}
		}
		tm, cmd = got.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
		got = tm.(model)
		if got.inflight != 1 || cmd == nil {
			t.Fatalf("confirming %s should dispatch; inflight=%d", tc.kind, got.inflight)
		}
	}
	// The selected run is the default target.
	sel := selectRun(t, m, approvalRunID)
	if tm, _ := sel.execSlash("/approve"); !tm.(model).confirmActive {
		t.Fatal("/approve with no id should target the selected run")
	}
	tm, cmd := m.execSlash("/approve " + shortRunID(plainRunID))
	if got := tm.(model); got.confirmActive || cmd != nil {
		t.Fatal("/approve on a run with no pending approval should be refused")
	}
}

// TestApproveWithMergesAndRejectCloses drives runner.Approve through the TUI
// action with a fake merger and publisher: approve merges the PR and commits.
func TestApproveWithMergesAndRejectCloses(t *testing.T) {
	m := feedbackModel(t)
	mg, pub := &fakeMerger{}, &fakePub{}
	msg := approveWith(m.cfg, approvalRunID, "approve", mg, pub)().(actionMsg)
	if msg.isErr || !strings.Contains(msg.status, "approved") {
		t.Fatalf("approve: %+v", msg)
	}
	if len(mg.merged) != 1 || mg.merged[0] != approvalPR || len(pub.commits) != 1 {
		t.Fatalf("approve should merge once and commit once; merged=%v commits=%v", mg.merged, pub.commits)
	}
	if again := approveWith(m.cfg, approvalRunID, "reject", mg, pub)().(actionMsg); !again.isErr {
		t.Fatal("rejecting an already-decided run should fail")
	}

	m2 := feedbackModel(t)
	mg2 := &fakeMerger{}
	msg = approveWith(m2.cfg, approvalRunID, "reject", mg2, &fakePub{})().(actionMsg)
	if msg.isErr || !strings.Contains(msg.status, "rejected") || len(mg2.closed) != 1 {
		t.Fatalf("reject should close the PR; msg=%+v closed=%v", msg, mg2.closed)
	}
}

// TestFeedbackPalette: the palette offers choose A/B/neither only on a pending
// pick and approve/reject only on a pending approval; choosing reject from the
// palette opens the confirm rather than firing.
func TestFeedbackPalette(t *testing.T) {
	m := selectRun(t, feedbackModel(t), choiceRunID)
	labels := paletteLabels(m.buildPalette())
	for _, want := range []string{"choose A on digest", "choose B on digest", "choose neither on digest"} {
		if !strings.Contains(labels, want) {
			t.Fatalf("palette should offer %q:\n%s", want, labels)
		}
	}
	if strings.Contains(labels, "approve ") {
		t.Fatalf("no approve item on a run without a pending approval:\n%s", labels)
	}

	m = selectRun(t, m, approvalRunID)
	labels = paletteLabels(m.buildPalette())
	if !strings.Contains(labels, "approve evolve") || !strings.Contains(labels, "reject evolve") || strings.Contains(labels, "choose A") {
		t.Fatalf("palette on a pending approval:\n%s", labels)
	}
	m.paletteOpen = true
	m.paletteItems = m.buildPalette()
	m.paletteInput = textinput.New()
	m.paletteInput.SetValue("reject evolve")
	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	got := tm.(model)
	if !got.confirmActive || got.confirmKind != "reject" || got.inflight != 0 || cmd != nil {
		t.Fatalf("palette reject should open the confirm; active=%v kind=%q inflight=%d", got.confirmActive, got.confirmKind, got.inflight)
	}

	m = selectRun(t, m, plainRunID)
	if items := m.feedbackPalette(); len(items) != 0 {
		t.Fatalf("a plain run should add no feedback items, got %+v", items)
	}
}

func paletteLabels(items []paletteItem) string {
	var out []string
	for _, it := range items {
		out = append(out, it.label)
	}
	return strings.Join(out, "\n")
}

// TestFeedbackAutocomplete: /choose suggests the picks then pending-pick runs,
// /approve suggests only pending-approval runs.
func TestFeedbackAutocomplete(t *testing.T) {
	m := feedbackModel(t)
	m.chatInput.SetValue("/choose n")
	if s := m.chatSuggestions(); len(s) != 1 || s[0].insert != "/choose neither" {
		t.Fatalf("/choose n: %+v", s)
	}
	m.chatInput.SetValue("/choose a ")
	if s := m.chatSuggestions(); len(s) != 1 || s[0].insert != "/choose a "+shortRunID(choiceRunID) {
		t.Fatalf("/choose a <id>: %+v", s)
	}
	m.chatInput.SetValue("/approve ")
	if s := m.chatSuggestions(); len(s) != 1 || s[0].insert != "/approve "+shortRunID(approvalRunID) {
		t.Fatalf("/approve <id>: %+v", s)
	}
}

// TestRankOverlay: /rank validates N and opens the overlay; the loader orders
// candidates by RISE and shows impact, total, skill, title, and var.
func TestRankOverlay(t *testing.T) {
	m := feedbackModel(t)
	if out := loadRank(m.cfg, "", 80); !strings.Contains(out, "no candidates") {
		t.Fatalf("empty rank should say so:\n%s", out)
	}
	ws := m.cfg.WorkspaceDir
	for _, c := range []rise.Candidate{
		{ID: "low", Title: "minor tidy", Score: rise.Score{Reach: 5, Impact: 5, StrategicFit: 5, Ease: 5}},
		{ID: "high", Title: "ship the launch post", Skill: "digest", Var: "launch", Score: rise.Score{Reach: 20, Impact: 25, StrategicFit: 20, Ease: 10}},
	} {
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(rise.CandidatesDir(ws), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rise.CandidatesDir(ws), c.ID+".json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out := loadRank(m.cfg, "", 80)
	hi, lo := strings.Index(out, "ship the launch post"), strings.Index(out, "minor tidy")
	if hi < 0 || lo < 0 || hi > lo {
		t.Fatalf("rank should list high before low:\n%s", out)
	}
	for _, want := range []string{"IMPACT", "10/10", "75", "digest", "var: launch"} {
		if !strings.Contains(out, want) {
			t.Fatalf("rank should contain %q:\n%s", want, out)
		}
	}
	if top := loadRank(m.cfg, "1", 80); strings.Contains(top, "minor tidy") {
		t.Fatalf("/rank 1 should show only the top candidate:\n%s", top)
	}
	tm, _ := m.execSlash("/rank 3")
	if got := tm.(model); got.activeOverlay != overlayRank || got.overlayArg != "3" {
		t.Fatalf("/rank 3 should open rank with arg 3; overlay=%v arg=%q", got.activeOverlay, got.overlayArg)
	}
	tm, _ = m.execSlash("/rank zero")
	if got := tm.(model); got.activeOverlay != overlayNone {
		t.Fatal("/rank with a bad N should print usage, not open the overlay")
	}
}

// TestProfileOverlay: /profile opens the overlay and the loader renders the
// same operator-signal summary as the CLI.
func TestProfileOverlay(t *testing.T) {
	m := feedbackModel(t)
	approveWith(m.cfg, approvalRunID, "approve", &fakeMerger{}, nil)()
	out := loadProfile(m.cfg, "")
	if !strings.Contains(out, "operator signals") || !strings.Contains(out, "approved=1") {
		t.Fatalf("profile should summarize the approval:\n%s", out)
	}
	tm, _ := m.execSlash("/profile 5")
	if got := tm.(model); got.activeOverlay != overlayProfile || got.overlayArg != "5" {
		t.Fatalf("/profile 5 should open profile; overlay=%v arg=%q", got.activeOverlay, got.overlayArg)
	}
}

// TestRecallOverlay: /recall titles the overlay with the query, and the loader
// finds a memory note, showing its workspace-relative path.
func TestRecallOverlay(t *testing.T) {
	m := feedbackModel(t)
	note := filepath.Join(m.cfg.WorkspaceDir, "memory", "topics", "zebra.md")
	if err := os.MkdirAll(filepath.Dir(note), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(note, []byte("# Zebra notes\n\nThe quagga stripes differ from the zebra.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := loadRecall(m.cfg, "quagga")
	if !strings.Contains(out, "Zebra notes") || !strings.Contains(out, filepath.Join("memory", "topics", "zebra.md")) {
		t.Fatalf("recall should find the note by relative path:\n%s", out)
	}
	if miss := loadRecall(m.cfg, "xylophonequux"); !strings.Contains(miss, "no matches") {
		t.Fatalf("recall miss should say so:\n%s", miss)
	}
	tm, _ := m.execSlash("/recall  quagga stripes")
	got := tm.(model)
	if got.activeOverlay != overlayRecall || got.overlayTitle != "recall - quagga stripes" || got.overlayArg != "quagga stripes" {
		t.Fatalf("/recall should open recall; overlay=%v title=%q", got.activeOverlay, got.overlayTitle)
	}
	tm, _ = m.execSlash("/recall")
	if tm.(model).activeOverlay != overlayNone {
		t.Fatal("/recall with no query should print usage")
	}
}

// With no model login the sidebar says how to sign in; a login clears it.
func TestSidebarSignInNote(t *testing.T) {
	m := feedbackModel(t)
	prev := hasAuth
	t.Cleanup(func() { hasAuth = prev })
	hasAuth = func(*config.File) bool { return false }
	tm, _ := m.update(signedInCmd(m.cfg)())
	m = tm.(model)
	if side := m.viewSidebar(40, 20); !strings.Contains(side, "not signed in: /login") {
		t.Fatalf("sidebar should say how to sign in:\n%s", side)
	}
	hasAuth = func(*config.File) bool { return true }
	tm, _ = m.update(signedInCmd(m.cfg)())
	if side := tm.(model).viewSidebar(40, 20); strings.Contains(side, "not signed in") {
		t.Fatalf("a login should clear the note:\n%s", side)
	}
}
