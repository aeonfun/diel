package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aeonfun/aeon-next/internal/chat"
	"github.com/aeonfun/aeon-next/internal/computeruse"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/heartbeat"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/pack"
	"github.com/aeonfun/aeon-next/internal/runner"
)

// holdRunLock takes the workspace run lock the way a live run (TUI, daemon, or
// tick) would, and releases it when the test ends.
func holdRunLock(t *testing.T, ws string) func() {
	t.Helper()
	release, ok, err := runner.AcquireRunLock(ws, time.Now())
	if err != nil || !ok {
		t.Fatalf("could not take the run lock: ok=%v err=%v", ok, err)
	}
	t.Cleanup(release)
	return release
}

// lockHeld reports whether the workspace run lock directory exists.
func lockHeld(ws string) bool {
	_, err := os.Stat(filepath.Join(ws, ".aeon", "run.lock"))
	return err == nil
}

// TestWorkspaceWritesRefuseWhileRunHoldsLock: every TUI action that writes the
// workspace declines with BusyStatus while a run holds the lock, and leaves the
// workspace untouched - a run in flight would otherwise revert the write when it
// finishes (a merged PR whose ledger record flips back to pending, a toggle
// that silently un-toggles).
func TestWorkspaceWritesRefuseWhileRunHoldsLock(t *testing.T) {
	m := feedbackModel(t)
	cfg := m.cfg
	ws := cfg.WorkspaceDir
	aeon := filepath.Join(ws, "aeon.toml")
	aeonBefore, _ := os.ReadFile(aeon)
	holdRunLock(t, ws)

	pub, mg := &fakePub{}, &fakeMerger{}
	now := time.Now()
	cases := map[string]tea.Cmd{
		"react":            reactCmd(cfg, plainRunID, "up"),
		"choose":           chooseWith(cfg, choiceRunID, "a", pub),
		"approve":          approveWith(cfg, approvalRunID, "approve", mg, pub),
		"toggle":           toggleSkillCmd(cfg, "digest", "disable"),
		"intend":           addIntentionCmd(cfg, "an idea"),
		"intention-status": intentionStatusCmd(cfg, heartbeat.NewID("x", now), heartbeat.Done),
		"wake":             wakeSetCmd(cfg, now.Add(time.Hour), now, "test"),
		"source":           sourceSetCmd(cfg, "acme/aeon", "main"),
		"retry-outbox":     retryOutboxCmd(cfg),
		"retry-one":        retryOneOutboxCmd(cfg, "abc"),
		"pack-install":     installPackCmd(cfg, packInstallReq{name: "research", src: filepath.Join(ws, "no-such-pack")}),
		"pack-remove":      removePackCmd(cfg, pack.Entry{Name: "research"}),
		"pack-verify":      verifyPackCmd(cfg, "research"),
		"sync":             syncCmd(cfg),
	}
	for name, cmd := range cases {
		a, ok := cmd().(actionMsg)
		if !ok || a.status != BusyStatus || a.isErr {
			t.Errorf("%s under a held lock = %+v, want %q", name, a, BusyStatus)
		}
	}
	if len(pub.commits) != 0 || len(mg.merged) != 0 {
		t.Fatalf("nothing may be committed or merged while busy: commits %v merged %v", pub.commits, mg.merged)
	}
	if rec, _ := ledger.New(ws).Load(approvalRunID); rec.Approval.State != ledger.ApprovalPending {
		t.Fatalf("approval state = %s, want still pending", rec.Approval.State)
	}
	if rec, _ := ledger.New(ws).Load(choiceRunID); rec.Choice != "pending" {
		t.Fatalf("choice = %s, want still pending", rec.Choice)
	}
	if after, _ := os.ReadFile(aeon); string(after) != string(aeonBefore) {
		t.Fatal("aeon.toml changed while a run held the lock")
	}
	if list, _ := heartbeat.List(ws); len(list) != 0 {
		t.Fatalf("intention stored while busy: %+v", list)
	}
	if _, ok, _ := heartbeat.Next(ws); ok {
		t.Fatal("wake scheduled while busy")
	}
}

// TestLockedActionRunsAndReleases: with the lock free the body runs while the
// lock is held (so a run cannot start mid-write), then the lock is released.
func TestLockedActionRunsAndReleases(t *testing.T) {
	ws := t.TempDir()
	heldDuring := false
	msg := LockedAction(ws, func() tea.Msg {
		heldDuring = lockHeld(ws)
		return actionMsg{status: "done"}
	})()
	if a := msg.(actionMsg); a.status != "done" || !heldDuring {
		t.Fatalf("body result %+v, lock held during body %v", a, heldDuring)
	}
	if lockHeld(ws) {
		t.Fatal("LockedAction must release the lock when the body returns")
	}
}

