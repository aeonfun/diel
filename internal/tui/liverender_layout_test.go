package tui

// Regressions from live PTY tests of the TUI: one body height drives every
// surface, the frame never exceeds the terminal, and narrow widths keep rows,
// help text, prompts, and boxes readable.

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/help"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/scaffold"
	"github.com/aeonfun/aeon-next/internal/skill"
	"github.com/aeonfun/aeon-next/internal/version"
)

// pinClock freezes nowFunc at t for the test and returns a setter to move it.
// TestFooterShowsStatusWhileWorking: a queued/busy notice set while an op is in
// flight rides next to the spinner instead of being replaced by "working...".
// TestFooterShowsStatusWhileQuitting: a quit waiting on a cancelled settings
// turn shows that status next to the interrupt indicator; the run-interrupt
// status itself is not repeated.
// TestBusyAndErrorStatusesReachTranscript: busy, queued, and error statuses are
// copied into the chat transcript (so a later status cannot overwrite them
// unseen); a plain success is not.
// TestStatusNotDuplicatedInTranscript: an error the slash command already
// logged itself is not appended a second time by the status bookkeeping.
// TestStatusExpiresAndKeybarReturns: a success status shows for statusTTL, an
// error for statusErrTTL, then the footer returns to the keybar.
// TestSameStatusRestartsClock: setting the same status text again (a repeated
// "no run in flight") restarts its expiry instead of keeping the old stamp.
// TestHelpKeyOpensMultilineOverlay: ? opens the full key reference as a
// multi-line overlay (one binding per row), and ? or esc closes it.
// TestPumpKeepsCompletionStatus: the run that settles and frees the lock keeps
// its completion line in the footer when the pump starts the next one.
// TestConsoleKeyBindsSelectedRun: L on the runs list opens the console on that
// exact run, not the newest run of its skill.
func TestOverlayScrollsToLastLine(t *testing.T) {
	m := model{width: 80, height: 24, keys: defaultKeys(), helpModel: help.New(), showSidebar: false}
	tm, _ := m.openOverlay(overlayDoctor, "doctor", "")
	m = tm.(model)
	var lines []string
	for i := 1; i <= 100; i++ {
		lines = append(lines, fmt.Sprintf("line %d", i))
	}
	m, _ = upd(t, m, overlayLoadedMsg{which: overlayDoctor, content: strings.Join(lines, "\n")})
	for i := 0; i < 150; i++ {
		m, _ = upd(t, m, keyPress("down"))
	}
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "line 100") {
		t.Fatalf("scrolling to the end should reveal the last line:\n%s", view)
	}
	if got := strings.Count(view, "\n") + 1; got != 24 {
		t.Fatalf("frame should be exactly the terminal height, got %d lines", got)
	}
}

func TestViewNeverExceedsHeight(t *testing.T) {
	for _, w := range []int{40, 60, 80, 120} {
		for h := 2; h <= 30; h++ {
			m := model{width: w, height: h, keys: defaultKeys(), helpModel: help.New(), showSidebar: w >= 90}
			m.snap.skills = []*skill.Skill{{Name: "digest", Enabled: true}}
			m.refreshChatVP()
			if got := lipgloss.Height(m.View()); got > h {
				t.Fatalf("%dx%d: View is %d lines, taller than the terminal", w, h, got)
			}
		}
	}
	m := model{width: 80, height: 24, keys: defaultKeys(), helpModel: help.New()}
	if !strings.Contains(ansi.Strip(m.View()), "Aeon Next") {
		t.Fatal("the header should be on screen at a normal size")
	}
}

// TestChatIdleNoBlankRowAboveInput: with a full transcript the last line sits
// directly above the input - the stored and drawn viewport heights agree.
func TestChatIdleNoBlankRowAboveInput(t *testing.T) {
	m := model{width: 100, height: 30, focus: focusChat, showSidebar: true, keys: defaultKeys(), helpModel: help.New()}
	m.initChat()
	m.chatLog = nil
	for i := 0; i < 60; i++ {
		m.chatLog = append(m.chatLog, fmt.Sprintf("transcript %d", i))
	}
	m.refreshChatVP()
	lines := strings.Split(ansi.Strip(m.View()), "\n")
	for i, ln := range lines {
		if strings.Contains(ln, "> ") && i > 0 && strings.Contains(ln, "│ >") {
			if !strings.Contains(lines[i-1], "transcript 59") {
				t.Fatalf("row above the input should be the last transcript line, got %q", lines[i-1])
			}
			return
		}
	}
	t.Fatalf("input row not found:\n%s", strings.Join(lines, "\n"))
}

func TestHelpTranscriptWrapsAt80(t *testing.T) {
	m := model{width: 80, height: 40, focus: focusChat, keys: defaultKeys(), helpModel: help.New()}
	m.initChat()
	tm, _ := m.execSlash("/help")
	m = tm.(model)
	m.refreshChatVP()
	content := ansi.Strip(m.chatContent())
	for _, ln := range strings.Split(content, "\n") {
		if lipgloss.Width(ln) > m.chatVP.Width {
			t.Fatalf("transcript line wider than the chat (%d): %q", m.chatVP.Width, ln)
		}
	}
	// A description that wrapped keeps every word.
	flat := strings.Join(strings.Fields(content), " ")
	if !strings.Contains(flat, "open heartbeat intentions (drop asks first)") {
		t.Fatalf("a wrapped /help description lost words:\n%s", content)
	}
}

