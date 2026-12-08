package tui

// Regressions from the second live PTY retest of the TUI (fix/live-retest).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/help"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/health"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scaffold"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// TestLongChatInputScrollsOnOneRow: at 30x80 a ~100 character entry scrolls
// the chat input horizontally on one row. The stored input width stayed 0 (the
// view sized only its copy), so the entry wrapped and pushed the chat box's
// bottom border off screen.
func TestLongChatInputScrollsOnOneRow(t *testing.T) {
	m := newChatModel(t)
	m, _ = upd(t, m, tea.WindowSizeMsg{Width: 80, Height: 30})
	if m.chatInput.Width <= 0 {
		t.Fatalf("stored chat input width = %d, want it sized on resize", m.chatInput.Width)
	}
	long := strings.Repeat("abcdefghij", 10) + "XYZ"
	m = typeText(m, long)
	view := m.View()
	if got := lipgloss.Height(view); got != 30 {
		t.Fatalf("frame is %d rows, want exactly 30", got)
	}
	lines := strings.Split(ansi.Strip(view), "\n")
	var inputRow string
	for _, l := range lines {
		if ansi.StringWidth(l) > 80 {
			t.Fatalf("row wider than the terminal (%d): %q", ansi.StringWidth(l), l)
		}
		if strings.Contains(l, "> ") && strings.Contains(l, "XYZ") {
			inputRow = l
		}
	}
	if inputRow == "" {
		t.Fatalf("the input tail should be visible on one row:\n%s", ansi.Strip(view))
	}
	// The chat box is the last panel above the footer: its bottom border must
	// still be on screen.
	found := false
	for _, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "╰") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the chat box's bottom border fell off screen:\n%s", ansi.Strip(view))
	}
}

// TestModalInputsAreSized: the var prompt, masked token prompt, and palette
// filter get a stored width when opened, so a long entry scrolls inside the box.
func TestModalInputsAreSized(t *testing.T) {
	m := newChatModel(t)
	m, _ = upd(t, m, tea.WindowSizeMsg{Width: 80, Height: 30})
	tm, _ := m.openVarInput("digest")
	if w := tm.(model).varInput.Width; w <= 0 {
		t.Fatalf("var input width = %d", w)
	}
	tm, _ = m.openTokenPaste("grok", "o/n")
	if w := tm.(model).tokenInput.Width; w <= 0 {
		t.Fatalf("token input width = %d", w)
	}
	tm, _ = m.openTokenPaste("grok", "o/n")
	tk := tm.(model)
	tk = typeText(tk, strings.Repeat("s", 120))
	for _, l := range strings.Split(ansi.Strip(tk.View()), "\n") {
		if ansi.StringWidth(l) > 80 {
			t.Fatalf("token prompt row wider than the terminal: %q", l)
		}
	}
	if got := lipgloss.Height(tk.View()); got != 30 {
		t.Fatalf("token prompt frame is %d rows, want 30", got)
	}
}