// TestComputeStopIgnoresRunLock: the emergency stop is a kill switch; it must
// land while a (computer-use) run holds the lock, never refused or delayed.
func TestComputeStopIgnoresRunLock(t *testing.T) {
	m := newReactModel(t)
	ws := m.cfg.WorkspaceDir
	holdRunLock(t, ws)
	m, cmd := opsSlash(m, "/compute stop")
	if a := opsOneAction(t, cmd); a.isErr || a.status == BusyStatus || !computeruse.Stopped(ws) {
		t.Fatalf("stop under a held lock = %+v, stopped %v", a, computeruse.Stopped(ws))
	}
	// The palette item takes the same unlocked path.
	if cmd := m.dispatchPalette(context.Background(), paletteItem{kind: "cu-stop"}); cmd == nil {
		t.Fatal("palette cu-stop should dispatch")
	} else if a := cmd().(actionMsg); a.status == BusyStatus {
		t.Fatalf("palette stop refused by the lock: %+v", a)
	}
}

// countingStreamer is a fake omp that counts turns and records whether the
// workspace run lock was held while the turn ran.
type countingStreamer struct {
	ws       string
	calls    atomic.Int32
	lockSeen atomic.Bool
}

func (s *countingStreamer) Stream(ctx context.Context, req omp.StreamRequest, emit func(omp.StreamEvent)) (omp.Result, error) {
	s.calls.Add(1)
	s.lockSeen.Store(lockHeld(s.ws))
	return omp.Result{}, nil
}

// TestChatRefusedWhileRunHoldsLock: a settings turn snapshots and reverts like a
// run, so it must not overlap one. With the lock held the turn is refused before
// omp is called, says so, and hands the message back; with the lock free the
// turn runs holding the lock, so a run cannot start under it either.
func TestChatRefusedWhileRunHoldsLock(t *testing.T) {
	m := newChatModel(t)
	ws := m.cfg.WorkspaceDir
	fs := &countingStreamer{ws: ws}
	m.chatSession = chat.New(m.cfg, fs, gitpub.Git{})

	release := holdRunLock(t, ws)
	m = sendMsg(t, m, "enable digest")
	if n := fs.calls.Load(); n != 0 {
		t.Fatalf("omp called %d times while a run held the lock", n)
	}
	last := m.chatLog[len(m.chatLog)-1]
	if !strings.Contains(last, "not sent") || !strings.Contains(last, "workspace busy") {
		t.Fatalf("refusal line = %q", last)
	}
	if m.chatInput.Value() != "enable digest" || m.chatStreaming {
		t.Fatalf("refused text should return to the input; input %q streaming %v", m.chatInput.Value(), m.chatStreaming)
	}

	release()
	m.chatInput.SetValue("")
	m = sendMsg(t, m, "enable digest")
	if fs.calls.Load() != 1 || !fs.lockSeen.Load() {
		t.Fatalf("turn with the lock free: calls %d, lock held during turn %v", fs.calls.Load(), fs.lockSeen.Load())
	}
	if lockHeld(ws) {
		t.Fatal("the chat turn must release the lock when it settles")
	}
}

// TestReconcileIsTrackedAndLocked: a confirmed reconcile is a tracked op (it owns
// runCancel, so the pump waits on it), refuses while another run is tracked, and
// declines with the busy status (settling the op) when the lock is held.
func TestReconcileIsTrackedAndLocked(t *testing.T) {
	m := newReactModel(t)
	tm, _ := m.askConfirm("reconcile", "", reconcilePrompt)
	m = tm.(model)
	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = tm.(model)
	if m.runCancel == nil || m.inflight != 1 || cmd == nil {
		t.Fatalf("reconcile should be tracked; runCancel set %v inflight %d", m.runCancel != nil, m.inflight)
	}

	// A queued run waits for it: the tick pump sees runCancel and holds off.
	m.runQueue = []runReq{{skill: "digest"}}
	tm, _ = m.Update(tickMsg(time.Now()))
	m = tm.(model)
	if len(m.runQueue) != 1 {
		t.Fatalf("pump started a queued run during reconcile: queue %v", m.runQueue)
	}

	// A second reconcile while one is tracked is refused.
	mm, cmd2 := m.startReconcile()
	if cmd2 != nil || !strings.Contains(mm.(model).status, "busy") {
		t.Fatalf("reconcile during a tracked op should report busy, got %q", mm.(model).status)
	}

	// Under a held lock the dispatched reconcile declines and settles the op.
	holdRunLock(t, m.cfg.WorkspaceDir)
	var got actionMsg
	for _, a := range opsActions(cmd) {
		got = a
	}
	if got.status != BusyStatus || !got.settlesRun {
		t.Fatalf("reconcile under a held lock = %+v, want busy + settlesRun", got)
	}
}

