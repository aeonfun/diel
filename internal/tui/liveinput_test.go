package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/aeonfun/aeon-next/internal/chat"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/heartbeat"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/runner"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// These tests pin the input-handling bugs a real-PTY run of the TUI found:
// quitting under a settings turn, enter auto-picking popup rows, typed words
// acting as keys, esc leaving chat onto a runnable skill list, the palette, and
// a launched /run missing from the saved transcript.

// blockingStreamer stands in for an omp turn that is still working: it makes an
// out-of-scope write, signals started, then blocks until the turn is cancelled
// and returns the error a SIGKILLed omp leaves.
type blockingStreamer struct {
	started chan struct{}
}

func (b blockingStreamer) Stream(ctx context.Context, req omp.StreamRequest, emit func(omp.StreamEvent)) (omp.Result, error) {
	_ = os.WriteFile(filepath.Join(req.Workspace, "STRAY.md"), []byte("late write"), 0o644)
	close(b.started)
	<-ctx.Done()
	return omp.Result{ExitCode: -1}, errors.New("omp exit -1: signal: killed")
}

// startBlockingTurn sends a plain message over a blockingStreamer and waits
// until omp is "running", so the turn holds the lock and has written.
func startBlockingTurn(t *testing.T) model {
	t.Helper()
	m := newChatModel(t)
	started := make(chan struct{})
	m.chatSession = chat.New(m.cfg, blockingStreamer{started: started}, gitpub.Git{})
	m = typeText(m, "make it daily")
	tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("turn never started")
	}
	return m
}

// typeText types s one key at a time, the way a person does.
func typeText(m model, s string) model {
	for _, r := range s {
		msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}
		if r == ' ' {
			msg = tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}
		}
		tm, _ := m.Update(msg)
		m = tm.(model)
	}
	return m
}

// burst feeds s the way bubbletea reports input that arrived in one read: one
// multi-rune KeyRunes per word, with spaces as their own KeySpace.
func burst(m model, s string) model {
	for i, w := range strings.Split(s, " ") {
		if i > 0 {
			tm, _ := m.Update(tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}})
			m = tm.(model)
		}
		if w == "" {
			continue
		}
		tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(w)})
		m = tm.(model)
	}
	return m
}

func transcript(m model) string { return ansi.Strip(strings.Join(m.chatLog, "\n")) }

// idRefChat is idRefModel with the chat input focused, so typed keys land.
func idRefChat() model {
	m := idRefModel()
	m.chatInput.Focus()
	return m
}

// TestCtrlCDuringChatTurnWaitsForRevert: ctrl+c mid-turn must not quit on the
// spot. It cancels the turn and quits only once the turn has settled, by which
// time the out-of-scope write is reverted and the run lock is free.
func TestCtrlCDuringChatTurnWaitsForRevert(t *testing.T) {
	m := startBlockingTurn(t)
	ws := m.cfg.WorkspaceDir

	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	m = tm.(model)
	if isQuit(cmd) {
		t.Fatal("ctrl+c mid-turn quit immediately, abandoning omp and the revert")
	}
	if !m.quitting || !m.chatStreaming {
		t.Fatalf("ctrl+c should defer the quit until the turn settles (quitting=%v streaming=%v)", m.quitting, m.chatStreaming)
	}

	done := waitForDone(t, m.chatEvents)
	tm, cmd = m.Update(done)
	m = tm.(model)
	if !isQuit(cmd) {
		t.Fatal("the deferred quit should fire once the turn has settled")
	}
	if _, err := os.Stat(filepath.Join(ws, "STRAY.md")); !os.IsNotExist(err) {
		t.Fatalf("the cancelled turn's out-of-scope write was not reverted (stat err %v)", err)
	}
	release, ok, err := runner.AcquireRunLock(ws, time.Now())
	if err != nil || !ok {
		t.Fatalf("run lock still held after the turn settled (ok=%v err=%v)", ok, err)
	}
	release()
	if got := transcript(m); !strings.Contains(got, "turn cancelled") || strings.Contains(got, "signal: killed") {
		t.Fatalf("a cancelled turn should read \"turn cancelled\", got:\n%s", got)
	}
}