// slashEnter types line into the chat input and presses enter through Update,
// so the status bookkeeping in the Update wrapper runs as it does live.
func slashEnter(t *testing.T, m model, line string) model {
	t.Helper()
	m.focus = focusChat
	m.chatInput.SetValue(line)
	m, _ = upd(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	return m
}

// TestRunOutcomeKeptInTranscript: a run's completion line (completed, failed,
// interrupted) is copied into the transcript, so the result survives the footer
// status expiring; so is the outcome of any other action.
func TestRunOutcomeKeptInTranscript(t *testing.T) {
	m := newChatModel(t)
	for _, c := range []struct {
		status string
		isErr  bool
	}{
		{"digest completed (a1b2c3)", false},
		{"digest completed (d4e5f6)", true}, // SkillSuccess=false
		{"digest interrupted (0a0b0c)", false},
	} {
		m.inflight = 1
		m, _ = upd(t, m, actionMsg{status: c.status, isErr: c.isErr, settlesRun: true})
		if got := plainLog(m); strings.Count(got, c.status) != 1 {
			t.Fatalf("run outcome %q should be in the transcript exactly once:\n%s", c.status, got)
		}
	}
	m, _ = upd(t, m, actionMsg{status: "synced"})
	if strings.Count(plainLog(m), "synced") != 1 {
		t.Fatalf("an action's outcome should be kept once:\n%s", plainLog(m))
	}
}

// TestSlashErrorsReachFooter: an error a slash command prints into the
// transcript also becomes the footer status, replacing an older status still
// on screen, and is not printed twice.
func TestSlashErrorsReachFooter(t *testing.T) {
	m := newChatModel(t)
	m.status, m.statusErr, m.statusAt = "omp setup skipped - already installed", false, nowFunc()
	m = slashEnter(t, m, "/pack install nosuchpack")
	if !m.statusErr || !strings.Contains(m.status, "nosuchpack") {
		t.Fatalf("footer status = %q (err=%v), want the /pack install error", m.status, m.statusErr)
	}
	if n := strings.Count(plainLog(m), `"nosuchpack" is not a catalog pack`); n != 1 {
		t.Fatalf("the error should be printed once, got %d:\n%s", n, plainLog(m))
	}
	m = slashEnter(t, m, "/status zzzz")
	if !m.statusErr || !strings.Contains(m.status, "no such run") {
		t.Fatalf("footer status = %q (err=%v), want the /status zzzz error", m.status, m.statusErr)
	}
	m.inflight = 1 // a run in flight must not change how an unknown skill is reported
	m = slashEnter(t, m, "/run nosuchskill")
	if !m.statusErr || !strings.Contains(m.status, "nosuchskill") {
		t.Fatalf("footer status = %q (err=%v), want the /run nosuchskill error", m.status, m.statusErr)
	}
	if !strings.Contains(ansi.Strip(m.viewFooter(200)), "nosuchskill") {
		t.Fatalf("the footer should show the newest error:\n%s", ansi.Strip(m.viewFooter(200)))
	}
}

// TestRunsPaneShortStatusAtNarrowWidth: at 80 columns the runs pane switches
// to the short status word ("stopped") instead of cutting "interrupted" to
// "interrupt…"; a wide pane keeps the full label.
func TestRunsPaneShortStatusAtNarrowWidth(t *testing.T) {
	m := model{width: 80, height: 30, keys: defaultKeys(), helpModel: help.New()}
	ok, score := true, 10
	at := time.Now().Add(-3 * time.Hour)
	m.snap.skills = []*skill.Skill{{Name: "digest", Enabled: true}}
	m.snap.runs = []*ledger.Record{
		{ID: "run_1_digest_aaaaaa", Skill: "digest", Status: ledger.StatusPartial, Error: "interrupted by operator", CreatedAt: at},
		{ID: "run_2_digest_bbbbbb", Skill: "research-brief", Status: ledger.StatusCompleted, SkillSuccess: &ok, Score: &score, CreatedAt: at},
	}
	view := ansi.Strip(m.View())
	if strings.Contains(view, "interrupt…") {
		t.Fatalf("the status was cut instead of shortened:\n%s", view)
	}
	if !strings.Contains(view, "stopped") {
		t.Fatalf("the narrow runs pane should show the short status:\n%s", view)
	}
	if c := runColumns(m.snap.runs, 120); c.short || !strings.Contains(c.row("", m.snap.runs[0]), "interrupted") {
		t.Fatalf("a wide pane keeps the full label, got %+v %q", c, c.row("", m.snap.runs[0]))
	}
}

// TestSplashCompactOnTinyTerminal: a terminal too small for the block wordmark
// (12x40, 8x30) gets the compact splash - logo and version whole, nothing cut
// mid-glyph - instead of a clipped logo; a normal terminal keeps the wordmark.
func TestSplashCompactOnTinyTerminal(t *testing.T) {
	cfg := &config.File{}
	cfg.OMP.Provider = "anthropic"
	big := ansi.Strip(model{cfg: cfg, splashActive: true, width: 80, height: 24}.View())
	for _, sz := range [][2]int{{12, 40}, {8, 30}, {3, 20}} {
		h, w := sz[0], sz[1]
		view := ansi.Strip(model{cfg: cfg, splashActive: true, width: w, height: h}.View())
		if got := lipgloss.Height(view); got != h {
			t.Fatalf("%dx%d: splash is %d rows", h, w, got)
		}
		for _, l := range strings.Split(view, "\n") {
			if ansi.StringWidth(l) > w {
				t.Fatalf("%dx%d: row wider than the terminal: %q", h, w, l)
			}
		}
		if !strings.Contains(view, "Aeon Next") || !strings.Contains(view, "Stable") {
			t.Fatalf("%dx%d: the compact splash should show the logo and version:\n%s", h, w, view)
		}
		if strings.Contains(view, "█") {
			t.Fatalf("%dx%d: the block wordmark should not be drawn clipped:\n%s", h, w, view)
		}
	}
	if !strings.Contains(big, "█") {
		t.Fatalf("a normal terminal keeps the block wordmark:\n%s", big)
	}
}

// TestConsoleCancelHintOnlyWhileInFlight: the console offers "ctrl+x cancel"
// only while its bound run is in flight, not on a finished run.
func TestConsoleCancelHintOnlyWhileInFlight(t *testing.T) {
	done := &ledger.Record{ID: "run_1_digest_aaaaaa", Skill: "digest", Status: ledger.StatusCompleted}
	live := &ledger.Record{ID: "run_2_digest_bbbbbb", Skill: "digest", Status: ledger.StatusRunning}
	m := model{width: 80, height: 24, consoleActive: true, consoleSkill: "digest", keys: defaultKeys(), helpModel: help.New()}
	m.snap.runs = []*ledger.Record{live, done}
	m.consoleRunID = done.ID
	if v := ansi.Strip(m.viewConsole(80, 20)); strings.Contains(v, "ctrl+x") {
		t.Fatalf("a finished run's console should not offer ctrl+x:\n%s", v)
	}
	m.consoleRunID = live.ID
	if v := ansi.Strip(m.viewConsole(80, 20)); !strings.Contains(v, "ctrl+x cancel") {
		t.Fatalf("an in-flight run's console should offer ctrl+x:\n%s", v)
	}
}

// TestQuitMidTurnNotPersisted: a /quit typed while a settings turn streams is
// not saved into the transcript (it landed between the operator's message and
// the reply that settled after it).
func TestQuitMidTurnNotPersisted(t *testing.T) {
	m := startBlockingTurn(t)
	m = slashEnter(t, m, "/quit")
	if !m.quitting && !m.chatCancelled {
		t.Fatal("/quit mid-turn should cancel the turn and quit")
	}
	done := waitForDone(t, m.chatEvents)
	m, _ = upd(t, m, done)
	log, _, ok := loadPersistedChat(m.cfg.WorkspaceDir)
	if !ok {
		t.Fatal("the transcript should be saved")
	}
	joined := ansi.Strip(strings.Join(log, "\n"))
	if strings.Contains(joined, "/quit") {
		t.Fatalf("/quit was persisted:\n%s", joined)
	}
	if !strings.Contains(joined, "make it daily") {
		t.Fatalf("the operator's message should still be saved:\n%s", joined)
	}
}

// wizardModel is a model over a freshly scaffolded workspace with the wizard
// open, and the aeon.toml path.
func wizardModel(t *testing.T) (model, string) {
	t.Helper()
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "aeon.toml")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	m := model{cfg: cfg}
	m.initChat()
	m.startWizard()
	return m, path
}

