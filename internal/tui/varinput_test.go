package tui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// TestVarInputSubmitEnqueuesWithVar pins issue #166's TUI input route: opening
// the var prompt for a skill and submitting a topic launches it with that var.
// The workspace is kept busy so the run enqueues, letting the test read the var
// off the queued request rather than executing the dispatched command.
func TestVarInputSubmitEnqueuesWithVar(t *testing.T) {
	cfg := writeCriticalWorkspace(t, t.TempDir(), "digest", "low")
	m := model{cfg: cfg, runCancel: func() {}}

	tm, _ := m.openVarInput("digest")
	m = tm.(model)
	if !m.varInputActive || m.varInputSkill != "digest" {
		t.Fatalf("openVarInput must arm the prompt for the skill, got active=%v skill=%q", m.varInputActive, m.varInputSkill)
	}
	m.varInput.SetValue("my topic")

	tm, _ = m.updateVarInput(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)
	if m.varInputActive {
		t.Fatal("submitting must close the var prompt")
	}
	if len(m.runQueue) != 1 {
		t.Fatalf("submitting while busy must enqueue the run, got %v", m.runQueue)
	}
	q := m.runQueue[0]
	if q.skill != "digest" || q.varStr != "my topic" || !q.varSet {
		t.Fatalf("the typed var must ride the run, got %+v", q)
	}
}

// TestVarInputEmptySubmitFallsBackToDefault: an empty (or whitespace-only) entry
// is not an explicit var, so varSet stays false and runner.Run uses the config
// default instead of clearing it.
func TestVarInputEmptySubmitFallsBackToDefault(t *testing.T) {
	cfg := writeCriticalWorkspace(t, t.TempDir(), "digest", "low")
	m := model{cfg: cfg, runCancel: func() {}}

	tm, _ := m.openVarInput("digest")
	m = tm.(model)
	m.varInput.SetValue("   ")

	tm, _ = m.updateVarInput(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)
	if len(m.runQueue) != 1 {
		t.Fatalf("expected one queued run, got %v", m.runQueue)
	}
	if m.runQueue[0].varSet {
		t.Fatalf("a blank entry must not count as an explicit var, got %+v", m.runQueue[0])
	}
}

// TestVarInputEscCancels: esc closes the prompt without launching anything.
func TestVarInputEscCancels(t *testing.T) {
	cfg := writeCriticalWorkspace(t, t.TempDir(), "digest", "low")
	m := model{cfg: cfg}

	tm, _ := m.openVarInput("digest")
	m = tm.(model)
	tm, cmd := m.updateVarInput(tea.KeyMsg{Type: tea.KeyEsc})
	m = tm.(model)
	if m.varInputActive {
		t.Fatal("esc must close the prompt")
	}
	if m.runCancel != nil || cmd != nil {
		t.Fatal("esc must not launch a run")
	}
	if len(m.runQueue) != 0 {
		t.Fatalf("esc must not enqueue anything, got %v", m.runQueue)
	}
}

// TestVarInputCtrlCQuits: ctrl+c quits like every other surface instead of
// cancelling the prompt, and launches nothing.
func TestVarInputCtrlCQuits(t *testing.T) {
	cfg := writeCriticalWorkspace(t, t.TempDir(), "digest", "low")
	m := model{cfg: cfg}

	tm, _ := m.openVarInput("digest")
	m = tm.(model)
	m.varInput.SetValue("some topic")
	tm, cmd := m.updateVarInput(tea.KeyMsg{Type: tea.KeyCtrlC})
	m = tm.(model)
	if !isQuit(cmd) {
		t.Fatal("ctrl+c in the var prompt must quit")
	}
	if m.runCancel != nil || len(m.runQueue) != 0 {
		t.Fatalf("ctrl+c must not launch or enqueue a run, got queue %v", m.runQueue)
	}
}

// TestVarInputCriticalStillConfirms: a critical skill launched through the var
// prompt still routes through the confirm gate, carrying the typed var on the
// pending run (issue #166 x #168 compose).
func TestVarInputCriticalStillConfirms(t *testing.T) {
	cfg := writeCriticalWorkspace(t, t.TempDir(), "critical-probe", "critical")
	m := model{cfg: cfg}

	tm, _ := m.openVarInput("critical-probe")
	m = tm.(model)
	m.varInput.SetValue("danger topic")

	tm, _ = m.updateVarInput(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)
	if !m.confirmActive || m.confirmKind != "run" {
		t.Fatalf("a critical skill launched via the var prompt must still confirm, got active=%v kind=%q", m.confirmActive, m.confirmKind)
	}
	if m.pendingRun.varStr != "danger topic" || !m.pendingRun.varSet {
		t.Fatalf("the pending confirmed run must keep the var, got %+v", m.pendingRun)
	}
	if m.runCancel != nil {
		t.Fatal("no run may start before the operator confirms")
	}
}
