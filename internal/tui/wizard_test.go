package tui

import (
	"path/filepath"
	"testing"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// TestWizardAppliesSetup drives the first-run wizard end to end (no TTY) and
// checks it wrote the same aeon.toml/STRATEGY.md edits `aeon init` would.
func TestWizardAppliesSetup(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}

	m := model{cfg: cfg}
	m.initChat()
	m.startWizard()
	if !m.wizardActive {
		t.Fatal("wizard should be active after startWizard")
	}

	enter := tea.KeyMsg{Type: tea.KeyEnter}
	key := func(r rune) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}} }
	send := func(k tea.KeyMsg) {
		tm, _ := m.updateWizard(k)
		m = tm.(model)
	}
	text := func(s string) {
		m.wiz.input.SetValue(s)
		send(enter)
	}
	choose := func(val string) {
		for i, c := range m.wiz.choices {
			if c.val == val {
				m.wiz.cursor = i
			}
		}
		send(enter)
	}

	choose("anthropic") // provider (dropdown)
	text("ship fast")   // describe -> seeds LLM STRATEGY.md after login
	text("")            // soul identity
	text("")            // soul style
	send(key('y'))      // maintenance enabled
	send(key('n'))      // allow prs
	send(key('y'))      // evolve -> finish

	if m.wizardActive {
		t.Fatal("wizard should have finished after the last step")
	}
	// The config-only answers are applied immediately.
	got, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if got.OMP.Provider != "anthropic" {
		t.Fatalf("provider = %q, want anthropic", got.OMP.Provider)
	}
	if !got.Maintenance.Enabled || got.Maintenance.AllowPRs {
		t.Fatalf("maintenance = %+v, want enabled=true allow_prs=false", got.Maintenance)
	}
	if !got.Skill("evolve").Enabled {
		t.Fatal("evolve skill should be enabled")
	}
	// STRATEGY.md is generated after login (needs a provider), so finish only
	// stages the seed and marks a login as pending.
	if !m.awaitSetupLogin {
		t.Fatal("finish should mark a setup login as pending")
	}
	if m.setupStrategy != "ship fast" {
		t.Fatalf("setupStrategy = %q, want %q", m.setupStrategy, "ship fast")
	}
}

// TestSetupSlashReopensWizard checks the /setup command reactivates the wizard
// from the dashboard (for a workspace that was never wizard-configured).
func TestSetupSlashReopensWizard(t *testing.T) {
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
	if m.wizardActive {
		t.Fatal("wizard should be inactive before /setup")
	}
	tm, _ := m.execSlash("/setup")
	m = tm.(model)
	if !m.wizardActive {
		t.Fatal("/setup should activate the wizard")
	}
	if m.wiz.step != stProvider {
		t.Fatalf("wizard should start at the first step, got %d", m.wiz.step)
	}
}

// TestSetupInPalette checks the command palette both lists setup and opens the
// wizard when it is chosen, so it is reachable via ctrl+p as well as /setup.
func TestSetupInPalette(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	m := model{cfg: cfg}
	m.initChat()

	items := m.buildPalette()
	idx := -1
	for i, it := range items {
		if it.kind == "setup" {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatal("palette should include a setup command")
	}

	// Open the palette on the setup row and press enter.
	m.paletteOpen = true
	m.paletteItems = items
	m.paletteInput = textinput.New()
	m.paletteCursor = idx
	tm, _ := m.updatePalette(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)
	if !m.wizardActive {
		t.Fatal("choosing setup in the palette should open the wizard")
	}
	if m.paletteOpen {
		t.Fatal("palette should close when setup is chosen")
	}
}

// TestWizardEscSkipsRest applies whatever was entered and exits when esc is
// pressed partway through, so the wizard is never a trap.
func TestWizardEscSkipsRest(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	m := model{cfg: cfg}
	m.initChat()
	m.startWizard()

	// Choose a provider on step 1, then esc out.
	for i, c := range m.wiz.choices {
		if c.val == "openrouter" {
			m.wiz.cursor = i
		}
	}
	tm, _ := m.updateWizard(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)
	tm, _ = m.updateWizard(tea.KeyMsg{Type: tea.KeyEsc})
	m = tm.(model)

	if m.wizardActive {
		t.Fatal("esc should end the wizard")
	}
	got, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if got.OMP.Provider != "openrouter" {
		t.Fatalf("provider = %q, want openrouter (entered before esc)", got.OMP.Provider)
	}
}
