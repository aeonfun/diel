package tui

// Regressions from live PTY tests of the TUI: the footer status is never hidden
// behind the spinner or lost, it expires so the keybar returns, `?` opens a real
// multi-line key reference, and wrapped rows hang under their column.

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/help"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

func pinClock(t *testing.T, at time.Time) func(time.Time) {
	t.Helper()
	cur := at
	nowFunc = func() time.Time { return cur }
	t.Cleanup(func() { nowFunc = time.Now })
	return func(n time.Time) { cur = n }
}

func keyPress(s string) tea.KeyMsg {
	switch s {
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

func upd(t *testing.T, m model, msg tea.Msg) (model, tea.Cmd) {
	t.Helper()
	tm, cmd := m.Update(msg)
	return tm.(model), cmd
}

func plainLog(m model) string { return ansi.Strip(strings.Join(m.chatLog, "\n")) }

func TestFooterShowsStatusWhileWorking(t *testing.T) {
	m := model{inflight: 1, keys: defaultKeys(), helpModel: help.New(), showSidebar: true}
	m.status = "queued b (1 ahead)"
	footer := ansi.Strip(m.viewFooter(200))
	if !strings.Contains(footer, "working") || !strings.Contains(footer, "queued b (1 ahead)") {
		t.Fatalf("footer should show the spinner and the status together, got %q", footer)
	}
}

func TestFooterShowsStatusWhileQuitting(t *testing.T) {
	m := model{quitting: true, status: "cancelling settings turn - reverting..."}
	footer := ansi.Strip(m.viewFooter(200))
	if !strings.Contains(footer, "interrupting run") || !strings.Contains(footer, "cancelling settings turn - reverting...") {
		t.Fatalf("quit footer should show the indicator and the status, got %q", footer)
	}
	m.status = "interrupting run - settling..."
	if n := strings.Count(ansi.Strip(m.viewFooter(200)), "interrupting run"); n != 1 {
		t.Fatalf("the run-interrupt status should not repeat the indicator, got %d", n)
	}
}

func TestBusyAndErrorStatusesReachTranscript(t *testing.T) {
	m := model{}
	m, _ = upd(t, m, runBusyMsg{req: runReq{skill: "digest"}})
	if !strings.Contains(plainLog(m), "workspace busy - queued digest") {
		t.Fatalf("busy requeue should be in the transcript:\n%s", plainLog(m))
	}
	m.runQueue = nil // keep the next steps from pumping the requeued run
	m.inflight = 1
	m, _ = upd(t, m, actionMsg{status: BusyStatus})
	if !strings.Contains(plainLog(m), BusyStatus) {
		t.Fatalf("BusyStatus should be in the transcript:\n%s", plainLog(m))
	}
	m.inflight = 1
	m, _ = upd(t, m, actionMsg{status: "sync: boom", isErr: true})
	if !strings.Contains(plainLog(m), "sync: boom") {
		t.Fatalf("an error status should be in the transcript:\n%s", plainLog(m))
	}
	m.inflight = 1
	m, _ = upd(t, m, actionMsg{status: "synced"})
	if !strings.Contains(plainLog(m), "synced") {
		t.Fatalf("an action's success should be in the transcript too:\n%s", plainLog(m))
	}
	// queued while a run is in flight: status + transcript.
	m.runCancel = func() {}
	tm, _ := m.startOrQueueRun(runReq{skill: "heartbeat"})
	m = tm.(model)
	m.noteStatus(m.status, m.statusErr)
	if !strings.Contains(plainLog(m), "queued heartbeat (1 ahead)") {
		t.Fatalf("queued notice should be in the transcript:\n%s", plainLog(m))
	}
}

func TestStatusNotDuplicatedInTranscript(t *testing.T) {
	m := model{chatLog: []string{errStyle.Render("react: no run selected")}}
	m.noteStatus("react: no run selected", true)
	if len(m.chatLog) != 1 {
		t.Fatalf("duplicate status line appended: %q", m.chatLog)
	}
}

func TestStatusExpiresAndKeybarReturns(t *testing.T) {
	t0 := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	set := pinClock(t, t0)
	m := model{keys: defaultKeys(), helpModel: help.New(), showSidebar: true, focus: focusSkills, inflight: 1}
	m, _ = upd(t, m, actionMsg{status: "synced"})
	if !strings.Contains(ansi.Strip(m.viewFooter(200)), "synced") {
		t.Fatal("a fresh status should show in the footer")
	}
	set(t0.Add(statusTTL + time.Second))
	f := ansi.Strip(m.viewFooter(200))
	if strings.Contains(f, "synced") || !strings.Contains(f, "quit") {
		t.Fatalf("an expired status should give the footer back to the keybar, got %q", f)
	}

	set(t0)
	m.inflight = 1
	m, _ = upd(t, m, actionMsg{status: "sync: boom", isErr: true})
	set(t0.Add(statusTTL + time.Second))
	if !strings.Contains(ansi.Strip(m.viewFooter(200)), "sync: boom") {
		t.Fatal("an error should outlive the normal status ttl")
	}
	set(t0.Add(statusErrTTL + time.Second))
	if strings.Contains(ansi.Strip(m.viewFooter(200)), "sync: boom") {
		t.Fatal("an error should expire after statusErrTTL")
	}
}

func TestSameStatusRestartsClock(t *testing.T) {
	t0 := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	set := pinClock(t, t0)
	m := model{focus: focusRuns}
	m, _ = upd(t, m, tea.KeyMsg{Type: tea.KeyCtrlX})
	set(t0.Add(5 * time.Second))
	m, _ = upd(t, m, tea.KeyMsg{Type: tea.KeyCtrlX})
	if !m.statusAt.Equal(t0.Add(5 * time.Second)) {
		t.Fatalf("re-set status should restamp, got %v", m.statusAt)
	}
	// A message that does not touch the status keeps it and its clock.
	m, _ = upd(t, m, spinnerNoop{})
	if m.status != "no run in flight" || !m.statusAt.Equal(t0.Add(5*time.Second)) {
		t.Fatalf("an unrelated message must not clear or restamp the status: %q %v", m.status, m.statusAt)
	}
}

type spinnerNoop struct{}

func TestHelpKeyOpensMultilineOverlay(t *testing.T) {
	m := model{focus: focusSkills, keys: defaultKeys(), width: 80, height: 24}
	m, cmd := upd(t, m, keyPress("?"))
	if m.activeOverlay != overlayKeyHelp || cmd == nil {
		t.Fatalf("? should open the key help overlay, got %v", m.activeOverlay)
	}
	m, _ = upd(t, m, cmd())
	var sidebarRow, downRow int = -1, -1
	for i, ln := range strings.Split(ansi.Strip(m.overlayRaw), "\n") {
		if strings.Contains(ln, "ctrl+d") && strings.Contains(ln, "sidebar") {
			sidebarRow = i
		}
		if strings.Contains(ln, "down/j") {
			downRow = i
		}
	}
	if sidebarRow < 0 || downRow < 0 || sidebarRow == downRow {
		t.Fatalf("help should list bindings on separate rows:\n%s", ansi.Strip(m.overlayRaw))
	}
	m, _ = upd(t, m, keyPress("?"))
	if m.activeOverlay != overlayNone {
		t.Fatal("? should close the key help overlay")
	}
}

func TestWrapHangsUnderMarkedColumn(t *testing.T) {
	row := fmt.Sprintf("%-7s %-5d %-14s %s%s", "5/10", 42, "digest", hangMark, strings.Repeat("title words ", 12))
	out := wrapToWidth(row, 60)
	lines := strings.Split(out, "\n")
	if len(lines) < 2 {
		t.Fatalf("expected a wrap, got %q", out)
	}
	col := strings.Index(lines[0], "title")
	for _, ln := range lines[1:] {
		if lipgloss.Width(ln) > 60 {
			t.Fatalf("wrapped line too wide: %q", ln)
		}
		if strings.TrimLeft(ln, " ") == "" || len(ln)-len(strings.TrimLeft(ln, " ")) != col {
			t.Fatalf("continuation should hang at column %d, got %q", col, ln)
		}
	}
	if strings.Contains(out, hangMark) {
		t.Fatal("the hang mark must be stripped")
	}
	// A snippet indented by its renderer hangs under its own indent.
	snip := wrapToWidth("      "+strings.Repeat("snippet text ", 10), 40)
	for _, ln := range strings.Split(snip, "\n") {
		if !strings.HasPrefix(ln, "      ") {
			t.Fatalf("indented snippet should keep its indent on wrap: %q", ln)
		}
	}
}
