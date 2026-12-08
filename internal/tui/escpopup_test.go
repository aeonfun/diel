package tui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// TestEscClosesSlashPopup checks that esc dismisses an open slash popup (keeping
// the text and chat focus), typing reopens it, a second esc clears the typed text
// but stays in chat, and only an esc on the empty prompt leaves chat.
func TestEscClosesSlashPopup(t *testing.T) {
	m := newChatModel(t)

	tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	m = tm.(model)
	if len(m.activeSuggestions()) == 0 {
		t.Fatal("typing / should open the popup")
	}

	tm, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = tm.(model)
	if len(m.activeSuggestions()) != 0 {
		t.Fatal("esc should close the popup")
	}
	if m.focus != focusChat {
		t.Fatal("esc that only closes the popup should keep chat focus")
	}
	if m.chatInput.Value() != "/" {
		t.Fatalf("esc should keep the typed text, got %q", m.chatInput.Value())
	}

	tm, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'h'}})
	m = tm.(model)
	if len(m.activeSuggestions()) == 0 {
		t.Fatal("typing after a dismiss should reopen the popup")
	}

	// Dismiss again; the next esc clears the text and keeps chat focus.
	tm, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = tm.(model)
	tm, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = tm.(model)
	if m.focus != focusChat || m.chatInput.Value() != "" {
		t.Fatalf("esc with text typed should clear it and stay in chat (focus %v, input %q)", m.focus, m.chatInput.Value())
	}
	// Only an esc on the empty prompt leaves chat for the lists.
	tm, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = tm.(model)
	if m.focus != focusSkills {
		t.Fatal("esc on an empty prompt should leave chat")
	}
}
