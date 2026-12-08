package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aeonfun/aeon-next/internal/skill"
)

// TestConfirmToggleSkill drives the real Update() dispatch: x on an enabled skill
// opens the y/n confirm (naming the disable action and the skill) instead of
// firing the toggle, and y then closes the modal and dispatches the toggle.
func TestConfirmToggleSkill(t *testing.T) {
	m := model{
		focus: focusSkills,
		snap:  snapshot{skills: []*skill.Skill{{Name: "digest", Enabled: true}}},
	}

	tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	m = tm.(model)
	if !m.confirmActive {
		t.Fatal("x on an enabled skill should open the confirm modal, not fire the toggle")
	}
	if !strings.Contains(m.confirmPrompt, "disable") || !strings.Contains(m.confirmPrompt, "digest") {
		t.Fatalf("confirmPrompt = %q, want it to mention disable and digest", m.confirmPrompt)
	}

	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = tm.(model)
	if m.confirmActive {
		t.Fatal("y should close the confirm modal")
	}
	if m.inflight != 1 {
		t.Fatalf("inflight = %d, want 1 after confirming", m.inflight)
	}
	if cmd == nil {
		t.Fatal("confirming should dispatch the toggle command")
	}
}

// TestConfirmToggleCancel: x opens the confirm, n closes it without dispatching
// and leaves a "cancelled" status.
func TestConfirmToggleCancel(t *testing.T) {
	m := model{
		focus: focusSkills,
		snap:  snapshot{skills: []*skill.Skill{{Name: "digest", Enabled: true}}},
	}

	tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	m = tm.(model)
	if !m.confirmActive {
		t.Fatal("x should open the confirm modal")
	}

	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	m = tm.(model)
	if m.confirmActive {
		t.Fatal("n should close the confirm modal")
	}
	if m.inflight != 0 {
		t.Fatalf("inflight = %d, want 0 after cancelling", m.inflight)
	}
	if m.status != "cancelled" {
		t.Fatalf("status = %q, want cancelled", m.status)
	}
	if cmd != nil {
		t.Fatal("cancelling should not dispatch a command")
	}
}

// TestConfirmSyncSlash: /sync opens the confirm (mentioning the push) rather than
// pushing outright, and y then dispatches the sync and shows the working indicator.
func TestConfirmSyncSlash(t *testing.T) {
	m := newReactModel(t) // a scaffolded, chat-capable model
	m.focus = focusChat

	tm, _ := m.execSlash("/sync")
	m = tm.(model)
	if !m.confirmActive {
		t.Fatal("/sync should open the confirm modal")
	}
	// sync pulls before it sends, and the prompt says both.
	if !strings.Contains(m.confirmPrompt, "pulls from origin") || !strings.Contains(m.confirmPrompt, "pushes") {
		t.Fatalf("confirmPrompt = %q, want it to name the pull and the push", m.confirmPrompt)
	}

	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = tm.(model)
	if m.inflight != 1 {
		t.Fatalf("inflight = %d, want 1 after confirming sync", m.inflight)
	}
	if cmd == nil {
		t.Fatal("confirming sync should dispatch the sync command")
	}
}