// TestSettledRunClearsCancelDespiteOtherOps: the message that settles the run
// clears runCancel even while another op (a reaction) is still in flight, so
// the pump and /tick do not stay stuck on a stale cancel; the unrelated op's
// message does not clear a live run's cancel.
func TestSettledRunClearsCancelDespiteOtherOps(t *testing.T) {
	m := model{runCancel: func() {}, inflight: 2}
	tm, _ := m.Update(actionMsg{status: "reacted up"})
	m = tm.(model)
	if m.runCancel == nil || m.inflight != 1 {
		t.Fatalf("an unrelated op must not clear the run's cancel; runCancel %v inflight %d", m.runCancel != nil, m.inflight)
	}

	m = model{runCancel: func() {}, inflight: 2}
	tm, _ = m.Update(actionMsg{status: "digest completed", settlesRun: true})
	m = tm.(model)
	if m.runCancel != nil || m.inflight != 1 {
		t.Fatalf("the settling message must clear runCancel; runCancel %v inflight %d", m.runCancel != nil, m.inflight)
	}
	mm, _ := m.startTick()
	if strings.Contains(mm.(model).status, "busy") {
		t.Fatal("/tick still sees a stale in-flight run after it settled")
	}
}

// TestDeferredQuitWaitsForAllOps: a quit that interrupted a run exits only once
// the run has settled AND no other op is in flight, and never starts a queued
// run in between.
func TestDeferredQuitWaitsForAllOps(t *testing.T) {
	m := newReactModel(t) // a real config, so the post-action reload cmd can run
	m.runCancel, m.inflight, m.runQueue = func() {}, 2, []runReq{{skill: "digest"}}
	tm, _ := m.quitOrInterrupt()
	m = tm.(model)
	tm, cmd := m.Update(actionMsg{status: "digest cancelled", settlesRun: true})
	m = tm.(model)
	if len(m.runQueue) != 1 || m.runCancel != nil || !m.quitting {
		t.Fatalf("settling the run mid-quit must not pump; queue %v runCancel %v", m.runQueue, m.runCancel != nil)
	}
	if cmd != nil {
		if _, ok := cmd().(tea.QuitMsg); ok {
			t.Fatal("quit fired while another op was still in flight")
		}
	}
	tm, cmd = m.Update(actionMsg{status: "reacted up"})
	if cmd == nil {
		t.Fatal("quit should fire once the last op settles")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok || tm.(model).inflight != 0 {
		t.Fatal("quit should fire once the last op settles")
	}
}

// TestSettlingMarksEveryExit: settling tags the op's actionMsg whatever path it
// returned by, and leaves other messages (a lock-race runBusyMsg) alone.
func TestSettlingMarksEveryExit(t *testing.T) {
	a := settling(func() tea.Msg { return actionMsg{status: "x", isErr: true} })().(actionMsg)
	if !a.settlesRun || !a.isErr {
		t.Fatalf("settling lost fields or the mark: %+v", a)
	}
	if _, ok := settling(func() tea.Msg { return runBusyMsg{} })().(runBusyMsg); !ok {
		t.Fatal("settling must pass a runBusyMsg through")
	}
}

// TestChoosePaletteConfirms: the palette's choose A / B go through the confirm
// (they commit, push, and overwrite latest.md) and never dispatch directly.
func TestChoosePaletteConfirms(t *testing.T) {
	m := selectRun(t, feedbackModel(t), choiceRunID)
	for _, kind := range []string{"choose-a", "choose-b"} {
		if cmd := m.dispatchPalette(context.Background(), paletteItem{kind: kind, arg: choiceRunID}); cmd != nil {
			t.Fatalf("%s must not dispatch without a confirm", kind)
		}
		mm, cmd, ok := m.feedbackPaletteSelect(paletteItem{kind: kind, arg: choiceRunID})
		got := mm.(model)
		if !ok || cmd != nil || !got.confirmActive || got.confirmKind != kind {
			t.Fatalf("%s should open the confirm; ok %v active %v kind %q", kind, ok, got.confirmActive, got.confirmKind)
		}
		if !strings.Contains(got.confirmPrompt, shortRunID(choiceRunID)) || !strings.Contains(got.confirmPrompt, "latest.md") {
			t.Fatalf("%s prompt = %q", kind, got.confirmPrompt)
		}
	}
}

// TestRunRefNoSubstringMatch: a reference is an exact id, an exact short handle,
// or a UNIQUE prefix of one - never a substring - so `/choose a 12` cannot land on
// a run whose timestamp happens to contain "12". Ambiguity is reported.
func TestRunRefNoSubstringMatch(t *testing.T) {
	m := model{snap: snapshot{runs: []*ledger.Record{
		{ID: "run_20260912T121212Z_digest_aaaaaa", Skill: "digest"}, // newer, "12" all over the timestamp
		{ID: "run_20260911T101010Z_digest_12abcd", Skill: "digest"},
		{ID: "run_20260910T090000Z_evolve_ffff12", Skill: "evolve"}, // ends in 12
	}}}
	if r := m.runRef("12"); r == nil || r.ID != "run_20260911T101010Z_digest_12abcd" {
		t.Fatalf("runRef(12) = %v, want the run whose handle starts with 12", r)
	}
	for _, ref := range []string{"T1212", "digest", "0912", "ff12"} {
		if r := m.runRef(ref); r != nil {
			t.Fatalf("runRef(%q) matched %s by substring/suffix", ref, r.ID)
		}
	}
	if r := m.runRef("run_20260910"); r == nil || r.Skill != "evolve" {
		t.Fatalf("unique full-id prefix should resolve, got %v", r)
	}

	m.snap.runs = append(m.snap.runs, &ledger.Record{ID: "run_20260909T000000Z_digest_12ffff", Skill: "digest"})
	if r := m.runRef("12"); r != nil {
		t.Fatalf("ambiguous prefix resolved to %s", r.ID)
	}
	if _, err := m.resolveRun("12"); err == nil || !strings.Contains(err.Error(), "ambiguous run id") ||
		!strings.Contains(err.Error(), "12abcd") || !strings.Contains(err.Error(), "12ffff") {
		t.Fatalf("ambiguity error should list candidates, got %v", err)
	}
	m.chatInput.SetValue("")
	tm, _ := m.execSlash("/detail 12")
	if last := tm.(model).chatLog[len(tm.(model).chatLog)-1]; !strings.Contains(last, "ambiguous run id") {
		t.Fatalf("/detail 12 should print the ambiguity, got %q", last)
	}
}

// TestSourceSetForms: /source set accepts the CLI's --ref form, --ref=, and the
// positional ref; rejects a bad ref before any write; and confirms first.
func TestSourceSetForms(t *testing.T) {
	for _, c := range []struct {
		args      []string
		repo, ref string
		bad       bool
	}{
		{args: []string{"acme/x"}, repo: "acme/x"},
		{args: []string{"acme/x", "--ref", "v1"}, repo: "acme/x", ref: "v1"},
		{args: []string{"acme/x", "--ref=release/1"}, repo: "acme/x", ref: "release/1"},
		{args: []string{"acme/x", "main"}, repo: "acme/x", ref: "main"},
		{args: []string{"acme/x", "--ref"}, bad: true},
		{args: []string{"acme/x", "a..b"}, bad: true},
		{args: []string{"acme/x", "--ref", "-x"}, bad: true},
		{args: []string{"acme/x", "a", "b"}, bad: true},
		{args: []string{"not-a-slug"}, bad: true},
	} {
		repo, ref, err := parseSourceSet(c.args)
		if c.bad != (err != nil) || repo != c.repo || ref != c.ref {
			t.Errorf("parseSourceSet(%v) = %q %q %v", c.args, repo, ref, err)
		}
	}

	m := newReactModel(t)
	aeon := filepath.Join(m.cfg.WorkspaceDir, "aeon.toml")
	before, _ := os.ReadFile(aeon)
	m, cmd := opsSlash(m, "/source set acme/x --ref bad..ref")
	if cmd != nil || m.confirmActive || !strings.Contains(opsLastLog(m), "invalid ref") {
		t.Fatalf("bad ref should print an error; last %q", opsLastLog(m))
	}
	m, cmd = opsSlash(m, "/source set acme/x --ref v2")
	if cmd != nil || !m.confirmActive || m.confirmKind != "source-set" || m.confirmArg != "acme/x v2" {
		t.Fatalf("set should confirm; active %v kind %q arg %q", m.confirmActive, m.confirmKind, m.confirmArg)
	}
	if after, _ := os.ReadFile(aeon); string(after) != string(before) {
		t.Fatal("aeon.toml written before the confirm")
	}
}

// TestQueueDedupeSaysSo: a repeat launch of an already-queued skill is not
// dropped silently, and when its flags differ the status says the queued
// request keeps its own.
func TestQueueDedupeSaysSo(t *testing.T) {
	m := model{runCancel: func() {}, runQueue: []runReq{{skill: "digest"}}}
	tm, _ := m.startOrQueueRun(runReq{skill: "digest"})
	if st := tm.(model).status; st != "digest already queued" {
		t.Fatalf("same-flags dedupe status = %q", st)
	}
	tm, _ = m.startOrQueueRun(runReq{skill: "digest", noGit: true})
	got := tm.(model)
	if !strings.Contains(got.status, "already queued") || !strings.Contains(got.status, "keeps its flags") || len(got.runQueue) != 1 {
		t.Fatalf("differing-flags dedupe status = %q queue %v", got.status, got.runQueue)
	}
}

// TestRunFlagAfterVarWarns: `/run x topic --no-git` runs with a var of
// "topic --no-git" (flags come first); the transcript says so. An explicit --
// means the text is meant as the var, so no warning then.
func TestRunFlagAfterVarWarns(t *testing.T) {
	m := newReactModel(t)
	m.snap = load(m.cfg)
	m.skillByName("digest").Enabled = true // a disabled skill would ask first
	m.runCancel = func() {}                // queue rather than launch a real run
	m, _ = opsSlash(m, "/run digest topic --no-git")
	if len(m.runQueue) != 1 || m.runQueue[0].varStr != "topic --no-git" || m.runQueue[0].noGit {
		t.Fatalf("queued req = %+v", m.runQueue)
	}
	found := false
	for _, ln := range m.chatLog {
		if strings.Contains(ln, "--no-git after the var is part of the var") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no trailing-flag warning in %q", m.chatLog)
	}

	m2 := newReactModel(t)
	m2.snap = load(m2.cfg)
	m2.runCancel = func() {}
	m2, _ = opsSlash(m2, "/run digest -- topic --no-git")
	for _, ln := range m2.chatLog {
		if strings.Contains(ln, "part of the var") {
			t.Fatal("an explicit -- should not warn")
		}
	}
}

// TestTraceAcceptsReport: --report (the CLI's flag for the view the TUI shows by
// default) is accepted as a no-op; --brief still switches.
func TestTraceAcceptsReport(t *testing.T) {
	m := idRefModel()
	tm, _ := m.execSlash("/trace a1b2c3 --report")
	if got := tm.(model); got.activeOverlay != overlayTrace {
		t.Fatalf("/trace --report overlay = %v, want the report trace", got.activeOverlay)
	}
	tm, _ = idRefModel().execSlash("/trace --brief a1b2c3")
	if got := tm.(model); got.activeOverlay != overlayTraceBrief {
		t.Fatalf("/trace --brief overlay = %v", got.activeOverlay)
	}
}

// TestWakeLinesSingleRead: the /wake renderer derives "due now" from the one
// read it is given, the way heartbeat.Due would.
func TestWakeLinesSingleRead(t *testing.T) {
	now := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	future := heartbeat.NextWake{At: now.Add(time.Hour), Requested: now.Add(time.Hour)}
	if got := strings.Join(wakeLines(future, true, nil, now, ""), "\n"); !strings.Contains(got, "due now    false") {
		t.Fatalf("future wake should not be due:\n%s", got)
	}
	if got := strings.Join(wakeLines(heartbeat.NextWake{}, false, nil, now, "heartbeat loop disabled"), "\n"); !strings.Contains(got, "due now: false; heartbeat loop disabled") {
		t.Fatalf("a loop that is off is never due now:\n%s", got)
	}
	if got := strings.Join(wakeLines(heartbeat.NextWake{}, false, nil, now, ""), "\n"); !strings.Contains(got, "due now: true") {
		t.Fatalf("no wake scheduled should be due:\n%s", got)
	}
}