// wizardPickProvider picks provider val on the wizard's first step.
func wizardPickProvider(t *testing.T, m model, val string) model {
	t.Helper()
	for i, c := range m.wiz.choices {
		if c.val == val {
			m.wiz.cursor = i
		}
	}
	tm, _ := m.updateWizard(tea.KeyMsg{Type: tea.KeyEnter})
	return tm.(model)
}

// TestWizardDoneLineWithoutDescription: finishing the wizard with a blank
// description does not promise that omp will write STRATEGY.md (nothing seeds
// it); with a description it still does.
func TestWizardDoneLineWithoutDescription(t *testing.T) {
	m, _ := wizardModel(t)
	m = wizardPickProvider(t, m, "anthropic")
	tm, _ := m.updateWizard(tea.KeyMsg{Type: tea.KeyEsc}) // blank description
	m = tm.(model)
	if log := plainLog(m); strings.Contains(log, "omp will write STRATEGY.md") {
		t.Fatalf("a blank description should not promise STRATEGY.md:\n%s", log)
	}

	m, _ = wizardModel(t)
	m = wizardPickProvider(t, m, "anthropic")
	m.wiz.input.SetValue("ship fast")
	tm, _ = m.updateWizard(tea.KeyMsg{Type: tea.KeyEsc})
	m = tm.(model)
	if log := plainLog(m); !strings.Contains(log, "omp will write STRATEGY.md") {
		t.Fatalf("a description should still promise STRATEGY.md:\n%s", log)
	}
}

