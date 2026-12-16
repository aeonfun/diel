package tui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// windowOffset keeps the selection on screen (issue #148): a fixed window anchored
// at 0 let the palette / autocomplete cursor walk off the bottom and lose its marker.
func TestWindowOffset(t *testing.T) {
	cases := []struct{ cursor, capacity, want int }{
		{0, 6, 0},  // top
		{5, 6, 0},  // last visible row, no scroll yet
		{6, 6, 1},  // one past the window: scroll by one
		{10, 6, 5}, // keep the selection as the bottom row
		{3, 1, 3},  // tiny window still follows the cursor
		{2, 0, 0},  // degenerate capacity never panics
	}
	for _, c := range cases {
		if got := windowOffset(c.cursor, c.capacity); got != c.want {
			t.Errorf("windowOffset(%d, %d) = %d, want %d", c.cursor, c.capacity, got, c.want)
		}
	}
}

// ctrl+c must quit from the output viewer and detail/trace overlays (issue #141):
// those handlers ran before the global quit switch and swallowed the key.
func TestCtrlCQuitsOutputAndOverlay(t *testing.T) {
	mo := model{outputOpen: true}
	if _, cmd := mo.updateOutput(tea.KeyMsg{Type: tea.KeyCtrlC}); !isQuit(cmd) {
		t.Fatal("ctrl+c in the output viewer did not quit")
	}
	mv := model{activeOverlay: overlayRunDetail}
	if _, cmd := mv.updateOverlay(tea.KeyMsg{Type: tea.KeyCtrlC}); !isQuit(cmd) {
		t.Fatal("ctrl+c in a detail overlay did not quit")
	}
}

// ctrl+c in every full-body view must interrupt an in-flight run before quitting,
// the same as the dashboard's quit key. The run console opens on every manual
// run, so a bare tea.Quit there exited mid-run without cancelling it, leaving omp
// running on its own and the ledger record stuck at "running".
func TestCtrlCInterruptsRunFromEveryView(t *testing.T) {
	views := []struct {
		name   string
		m      model
		update func(model, tea.KeyMsg) (tea.Model, tea.Cmd)
	}{
		{"console", model{consoleActive: true}, model.updateConsole},
		{"output", model{outputOpen: true}, model.updateOutput},
		{"overlay", model{activeOverlay: overlayRunDetail}, model.updateOverlay},
		{"overlay filter", model{activeOverlay: overlayRunDetail, overlayFiltering: true}, model.updateOverlay},
		{"wizard", model{wizardActive: true}, model.updateWizard},
	}
	ctrlC := tea.KeyMsg{Type: tea.KeyCtrlC}
	for _, v := range views {
		if _, cmd := v.update(v.m, ctrlC); !isQuit(cmd) {
			t.Errorf("%s: ctrl+c with no run in flight should exit immediately", v.name)
		}

		cancelled := false
		busy := v.m
		busy.inflight = 1
		busy.runCancel = func() { cancelled = true }
		nm, cmd := v.update(busy, ctrlC)
		if isQuit(cmd) {
			t.Errorf("%s: ctrl+c mid-run exited before the run settled", v.name)
		}
		if !cancelled {
			t.Errorf("%s: ctrl+c mid-run did not cancel the run", v.name)
		}
		if !nm.(model).quitting {
			t.Errorf("%s: ctrl+c mid-run did not defer the quit", v.name)
		}
	}
}

// A busy-rejected second run settles one actionMsg while the first is still
// running; the in-flight counter must stay positive so the working indicator does
// not vanish (issue #143).
func TestActionMsgKeepsInflightWhileConcurrent(t *testing.T) {
	m := model{inflight: 2}
	nm, _ := m.Update(actionMsg{status: "run: workspace busy", isErr: true})
	if got := nm.(model).inflight; got != 1 {
		t.Fatalf("inflight = %d, want 1 (one op settled, one still running)", got)
	}
}

// quitOrInterrupt exits immediately when nothing runs, but defers the quit and
// cancels the run when one is in flight (issue #145), so the run settles a terminal
// record instead of being abandoned as a ghost "running" entry.
func TestQuitOrInterrupt(t *testing.T) {
	if _, cmd := (model{}).quitOrInterrupt(); !isQuit(cmd) {
		t.Fatal("quit with no run in flight should exit immediately")
	}

	cancelled := false
	m := model{inflight: 1, runCancel: func() { cancelled = true }}
	nm, cmd := m.quitOrInterrupt()
	if cmd != nil {
		t.Fatal("quit mid-run should defer, not exit immediately")
	}
	mm := nm.(model)
	if !cancelled {
		t.Fatal("quit mid-run did not cancel the run")
	}
	if !mm.quitting {
		t.Fatal("quitting flag not set")
	}
	if mm.runCancel != nil {
		t.Fatal("runCancel not cleared after firing")
	}

	// The deferred quit fires once the run's actionMsg lands and inflight hits 0.
	done, cmd := mm.Update(actionMsg{status: "cancelled"})
	if !isQuit(cmd) {
		t.Fatal("deferred quit did not fire when the last run settled")
	}
	if done.(model).inflight != 0 {
		t.Fatal("inflight not drained")
	}
}

func isQuit(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}
