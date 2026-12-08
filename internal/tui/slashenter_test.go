package tui

import (
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// TestSlashEnterRunsHighlighted drives the real Update() dispatch: typing "/"
// opens the slash-command popup with the first row (/help) highlighted, and enter
// runs that highlighted command rather than the raw "/" text.
func TestSlashEnterRunsHighlighted(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	m := model{cfg: cfg, focus: focusChat}
	m.initChat()

	tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	m = tm.(model)
	if len(m.chatSuggestions()) == 0 {
		t.Fatal("typing / should open the slash-command popup")
	}

	tm, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)

	joined := strings.Join(m.chatLog, "\n")
	if !strings.Contains(joined, "» /help") {
		t.Fatalf("enter on the highlighted /help did not run it; transcript:\n%s", joined)
	}
}

// TestSlashEnterCompletesArgCommand checks that enter on a still-incomplete name
// ("/ru") whose command takes a required argument completes it inline ("/run ")
// and waits for the argument instead of running an incomplete command.
func TestSlashEnterCompletesArgCommand(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	m := model{cfg: cfg, focus: focusChat}
	m.initChat()

	for _, r := range "/ru" {
		tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = tm.(model)
	}
	before := len(m.chatLog)
	tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)

	if got := m.chatInput.Value(); got != "/run " {
		t.Fatalf("enter should complete /run to %q, got %q", "/run ", got)
	}
	if len(m.chatLog) != before {
		t.Fatalf("enter on an arg command should not execute anything; log grew by %d", len(m.chatLog)-before)
	}
}
