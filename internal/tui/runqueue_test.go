package tui

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
)

// TestStartOrQueueRunEnqueuesWhenBusy checks that launching a run while one is
// already in flight (runCancel set) parks the skill in the queue - deduped -
// rather than dispatching a second run.
func TestStartOrQueueRunEnqueuesWhenBusy(t *testing.T) {
	m := model{runCancel: func() {}}

	tm, cmd := m.startOrQueueRun(runReq{skill: "b"})
	m = tm.(model)
	if cmd != nil {
		t.Fatal("queuing a run should not return a command")
	}
	if m.runCancel == nil {
		t.Fatal("queuing must not clear the in-flight run's cancel")
	}
	if len(m.runQueue) != 1 || m.runQueue[0].skill != "b" {
		t.Fatalf("expected runQueue == [b], got %v", m.runQueue)
	}

	tm, _ = m.startOrQueueRun(runReq{skill: "b"})
	m = tm.(model)
	if len(m.runQueue) != 1 {
		t.Fatalf("a duplicate queue of the same skill must not double-add; got %v", m.runQueue)
	}
}

// TestRunBusyMsgUndoesAndRequeues drives the real Update() dispatch for the
// lock-race path: a runBusyMsg undoes the optimistic launch (inflight, runCancel,
// console) and requeues the skill at the front so the pump retries it.
func TestRunBusyMsgUndoesAndRequeues(t *testing.T) {
	m := model{inflight: 1, runCancel: func() {}, consoleActive: true}

	tm, _ := m.Update(runBusyMsg{req: runReq{skill: "a"}})
	m = tm.(model)
	if len(m.runQueue) == 0 || m.runQueue[0].skill != "a" {
		t.Fatalf("expected a requeued at the front, got %v", m.runQueue)
	}
	if m.runCancel != nil {
		t.Fatal("a busy attempt must clear runCancel")
	}
	if m.inflight != 0 {
		t.Fatalf("a busy attempt must undo the inflight increment, got %d", m.inflight)
	}
	if m.consoleActive {
		t.Fatal("a busy attempt must close the console it opened")
	}
	if !strings.Contains(m.status, "busy") {
		t.Fatalf("status should mention the busy workspace, got %q", m.status)
	}
}

// TestPumpQueueDrainsWhenFree checks that pumpQueue dispatches the head run when
// the lock is free, and is a no-op while a run is in flight. The returned run
// command is intentionally not executed.
func TestPumpQueueDrainsWhenFree(t *testing.T) {
	m := model{runQueue: []runReq{{skill: "a"}}}

	mm, cmd := m.pumpQueue()
	if cmd == nil {
		t.Fatal("pumpQueue should dispatch the queued run and return its command")
	}
	if mm.runCancel == nil {
		t.Fatal("dispatching a run must set runCancel")
	}
	if mm.inflight != 1 {
		t.Fatalf("dispatching a run must increment inflight, got %d", mm.inflight)
	}
	if len(mm.runQueue) != 0 {
		t.Fatalf("the dispatched run must leave the queue, got %v", mm.runQueue)
	}

	// With a run already in flight the pump does nothing and leaves the queue alone.
	busy := model{runCancel: func() {}, runQueue: []runReq{{skill: "a"}}}
	bm, bcmd := busy.pumpQueue()
	if bcmd != nil {
		t.Fatal("pumpQueue must not dispatch while a run is in flight")
	}
	if len(bm.runQueue) != 1 {
		t.Fatalf("a no-op pump must leave the queue unchanged, got %v", bm.runQueue)
	}
}

// TestTickMsgDrainsQueue drives the real Update() dispatch: a tickMsg while the
// lock is free starts the next queued run (the queue shrinks, runCancel is set).
// The returned run command is intentionally not executed.
func TestTickMsgDrainsQueue(t *testing.T) {
	m := model{runQueue: []runReq{{skill: "a"}}}

	tm, _ := m.Update(tickMsg(time.Time{}))
	m = tm.(model)
	if m.runCancel == nil {
		t.Fatal("a tick with a queued run and a free lock should dispatch it")
	}
	if len(m.runQueue) != 0 {
		t.Fatalf("draining the queue on tick should remove the run, got %v", m.runQueue)
	}
}

