package tui

import (
	"testing"

	"github.com/charmbracelet/bubbles/textinput"

	"github.com/aeonfun/aeon-next/internal/skill"
)

// TestSlashSkillInvokesRun checks that a bare "/skillname" (no matching built-in
// command) runs that skill directly, opening the run console for it.
func TestSlashSkillInvokesRun(t *testing.T) {
	m := model{snap: snapshot{skills: []*skill.Skill{{Name: "heartbeat", Enabled: true}}}}
	m.chatInput = textinput.New()

	tm, _ := m.execSlash("/heartbeat")
	m = tm.(model)

	if !m.consoleActive || m.consoleSkill != "heartbeat" {
		t.Fatalf("/heartbeat should run the heartbeat skill; consoleActive=%v skill=%q", m.consoleActive, m.consoleSkill)
	}
	if m.runCancel == nil {
		t.Fatal("/heartbeat should have dispatched a run (runCancel set)")
	}
}

// TestSlashSkillSuggested checks that typing "/hea" suggests the matching skill
// name as a runnable row.
func TestSlashSkillSuggested(t *testing.T) {
	m := model{snap: snapshot{skills: []*skill.Skill{{Name: "heartbeat"}}}}
	ti := textinput.New()
	ti.SetValue("/hea")
	m.chatInput = ti

	found := false
	for _, s := range m.chatSuggestions() {
		if s.insert == "/heartbeat" {
			found = true
		}
	}
	if !found {
		t.Fatal("typing /hea should suggest /heartbeat as a runnable skill")
	}
}

// TestSlashListCommandsRemoved checks that /runs is gone (the TUI already shows
// the run list). /skills is back as the CLI's roster table overlay (schedule,
// scope, model, tools), which the sidebar list does not show.
func TestSlashListCommandsRemoved(t *testing.T) {
	for _, c := range slashCmds {
		if c.name == "/runs" {
			t.Fatalf("%s should have been removed from slashCmds", c.name)
		}
	}
}
