package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/help"

	"github.com/aeonfun/aeon-next/internal/skill"
)

// TestFooterStatusWhenSidebarHidden checks that a narrow terminal (sidebar off)
// surfaces the sidebar's key facts (spend, due, heartbeat) in the footer, and a
// wide one (sidebar on) keeps the discoverable keybar instead.
func TestFooterStatusWhenSidebarHidden(t *testing.T) {
	m := model{keys: defaultKeys(), helpModel: help.New()}
	m.snap.skills = []*skill.Skill{{Name: "a", Enabled: true}, {Name: "b"}}
	m.snap.due = []string{"a"}

	m.showSidebar = false
	hidden := m.viewFooter(120)
	for _, want := range []string{"spend", "due 1", "hb off", "skills 1/2"} {
		if !strings.Contains(hidden, want) {
			t.Fatalf("hidden-sidebar footer missing %q:\n%s", want, hidden)
		}
	}

	m.showSidebar = true
	shown := m.viewFooter(120)
	if strings.Contains(shown, "due 1") {
		t.Fatalf("sidebar-shown footer should show the keybar, not status segments:\n%s", shown)
	}
}