// TestQuitCommandDuringChatTurn: /quit typed mid-turn takes the same path.
func TestQuitCommandDuringChatTurn(t *testing.T) {
	m := startBlockingTurn(t)
	m = typeText(m, "/quit")
	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)
	if isQuit(cmd) || !m.quitting {
		t.Fatalf("/quit mid-turn should cancel and defer the quit (quit=%v quitting=%v)", isQuit(cmd), m.quitting)
	}
	tm, cmd = m.Update(waitForDone(t, m.chatEvents))
	if !isQuit(cmd) {
		t.Fatal("/quit should exit once the turn has settled")
	}
}

// TestEscMidTurnOnlyCancels: esc during a turn cancels it but keeps chat focus,
// and the settle says "turn cancelled", not the SIGKILL error.
func TestEscMidTurnOnlyCancels(t *testing.T) {
	m := startBlockingTurn(t)
	tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = tm.(model)
	if m.focus != focusChat {
		t.Fatal("esc mid-turn should stay in chat")
	}
	if m.quitting {
		t.Fatal("esc mid-turn must not quit")
	}
	tm, cmd := m.Update(waitForDone(t, m.chatEvents))
	m = tm.(model)
	if isQuit(cmd) {
		t.Fatal("a cancelled turn must not quit the TUI")
	}
	got := transcript(m)
	if !strings.Contains(got, "turn cancelled") || strings.Contains(got, "turn error") {
		t.Fatalf("esc mid-turn should read \"turn cancelled\", got:\n%s", got)
	}
}

// TestEnterRunsOptionalArgCommandAsTyped: enter on a complete command whose
// argument is optional runs it bare instead of completing "/status " and
// leaving a popup whose first row the next enter would pick.
func TestEnterRunsOptionalArgCommandAsTyped(t *testing.T) {
	m := idRefChat()
	m = typeText(m, "/status")
	tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)
	if m.chatInput.Value() != "" {
		t.Fatalf("enter on /status should run it, input left as %q", m.chatInput.Value())
	}
	if got := transcript(m); !strings.Contains(got, "» /status") || !strings.Contains(got, "provider") {
		t.Fatalf("/status did not print the instance summary:\n%s", got)
	}
	if m.activeOverlay != overlayNone {
		t.Fatal("bare /status must not open a run's record")
	}

	// /omp runs the status overlay, never the first popup row ("/omp setup",
	// a download behind a confirm).
	m = idRefChat()
	m = typeText(m, "/omp")
	tm, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)
	if m.confirmActive || m.activeOverlay != overlayOMP {
		t.Fatalf("/omp + enter should open the omp status (confirm=%v overlay=%v)", m.confirmActive, m.activeOverlay)
	}

	// A trailing space is still "nothing typed": the popup's first run is not picked.
	m = idRefChat()
	m = typeText(m, "/status ")
	tm, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)
	if m.activeOverlay != overlayNone {
		t.Fatal("enter on \"/status \" picked the popup's first run")
	}
}

// TestEnterDoesNotResolveAmbiguousID: a typed id that matches several runs is
// reported as ambiguous, not silently resolved to the popup's first row.
func TestEnterDoesNotResolveAmbiguousID(t *testing.T) {
	m := idRefChat()
	m.snap.runs = append(m.snap.runs, &ledger.Record{ID: "run_20260911T111111Z_digest_a1ffff", Skill: "digest", Status: "completed"})
	m = typeText(m, "/trace a1")
	tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)
	if m.activeOverlay != overlayNone {
		t.Fatalf("an ambiguous id opened overlay %v for %q", m.activeOverlay, m.overlayArg)
	}
	if got := transcript(m); !strings.Contains(got, errAmbiguousRun) {
		t.Fatalf("expected an ambiguous-id error, got:\n%s", got)
	}
}