func TestGrantsCapabilityRowsAligned(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	out := ansi.Strip(loadGrants(cfg))
	col := -1
	inCaps := false
	for _, ln := range strings.Split(out, "\n") {
		if ln == "capabilities" {
			inCaps = true
			continue
		}
		if !inCaps || strings.TrimSpace(ln) == "" {
			continue
		}
		f := strings.Fields(ln)
		c := strings.LastIndex(ln, f[len(f)-1])
		if col < 0 {
			col = c
		} else if c != col {
			t.Fatalf("capability value column misaligned (%d vs %d): %q", c, col, ln)
		}
	}
}

func TestVersionLineRevisionOnce(t *testing.T) {
	line := ansi.Strip(versionLine())
	if n := strings.Count(line, version.Revision()); n != 1 {
		t.Fatalf("revision should appear once, got %d in %q", n, line)
	}
}

func TestTokenPastePromptUsesBoxWidth(t *testing.T) {
	m := model{width: 90, height: 24, tokenPasteActive: true, tokenPasteProvider: "anthropic", tokenPasteRepo: "example-org/my-agent"}
	view := ansi.Strip(m.viewTokenPaste(90, 20))
	for _, ln := range strings.Split(view, "\n") {
		if strings.Contains(ln, "Paste a durable") {
			txt := strings.TrimSpace(strings.Trim(strings.TrimSpace(ln), "│"))
			if len(txt) < 50 {
				t.Fatalf("prompt should fill the 60-col box, first line is %d cols: %q", len(txt), txt)
			}
			return
		}
	}
	t.Fatalf("prompt not found:\n%s", view)
}

func TestComputeLogOpensAtBottom(t *testing.T) {
	m := model{width: 80, height: 24}
	tm, _ := m.openOverlay(overlayComputeLog, "compute log", "")
	m = tm.(model)
	var lines []string
	for i := 1; i <= 200; i++ {
		lines = append(lines, fmt.Sprintf("action %d", i))
	}
	m, _ = upd(t, m, overlayLoadedMsg{which: overlayComputeLog, content: strings.Join(lines, "\n")})
	if !m.overlayVP.AtBottom() {
		t.Fatal("the compute log should open on its newest line")
	}
}

func TestPopupLabelNeverRunsIntoDescription(t *testing.T) {
	sugs := []suggestion{
		{label: "a1b2c3  second note about the thing", desc: "intention"},
		{label: "/help", desc: "list all commands"},
	}
	for _, ln := range popupRows(sugs, 0, 76) {
		p := ansi.Strip(ln)
		if strings.Contains(p, "thing intention") || strings.Contains(p, "/help list") {
			t.Fatalf("label runs into its description: %q", p)
		}
	}
}

func TestPaletteRowsTruncated(t *testing.T) {
	m := model{width: 60, height: 24, paletteOpen: true}
	m.paletteItems = []paletteItem{{label: "short"}, {label: strings.Repeat("very long palette label ", 6)}}
	view := m.viewPalette(60, 20)
	if got := lipgloss.Height(view); got != 20 {
		t.Fatalf("palette should fill exactly its body, got %d lines", got)
	}
	for _, ln := range strings.Split(view, "\n") {
		if lipgloss.Width(ln) > 60 {
			t.Fatalf("palette row wider than the terminal: %q", ansi.Strip(ln))
		}
	}
	rows := 0
	for _, ln := range strings.Split(ansi.Strip(view), "\n") {
		if strings.Contains(ln, "very long") || strings.Contains(ln, "palette label") {
			rows++
		}
	}
	if rows != 1 {
		t.Fatal("a long non-selected row should be truncated, not wrapped")
	}
}

func TestSplashFitsNarrowWidth(t *testing.T) {
	m := model{cfg: &config.File{}, splashActive: true}
	m.cfg.OMP.Provider = "openai-codex-device"
	for _, ln := range strings.Split(m.viewSplash(60, 24), "\n") {
		if lipgloss.Width(ln) > 60 {
			t.Fatalf("splash line exceeds 60 cols: %q", ansi.Strip(ln))
		}
	}
	if !strings.Contains(ansi.Strip(m.viewSplash(60, 24)), "openai-codex-device") {
		t.Fatal("the provider should stay visible on a narrow splash")
	}
}

func TestWizardTitleRuleAndFooterKeys(t *testing.T) {
	m := model{width: 80, height: 24, keys: defaultKeys(), helpModel: help.New(), showSidebar: false}
	m.startWizard()
	view := ansi.Strip(m.View())
	for _, ln := range strings.Split(view, "\n") {
		if strings.Contains(ln, "Aeon Next setup") {
			if strings.Contains(ln, "─  ") || !strings.Contains(ln, "─ │") {
				t.Fatalf("wizard title rule should run to the box padding: %q", ln)
			}
		}
	}
	footer := ansi.Strip(m.viewFooter(80))
	if !strings.Contains(footer, "esc skip rest") || strings.Contains(footer, "enter send") {
		t.Fatalf("footer should show the wizard keys, got %q", footer)
	}
}