// writeCriticalWorkspace writes a minimal instance with one enabled skill at the
// given risk, so a model built on it resolves that risk the same way a run does.
func writeCriticalWorkspace(t *testing.T, root, name, risk string) *config.File {
	t.Helper()
	mustWrite(t, filepath.Join(root, "aeon.toml"),
		"version = 1\n[omp]\nbinary = \"omp\"\n[skills."+name+"]\nenabled = true\nrisk = \""+risk+"\"\n")
	mustWrite(t, filepath.Join(root, "skills", name, "skill.toml"),
		"name = \""+name+"\"\nwrite_scope = \"own-memory\"\nrisk = \""+risk+"\"\n")
	mustWrite(t, filepath.Join(root, "skills", name, "SKILL.md"), "# "+name+"\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// TestCriticalSkillPromptsConfirm pins issue #168: launching a critical skill
// from the dashboard opens the confirm modal instead of dispatching an
// unconfirmed run (which the runner would just skip). Confirming then relaunches
// it as a real, confirmed run.
func TestCriticalSkillPromptsConfirm(t *testing.T) {
	cfg := writeCriticalWorkspace(t, t.TempDir(), "critical-probe", "critical")
	m := model{cfg: cfg}

	tm, cmd := m.startOrQueueRun(runReq{skill: "critical-probe"})
	m = tm.(model)
	if !m.confirmActive || m.confirmKind != "run" || m.confirmArg != "critical-probe" {
		t.Fatalf("a critical skill must open the run-confirm modal, got active=%v kind=%q arg=%q", m.confirmActive, m.confirmKind, m.confirmArg)
	}
	if m.runCancel != nil {
		t.Fatal("no run may start before the operator confirms")
	}
	if cmd != nil {
		t.Fatal("opening the confirm modal must not dispatch a run command")
	}

	// Confirming relaunches with the grant: the run now dispatches (runCancel set,
	// modal cleared). The returned run command is intentionally not executed.
	tm, cmd = m.runConfirmed()
	m = tm.(model)
	if m.confirmActive {
		t.Fatal("confirming must close the modal")
	}
	if m.runCancel == nil || cmd == nil {
		t.Fatal("a confirmed critical run must dispatch")
	}
}

// TestCriticalConfirmPreservesVar pins that a var supplied when launching a
// critical skill survives the confirm round-trip (issue #166 x #168): the
// stashed request keeps the var, and confirming dispatches it rather than
// dropping the topic on the way through the modal.
func TestCriticalConfirmPreservesVar(t *testing.T) {
	cfg := writeCriticalWorkspace(t, t.TempDir(), "critical-probe", "critical")
	m := model{cfg: cfg}

	tm, _ := m.startOrQueueRun(runReq{skill: "critical-probe", varStr: "a topic", varSet: true})
	m = tm.(model)
	if !m.confirmActive || m.pendingRun.varStr != "a topic" || !m.pendingRun.varSet {
		t.Fatalf("the pending critical run must retain its var, got %+v", m.pendingRun)
	}

	tm, _ = m.runConfirmed()
	m = tm.(model)
	if m.pendingRun.varStr != "" {
		t.Fatalf("confirming must clear the pending run, got %+v", m.pendingRun)
	}
	if m.runCancel == nil {
		t.Fatal("a confirmed critical run must dispatch")
	}
}

// TestQueueCarriesConfirmAndVar pins that a granted confirmation and an operator
// var both survive the queue: enqueued while a run is in flight, and requeued by
// a lock-race runBusyMsg, the entry stays confirm=true with its var intact so it
// is neither re-skipped nor stripped of its topic when it finally dispatches.
func TestQueueCarriesConfirmAndVar(t *testing.T) {
	cfg := writeCriticalWorkspace(t, t.TempDir(), "critical-probe", "critical")
	m := model{cfg: cfg, runCancel: func() {}}

	tm, _ := m.startOrQueueRun(runReq{skill: "critical-probe", confirm: true, varStr: "topic", varSet: true})
	m = tm.(model)
	if len(m.runQueue) != 1 || !m.runQueue[0].confirm || m.runQueue[0].varStr != "topic" {
		t.Fatalf("a confirmed critical run queued while busy must keep confirm+var, got %+v", m.runQueue)
	}

	busy := model{inflight: 1, runCancel: func() {}, consoleActive: true}
	tm, _ = busy.Update(runBusyMsg{req: runReq{skill: "critical-probe", confirm: true, varStr: "topic", varSet: true}})
	busy = tm.(model)
	if len(busy.runQueue) != 1 || !busy.runQueue[0].confirm || busy.runQueue[0].varStr != "topic" {
		t.Fatalf("a lock-race requeue must preserve confirm+var, got %+v", busy.runQueue)
	}
}

// TestRawAfter checks the operator-var extraction keeps the raw trailing text
// (internal spacing preserved) and returns empty when no var was typed.
func TestRawAfter(t *testing.T) {
	cases := []struct {
		line string
		n    int
		want string
	}{
		{"/run digest autonomous agents", 2, "autonomous agents"},
		{"/run digest  a  b", 2, "a  b"},
		{"/run digest", 2, ""},
		{"/digest my topic", 1, "my topic"},
		{"/digest", 1, ""},
	}
	for _, c := range cases {
		if got := rawAfter(c.line, c.n); got != c.want {
			t.Errorf("rawAfter(%q, %d) = %q, want %q", c.line, c.n, got, c.want)
		}
	}
}
