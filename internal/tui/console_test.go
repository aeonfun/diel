package tui

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// TestSkillsEnterOpensConsole drives the real Update() dispatch: enter on the
// highlighted skill (skills list focused) launches the run and auto-opens the
// live console bound to that skill.
func TestSkillsEnterOpensConsole(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	m := model{cfg: cfg, focus: focusSkills}
	m.initChat()
	m.snap = load(cfg)
	// Highlight an enabled skill: enter on a disabled one asks first.
	for i, s := range m.snap.skills {
		if s.Enabled {
			m.skillCursor = i
			break
		}
	}
	want := m.selectedSkill()
	if want == nil || !want.Enabled {
		t.Fatal("scaffold should populate the skill roster with an enabled skill")
	}

	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)
	if !m.consoleActive {
		t.Fatal("enter on a skill should open the run console")
	}
	if m.consoleSkill != want.Name {
		t.Fatalf("consoleSkill = %q, want %q", m.consoleSkill, want.Name)
	}
	if cmd == nil {
		t.Fatal("launching a run should dispatch the run + console tick")
	}
}

// TestConsoleEscCloses: esc closes the console (the run keeps going in the
// background) without quitting the TUI.
func TestConsoleEscCloses(t *testing.T) {
	m := model{consoleActive: true, consoleSkill: "digest"}
	m.consoleVP = viewport.New(40, 10)
	tm, cmd := m.updateConsole(tea.KeyMsg{Type: tea.KeyEsc})
	nm := tm.(model)
	if nm.consoleActive {
		t.Fatal("esc should close the console")
	}
	if isQuit(cmd) {
		t.Fatal("esc must not quit the TUI")
	}
}

// TestConsoleContent: the body names the watched skill and its live status when a
// running record exists, and stays robust (no panic) when the run has not landed
// in the ledger yet (consoleRun is nil).
func TestConsoleContent(t *testing.T) {
	m := model{
		consoleSkill: "digest",
		snap:         snapshot{runs: []*ledger.Record{{ID: "r1", Skill: "digest", Status: "running"}}},
	}
	body := m.consoleContent()
	if !strings.Contains(body, "digest") {
		t.Fatalf("console body should name the skill; got:\n%s", body)
	}
	if !strings.Contains(body, "running") {
		t.Fatalf("console body should show the run status; got:\n%s", body)
	}

	// No record for the skill yet: consoleRun is nil, so the header falls back to
	// "starting" instead of panicking.
	empty := model{consoleSkill: "nobody"}
	if r := empty.consoleRun(); r != nil {
		t.Fatalf("consoleRun should be nil with no matching record, got %v", r)
	}
	nobody := empty.consoleContent()
	if !strings.Contains(nobody, "starting") {
		t.Fatalf("console body with no record should read starting; got:\n%s", nobody)
	}
	if !strings.Contains(nobody, "nobody") {
		t.Fatalf("console body should still name the skill; got:\n%s", nobody)
	}
}

// TestConsoleTickKeepsThenStops: a consoleTickMsg keeps the fast tick alive while
// the bound run is in flight, and stops (nil tick) once it settles terminal with
// nothing else in flight.
func TestConsoleTickKeepsThenStops(t *testing.T) {
	rec := &ledger.Record{ID: "r1", Skill: "digest", Status: "running"}
	m := model{
		consoleActive: true,
		consoleSkill:  "digest",
		consoleStart:  time.Now(),
		snap:          snapshot{runs: []*ledger.Record{rec}},
	}
	m.consoleVP = viewport.New(40, 10)

	_, cmd := m.Update(consoleTickMsg(time.Now()))
	if cmd == nil {
		t.Fatal("a console tick over an in-flight run should keep ticking")
	}

	// Settle the run terminal with no async op pending; the tick should stop.
	rec.Status = ledger.StatusCompleted
	m.inflight = 0
	_, cmd = m.Update(consoleTickMsg(time.Now()))
	if cmd != nil {
		t.Fatal("a console tick over a settled run should stop ticking")
	}
}
