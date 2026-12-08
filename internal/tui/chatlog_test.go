package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/aeonfun/aeon-next/internal/chat"
	"github.com/aeonfun/aeon-next/internal/gitpub"
)

// TestResumedMarkerNotPersisted: the "(resumed previous session)" marker shows
// on resume but is never saved, so restarts do not stack it; an old file that
// already holds markers is cleaned on load.
func TestResumedMarkerNotPersisted(t *testing.T) {
	m := newChatModel(t)
	ws := m.cfg.WorkspaceDir
	m.chatLog = []string{"one", dimStyle.Render(resumedMarker), dimStyle.Render(resumedMarker), "two"}
	m.persistChat()
	for i := 0; i < 3; i++ { // three restarts
		m2 := model{cfg: m.cfg, focus: focusChat}
		m2.chatSession = chat.New(m.cfg, fakeStreamer{}, gitpub.Git{})
		m2.initChat()
		if n := strings.Count(ansi.Strip(strings.Join(m2.chatLog, "\n")), resumedMarker); n != 1 {
			t.Fatalf("restart %d: want exactly one resumed marker on screen, got %d", i, n)
		}
		m2.persistChat()
	}
	log, _, ok := loadPersistedChat(ws)
	if !ok || strings.Contains(ansi.Strip(strings.Join(log, "\n")), resumedMarker) {
		t.Fatalf("the resumed marker was persisted: %q", log)
	}
}

// TestFormatCommitDiffSections: each change is labelled with its enclosing
// [section], from full-context input and from a hunk header's context alike.
func TestFormatCommitDiffSections(t *testing.T) {
	raw := strings.Join([]string{
		"@@ -1,12 +1,12 @@",
		" [omp]",
		` provider = "anthropic"`,
		"",
		" [skills.digest]",
		"-enabled = false",
		"+enabled = true",
		` schedule = "0 9 * * *"`,
		" [skills.heartbeat]",
		" enabled = true",
		`-schedule = "*/30 * * * *"`,
		`+schedule = "0 * * * *"`,
		"+[skills.new]",
		"+enabled = true",
		"@@ -40,3 +40,3 @@ [grants.repo]",
		` capabilities = ["repository_read"]`,
		`-expires = "2026-01-01"`,
		`+expires = "2027-01-01"`,
	}, "\n")
	got := make([]string, 0)
	for _, l := range formatCommitDiff(raw) {
		got = append(got, ansi.Strip(l))
	}
	want := []string{
		"[skills.digest]", "-enabled = false", "+enabled = true",
		"[skills.heartbeat]", `-schedule = "*/30 * * * *"`, `+schedule = "0 * * * *"`,
		"+[skills.new]", "+enabled = true",
		"[grants.repo]", `-expires = "2026-01-01"`, `+expires = "2027-01-01"`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("diff lines:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
