package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aeonfun/aeon-next/internal/chat"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// fakeStreamer stands in for omp so a chat turn settles instantly and launches no
// external process; it makes no workspace edits, so no commit follows.
type fakeStreamer struct{}

func (fakeStreamer) Stream(ctx context.Context, req omp.StreamRequest, emit func(omp.StreamEvent)) (omp.Result, error) {
	return omp.Result{}, nil
}

// newChatModel builds a chat-focused model over a fresh scaffolded workspace and a
// fake omp streamer, so sending a message is fast and deterministic.
func newChatModel(t *testing.T) model {
	t.Helper()
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	m := model{cfg: cfg, focus: focusChat}
	m.chatSession = chat.New(cfg, fakeStreamer{}, gitpub.Git{})
	m.initChat()
	return m
}

// sendMsg types a plain message and enter, then drains the streamed turn to its
// done message so chatStreaming clears and the next send is not gated.
func sendMsg(t *testing.T, m model, text string) model {
	t.Helper()
	for _, r := range text {
		tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = tm.(model)
	}
	tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)
	done := waitForDone(t, m.chatEvents)
	tm, _ = m.Update(done)
	return tm.(model)
}

func waitForDone(t *testing.T, ch chan tea.Msg) tea.Msg {
	t.Helper()
	for {
		select {
		case msg := <-ch:
			if _, ok := msg.(chatDoneMsg); ok {
				return msg
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for the chat turn to finish")
		}
	}
}

// TestChatHistoryRecall drives Update(): two sends, then ctrl+p/ctrl+p recalls the
// oldest entry and ctrl+n walks back to the newer one. Arrows are transcript
// scroll, so input history lives on ctrl+p/ctrl+n.
func TestChatHistoryRecall(t *testing.T) {
	m := newChatModel(t)
	m = sendMsg(t, m, "alpha")
	m = sendMsg(t, m, "beta")

	ctrlP := tea.KeyMsg{Type: tea.KeyCtrlP}
	ctrlN := tea.KeyMsg{Type: tea.KeyCtrlN}
	tm, _ := m.Update(ctrlP)
	m = tm.(model)
	tm, _ = m.Update(ctrlP)
	m = tm.(model)
	if got := m.chatInput.Value(); got != "alpha" {
		t.Fatalf("two ctrl+p presses should recall %q, got %q", "alpha", got)
	}

	tm, _ = m.Update(ctrlN)
	m = tm.(model)
	if got := m.chatInput.Value(); got != "beta" {
		t.Fatalf("one ctrl+n press should recall %q, got %q", "beta", got)
	}
}

// TestChatReverseSearch enters ctrl+r search, types a substring, and asserts the
// matching history entry loads into the input.
func TestChatReverseSearch(t *testing.T) {
	m := newChatModel(t)
	m = sendMsg(t, m, "alpha")
	m = sendMsg(t, m, "beta")

	tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlR})
	m = tm.(model)
	if !m.chatRevSearch {
		t.Fatal("ctrl+r should start the reverse search")
	}
	for _, r := range "pha" {
		tm, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = tm.(model)
	}
	if got := m.chatInput.Value(); got != "alpha" {
		t.Fatalf("reverse search for %q should load %q, got %q", "pha", "alpha", got)
	}
}

// TestChatPersistRoundTrip saves a transcript and reloads it, then checks initChat
// resumes it on a fresh model instead of seeding the intro line.
func TestChatPersistRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}

	m := model{cfg: cfg}
	m.chatLog = []string{"line one", "line two"}
	m.chatHistory = []string{"alpha", "beta"}
	m.persistChat()

	log, hist, ok := loadPersistedChat(dir)
	if !ok {
		t.Fatal("expected a persisted transcript to load")
	}
	if len(log) != 2 || log[0] != "line one" || log[1] != "line two" {
		t.Fatalf("log round-trip mismatch: %#v", log)
	}
	if len(hist) != 2 || hist[0] != "alpha" || hist[1] != "beta" {
		t.Fatalf("history round-trip mismatch: %#v", hist)
	}

	m2 := model{cfg: cfg, focus: focusChat}
	m2.initChat()
	joined := strings.Join(m2.chatLog, "\n")
	if !strings.Contains(joined, "line one") {
		t.Fatalf("initChat should resume the persisted transcript; got:\n%s", joined)
	}
	if !strings.Contains(joined, "resumed previous session") {
		t.Fatalf("resumed transcript should carry the resume marker; got:\n%s", joined)
	}
	if m2.chatHistIdx != len(m2.chatHistory) {
		t.Fatalf("resumed history cursor should sit at the tail, got %d/%d", m2.chatHistIdx, len(m2.chatHistory))
	}
}

// TestFormatCommitDiff checks a sample diff is styled to its changed lines under
// their enclosing [section] header, and that a long diff truncates with a
// trailing marker.
func TestFormatCommitDiff(t *testing.T) {
	raw := strings.Join([]string{
		"diff --git a/aeon.toml b/aeon.toml",
		"index 1234567..89abcde 100644",
		"--- a/aeon.toml",
		"+++ b/aeon.toml",
		"@@ -1,4 +1,4 @@",
		" [omp]",
		`-model = "old"`,
		`+model = "new"`,
		` provider = "anthropic"`,
	}, "\n")
	lines := formatCommitDiff(raw)
	if len(lines) != 3 {
		t.Fatalf("expected the section header + 2 changed lines, got %d: %#v", len(lines), lines)
	}
	if !strings.Contains(lines[0], "[omp]") {
		t.Fatalf("first line should be the enclosing section, got %q", lines[0])
	}
	if !strings.Contains(lines[1], `model = "old"`) {
		t.Fatalf("second line should be the deletion, got %q", lines[1])
	}
	if !strings.Contains(lines[2], `model = "new"`) {
		t.Fatalf("third line should be the addition, got %q", lines[2])
	}

	var b strings.Builder
	b.WriteString("diff --git a/aeon.toml b/aeon.toml\n@@ -1,1 +1,30 @@\n")
	for i := 0; i < 25; i++ {
		b.WriteString(fmt.Sprintf("+line%d\n", i))
	}
	long := formatCommitDiff(b.String())
	if len(long) != 21 {
		t.Fatalf("expected 20 lines + truncation marker, got %d", len(long))
	}
	if !strings.Contains(long[20], "...") {
		t.Fatalf("truncated diff should end with a marker, got %q", long[20])
	}
}