// TestEnterDoesNotResolveAmbiguousIntention: `/intentions tend <prefix>` with two
// matching intentions errors instead of marking the popup's first row.
func TestEnterDoesNotResolveAmbiguousIntention(t *testing.T) {
	m := newChatModel(t)
	m.snap.intentions = []heartbeat.Intention{
		{ID: "int-20260923T165700Z-aaaaaa", Note: "first", Status: heartbeat.Open},
		{ID: "int-20260923T165759Z-bbbbbb", Note: "second", Status: heartbeat.Open},
	}
	m = typeText(m, "/intentions tend 20260923T1657")
	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)
	if cmd != nil || m.inflight != 0 {
		t.Fatal("an ambiguous intention id was acted on")
	}
	if got := transcript(m); !strings.Contains(got, "ambiguous intention id") {
		t.Fatalf("expected an ambiguous-id error, got:\n%s", got)
	}
}

// TestEnterActsOnMovedSelection: once the operator moves the popup selection,
// enter takes that row, and tab still completes without running.
func TestEnterActsOnMovedSelection(t *testing.T) {
	m := idRefChat()
	m = typeText(m, "/trace ")
	tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = tm.(model)
	tm, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)
	if m.activeOverlay != overlayTrace || m.overlayArg != "run_20260911T090000Z_heartbeat_d4e5f6" {
		t.Fatalf("enter after down should trace the chosen (second) run; overlay=%v arg=%q", m.activeOverlay, m.overlayArg)
	}

	m = idRefChat()
	m = typeText(m, "/trace ")
	tm, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = tm.(model)
	if m.chatInput.Value() != "/trace a1b2c3" || m.activeOverlay != overlayNone {
		t.Fatalf("tab should complete the first row without running; input %q overlay %v", m.chatInput.Value(), m.activeOverlay)
	}
}

// TestEnterCompletesIncompleteName: "/sta" is still a name being typed, so enter
// completes it from the popup (and a command with only optional args runs).
func TestEnterCompletesIncompleteName(t *testing.T) {
	m := idRefChat()
	m = typeText(m, "/sta")
	tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)
	if got := transcript(m); !strings.Contains(got, "» /status") {
		t.Fatalf("/sta + enter should complete to /status and run it:\n%s", got)
	}
}

// TestEnterRequiredArgShowsUsage: a required argument left empty prints usage
// rather than auto-picking the popup's first skill.
func TestEnterRequiredArgShowsUsage(t *testing.T) {
	m := idRefChat()
	m.snap.skills = []*skill.Skill{{Name: "digest", Enabled: true}}
	m = typeText(m, "/run ")
	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)
	if cmd != nil || m.consoleActive || m.runCancel != nil {
		t.Fatal("enter on \"/run \" launched a run")
	}
	if got := transcript(m); !strings.Contains(got, "usage: /run") {
		t.Fatalf("expected /run usage, got:\n%s", got)
	}
}

// TestBurstWordsAreText: words that arrive in one read are text, not keys, in
// the chat input ("end" used to jump to line end and vanish).
func TestBurstWordsAreText(t *testing.T) {
	m := newChatModel(t)
	m = burst(m, "hello end of day tab enter home q")
	if got := m.chatInput.Value(); got != "hello end of day tab enter home q" {
		t.Fatalf("burst input mangled: %q", got)
	}
	if m.focus != focusChat || m.chatStreaming {
		t.Fatal("a typed word acted as a key (focus moved or a turn started)")
	}
}

// TestBurstWordsInertOnDashboard: on the skills list a burst of key names does
// nothing: no focus change, no run, no quit.
func TestBurstWordsInertOnDashboard(t *testing.T) {
	m := newChatModel(t)
	m.focus = focusSkills
	m.snap.skills = []*skill.Skill{{Name: "digest", Enabled: true}}
	for _, w := range []string{"tab", "enter", "down", "ctrl+c", "qq", "xw"} {
		tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(w)})
		m = tm.(model)
		if isQuit(cmd) || m.focus != focusSkills || m.consoleActive || m.confirmActive {
			t.Fatalf("burst %q acted as a key (quit=%v focus=%v console=%v confirm=%v)", w, isQuit(cmd), m.focus, m.consoleActive, m.confirmActive)
		}
	}
	// A pasted single rune is text too, never the q shortcut.
	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}, Paste: true})
	if isQuit(cmd) || tm.(model).quitting {
		t.Fatal("a pasted q quit the TUI")
	}
	// A real single keypress still works.
	tm, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	if tm.(model).focus != focusChat {
		t.Fatal("a single c keypress should still focus chat")
	}
}

