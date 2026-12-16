package tui

import (
	"testing"

	"github.com/charmbracelet/bubbles/textinput"
)

// TestLoginAutocomplete checks that /login and /logout suggest providers from the
// cached catalog, inserting the provider id (first field of an "id  name" row).
func TestLoginAutocomplete(t *testing.T) {
	m := model{authProviders: []string{"anthropic  Anthropic", "openai  OpenAI"}}

	ti := textinput.New()
	ti.SetValue("/login ant")
	m.chatInput = ti
	sugs := m.chatSuggestions()
	if len(sugs) != 1 || sugs[0].insert != "/login anthropic" {
		t.Fatalf("/login ant should suggest /login anthropic, got %+v", sugs)
	}

	ti.SetValue("/logout ")
	m.chatInput = ti
	if got := len(m.chatSuggestions()); got != 2 {
		t.Fatalf("/logout with no arg should suggest both providers, got %d", got)
	}
}