// TestWizardCtrlCAppliesNothing: ctrl+c mid-wizard (step 2 of 7) quits without
// applying the answers entered so far; aeon.toml is left as scaffolded.
func TestWizardCtrlCAppliesNothing(t *testing.T) {
	m, path := wizardModel(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m = wizardPickProvider(t, m, "openrouter")
	m.wiz.input.SetValue("ship fast")
	_, cmd := m.updateWizard(tea.KeyMsg{Type: tea.KeyCtrlC})
	if !isQuit(cmd) {
		t.Fatal("ctrl+c in the wizard should quit")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("ctrl+c applied wizard answers to aeon.toml:\n%s", after)
	}
}

// TestLoginPickerErrorWrapsInBox: a long login picker error wraps inside the
// box, so its real reason (the tail) is on screen instead of cut at the edge.
func TestLoginPickerErrorWrapsInBox(t *testing.T) {
	m := model{width: 80, height: 24, activeOverlay: overlayLoginPick, loginAction: "login"}
	m.loginProviders = []string{"anthropic  Anthropic"}
	m.loginErr = "provider catalog unavailable (omp auth-broker list): exec: omp not found in PATH; run /omp setup to fetch the pinned build REASON-TAIL"
	view := ansi.Strip(m.viewLoginPick(80, 20))
	if !strings.Contains(view, "REASON-TAIL") {
		t.Fatalf("the error tail should wrap into view:\n%s", view)
	}
	for _, l := range strings.Split(view, "\n") {
		if ansi.StringWidth(l) > 80 {
			t.Fatalf("row wider than the frame: %q", l)
		}
	}
}

// TestSlashPopupLongLabelKeepsDescription: in the "/r" popup the long
// `/run <skill> [--no-git] ...` label is cut with an ellipsis so its description
// still shows, and every description (the /react row too) starts in the same
// column.
func TestSlashPopupLongLabelKeepsDescription(t *testing.T) {
	var sugs []suggestion
	for _, c := range slashCmds {
		if strings.HasPrefix(c.name, "/r") {
			label := c.name
			if c.args != "" {
				label += " " + c.args
			}
			sugs = append(sugs, suggestion{insert: c.name, label: label, desc: c.desc})
		}
	}
	rows := popupRows(sugs, 0, 76)
	col := -1
	for i, r := range rows {
		plain := ansi.Strip(r)
		desc := sugs[i].desc
		at := strings.Index(plain, desc)
		if at < 0 {
			// The description may be cut at the right edge; its start must show.
			at = strings.Index(plain, desc[:min(len(desc), 12)])
		}
		if at < 0 {
			t.Fatalf("row %q lost its description %q", plain, desc)
		}
		at = ansi.StringWidth(plain[:at])
		if col == -1 {
			col = at
		} else if at != col {
			t.Fatalf("description of %q starts at column %d, want %d:\n%s", sugs[i].label, at, col, ansi.Strip(strings.Join(rows, "\n")))
		}
	}
}

// TestInstallPromptNamesPathOnce: installing a pack by path or URL names the
// source once; a catalog name still shows where it resolves.
func TestInstallPromptNamesPathOnce(t *testing.T) {
	p := installPrompt(packInstallReq{name: "./packs-src/mine", src: "./packs-src/mine"})
	if strings.Count(p, "./packs-src/mine") != 1 {
		t.Fatalf("the path should appear once: %q", p)
	}
	p = installPrompt(packInstallReq{name: "research", src: "examples/research"})
	if !strings.Contains(p, "research from examples/research") {
		t.Fatalf("a catalog pack should show its source: %q", p)
	}
}

// TestSkillTablesCapNameColumn: one long skill name no longer widens the SKILL
// column of /health and /skills past an 80-column overlay (every row wrapped);
// the name is cut with an ellipsis like /rank.
func TestSkillTablesCapNameColumn(t *testing.T) {
	long := "an-extremely-long-skill-name-for-the-table"
	check := func(name, out string) {
		t.Helper()
		plain := ansi.Strip(out)
		if !strings.Contains(plain, "…") || strings.Contains(plain, long) {
			t.Fatalf("%s: the long name should be cut with an ellipsis:\n%s", name, plain)
		}
		for _, l := range strings.Split(plain, "\n") {
			if w := ansi.StringWidth(l); w > 76 {
				t.Fatalf("%s: row is %d columns, wraps in an 80-column overlay: %q", name, w, l)
			}
		}
	}
	check("/health", renderHealth([]health.Row{
		{Rank: 1, Skill: long, Runs: 12, Successes: 11, Failures: 1, AvgScore: 7.5, ScoredRuns: 10, LastScore: 8},
		{Rank: 2, Skill: "digest", Runs: 3, Successes: 3},
	}, 80))
	check("/skills", renderSkills([]*skill.Skill{
		{Name: long, Enabled: true, Schedule: "0 9 * * *", WriteScope: "own-memory", Tools: []string{"read", "grep"}},
		{Name: "digest", Schedule: "0 8 * * *", WriteScope: "own-memory"},
	}, 80))
	// A wide overlay has the room, so the whole name shows.
	for name, out := range map[string]string{
		"/health": renderHealth([]health.Row{{Rank: 1, Skill: long, Runs: 1, Successes: 1}}, 160),
		"/skills": renderSkills([]*skill.Skill{{Name: long, Enabled: true}}, 160),
	} {
		if !strings.Contains(ansi.Strip(out), long) {
			t.Fatalf("%s at 160 columns should show the whole name:\n%s", name, ansi.Strip(out))
		}
	}
}