// TestBurstInPaletteFilters: in the palette a burst filters, it does not select.
func TestBurstInPaletteFilters(t *testing.T) {
	m := newChatModel(t)
	m.focus = focusSkills
	tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}})
	m = tm.(model)
	if !m.paletteOpen {
		t.Fatal("p should open the palette")
	}
	tm, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("enter")})
	m = tm.(model)
	if !m.paletteOpen || m.paletteInput.Value() != "enter" {
		t.Fatalf("a burst in the palette should filter (open=%v filter=%q)", m.paletteOpen, m.paletteInput.Value())
	}
}

// TestEscWithTextStaysInChat: esc with text typed clears it and keeps focus, so
// a stray enter cannot land on the skills list.
func TestEscWithTextStaysInChat(t *testing.T) {
	m := newChatModel(t)
	m = typeText(m, "draft")
	tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = tm.(model)
	if m.focus != focusChat || m.chatInput.Value() != "" {
		t.Fatalf("esc with text should clear and stay (focus %v, input %q)", m.focus, m.chatInput.Value())
	}
}

// TestEnterOnDisabledSkillAsks: enter on a disabled skill asks y/n; yes runs it
// through the normal start path, while an enabled skill still runs instantly.
func TestEnterOnDisabledSkillAsks(t *testing.T) {
	m := newChatModel(t)
	m.focus = focusSkills
	m.snap.skills = []*skill.Skill{{Name: "digest", Enabled: false}}
	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)
	if !m.confirmActive || m.confirmKind != "run" || cmd != nil || m.consoleActive {
		t.Fatalf("enter on a disabled skill should ask first (confirm=%v kind=%q console=%v)", m.confirmActive, m.confirmKind, m.consoleActive)
	}
	if !strings.Contains(m.confirmPrompt, "disabled") {
		t.Fatalf("prompt should say the skill is disabled: %q", m.confirmPrompt)
	}
	tm, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = tm.(model)
	if !m.consoleActive || m.consoleSkill != "digest" || cmd == nil {
		t.Fatal("confirming should launch the disabled skill")
	}

	// n cancels without running.
	m2 := newChatModel(t)
	m2.focus = focusSkills
	m2.snap.skills = []*skill.Skill{{Name: "digest", Enabled: false}}
	tm, _ = m2.Update(tea.KeyMsg{Type: tea.KeyEnter})
	tm, _ = tm.(model).Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if m2 = tm.(model); m2.consoleActive || m2.confirmActive {
		t.Fatal("n should cancel the disabled-skill run")
	}
}

// TestPaletteCtrlCAndPrefixRank: ctrl+c works in the palette, and a label that
// starts with the filter ranks above one that merely contains it.
func TestPaletteCtrlCAndPrefixRank(t *testing.T) {
	m := newChatModel(t)
	m.focus = focusSkills
	tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}})
	m = tm.(model)
	m = typeText(m, "retry outbox")
	items := m.filteredPalette()
	if len(items) < 2 || !strings.HasPrefix(items[0].label, "retry outbox") {
		t.Fatalf("\"retry outbox\" should rank the retry item first, got %v", items)
	}
	if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC}); !isQuit(cmd) {
		t.Fatal("ctrl+c in the palette should quit")
	}
}

// TestSuccessfulRunCommandPersisted: a /run that launches is in the saved
// transcript, not only a failed one.
func TestSuccessfulRunCommandPersisted(t *testing.T) {
	m := newChatModel(t)
	m.snap.skills = []*skill.Skill{{Name: "digest", Enabled: true}}
	tm, _ := m.execSlash("/run digest")
	if !tm.(model).consoleActive {
		t.Fatal("/run digest should launch")
	}
	log, _, ok := loadPersistedChat(m.cfg.WorkspaceDir)
	if !ok || !strings.Contains(strings.Join(log, "\n"), "» /run digest") {
		t.Fatalf("the launched /run line was not persisted: %q", log)
	}
}
