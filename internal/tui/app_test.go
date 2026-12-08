package tui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestQuitKey(t *testing.T) {
	m := model{}
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
	if cmd == nil {
		t.Fatal("q should quit")
	}
}
