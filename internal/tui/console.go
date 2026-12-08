package tui

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// The run console is a live view over a single skill run: it watches the two
// things that actually update while a run is in flight - the ledger record's
// status and the skill's own output/<skill>/latest.md - and refreshes them on a
// 1s tick. omp.jsonl grows as the run goes, but a message is written only once
// it ends, so the console builds on the record and the output file instead.

// consoleTickMsg drives the console's own fast (1s) refresh while it is open and
// a run is still in flight, distinct from the dashboard's 2s snapshot tick.
type consoleTickMsg time.Time

// consoleTick schedules the next console refresh one second out, matching the
// tea.Tick pattern the dashboard tick uses.
func consoleTick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return consoleTickMsg(t) })
}

// runInFlight reports whether a run has not yet settled a terminal status - it
// is still planned/dispatched/acknowledged/running, so the console keeps its
// fast tick alive to show the record advance. The terminal set (completed, lost,
// partial) is what a run settles to before its lock is released.
func runInFlight(r *ledger.Record) bool {
	switch r.Status {
	case ledger.StatusCompleted, ledger.StatusLost, ledger.StatusPartial:
		return false
	}
	return true
}

// consoleSkew is the clock slack allowed when matching a run record (or its
// output file) to the moment the console was launched: the runner stamps the
// record a beat after the TUI dispatches it, and file mtimes can trail the
// ledger clock slightly.
const consoleSkew = 2 * time.Second

// openConsole opens the run console over the dashboard to watch skill: it binds
// to the skill's most recent run (the in-flight one when there is one), or, when
// the skill has no run yet, to the first run that lands after now.
func (m model) openConsole(skill string) (tea.Model, tea.Cmd) {
	m = m.initConsole(skill)
	if r := m.consoleRun(); r != nil {
		m.consoleRunID = r.ID
	} else {
		m.consoleLive = true
	}
	m.refreshConsole()
	return m, consoleTick()
}

// openConsoleRun opens the console bound to one specific run (L on the runs
// list), so its header, elapsed clock, and output are that run's, not whatever
// ran last.
func (m model) openConsoleRun(r *ledger.Record) (tea.Model, tea.Cmd) {
	m = m.initConsole(r.Skill)
	m.consoleRunID = r.ID
	m.refreshConsole()
	return m, consoleTick()
}

// openLiveConsole opens the console for a run being launched right now. It
// binds only to a record created at or after the launch, so until the new
// record lands it reads "starting" instead of showing the previous run's status
// and output under the new run's name.
func (m model) openLiveConsole(skill string) (tea.Model, tea.Cmd) {
	m = m.initConsole(skill)
	m.consoleLive = true
	m.refreshConsole()
	return m, consoleTick()
}

// initConsole resets the console state and builds its viewport the same way
// openOutput does.
func (m model) initConsole(skill string) model {
	w := m.width
	if w <= 0 {
		w = 80
	}
	vp := viewport.New(w, m.bodyViewportHeight())
	vp.SetHorizontalStep(hscrollStep) // long output lines are reachable via ←/→
	m.consoleVP = vp
	m.consoleActive = true
	m.consoleSkill = skill
	m.consoleStart = nowFunc()
	m.consoleRunID = ""
	m.consoleLive = false
	m.consoleFailed, m.consoleFailedAt = "", time.Time{}
	return m
}

// consoleRun is the ledger record the console is bound to. A bound id wins; a
// live launch matches only a run of consoleSkill created at or after the launch
// (newest first); otherwise it is the most recent run of consoleSkill,
// preferring one still in flight. snap.runs is sorted newest-first. nil when the
// run has not landed in the ledger yet (the window right after launch).
func (m model) consoleRun() *ledger.Record {
	if m.consoleRunID != "" {
		for _, r := range m.snap.runs {
			if r.ID == m.consoleRunID {
				return r
			}
		}
		return nil
	}
	if m.consoleLive {
		since := m.consoleStart.Add(-consoleSkew)
		for _, r := range m.snap.runs {
			if r.Skill == m.consoleSkill && !runCreated(r).Before(since) {
				return r
			}
		}
		return nil
	}
	var recent *ledger.Record
	for _, r := range m.snap.runs {
		if r.Skill != m.consoleSkill {
			continue
		}
		if runInFlight(r) {
			return r
		}
		if recent == nil {
			recent = r // newest settled match; kept when no in-flight run exists
		}
	}
	return recent
}

// runCreated is when a run started: its created time, falling back to the last
// update for a record written before created_at existed.
func runCreated(r *ledger.Record) time.Time {
	if !r.CreatedAt.IsZero() {
		return r.CreatedAt
	}
	return r.UpdatedAt
}

// runEnded is when a settled run finished (its completed time, else its last
// update); zero while it is still in flight.
func runEnded(r *ledger.Record) time.Time {
	if runInFlight(r) {
		return time.Time{}
	}
	if r.CompletedAt != nil && !r.CompletedAt.IsZero() {
		return *r.CompletedAt
	}
	return r.UpdatedAt
}

// runInterrupted reports a run the operator or host stopped mid-flight: the
// runner settles it with skill_success false and an "interrupted" error (a
// cancelled context), which reads as a plain failure under the raw status.
func runInterrupted(r *ledger.Record) bool {
	if r == nil || runInFlight(r) || (r.SkillSuccess != nil && *r.SkillSuccess) {
		return false
	}
	e := strings.ToLower(r.Error)
	return strings.Contains(e, "interrupt") || strings.Contains(e, "cancel")
}

// runStatusLabel is the status word shown for a run: "interrupted" for a run
// that was stopped, "skipped" for one a gate refused before it started, else
// its ledger status.
func runStatusLabel(r *ledger.Record) string {
	if runInterrupted(r) {
		return "interrupted"
	}
	return ledger.DisplayStatus(r)
}

// consoleElapsed is the run's age for the header: from the run's own created
// time, frozen at its end once it settles; before the record lands it counts
// from the launch.
func (m model) consoleElapsed(r *ledger.Record) time.Duration {
	start, end := m.consoleStart, m.consoleFailedAt
	if r != nil {
		if c := runCreated(r); !c.IsZero() {
			start = c
		}
		end = runEnded(r)
	}
	if start.IsZero() {
		return 0
	}
	if end.IsZero() {
		end = nowFunc()
	}
	if d := end.Sub(start); d > 0 {
		return d
	}
	return 0
}

// consoleOutputText is the body under the header: output that belongs to the
// bound run only. A settled run shows its own recorded result file; otherwise
// output/<skill>/latest.md counts only when it was written during this run
// (mtime at or after the run started, and not after it ended), because an older
// file is the previous run's result.
func (m model) consoleOutputText(r *ledger.Record) string {
	noOutput := dimStyle.Render("(no output yet)")
	if r == nil {
		return noOutput
	}
	if !runInFlight(r) && strings.TrimSpace(r.ResultPath) != "" {
		if p := r.ResultFile(m.workspace()); p != "" {
			if _, err := os.Stat(p); err == nil {
				return readOutput(p)
			}
		}
	}
	// A settled run that stopped with an error shows that error, as the trace
	// view does, in place of "(no output yet)".
	if !runInFlight(r) && strings.TrimSpace(r.Error) != "" {
		noOutput = errStyle.Render(runStatusLabel(r)+": "+r.Error) + "\n" +
			dimStyle.Render("(no output from this run; /trace "+shortRunID(r.ID)+" shows why it stopped)")
	}
	path := m.skillOutputPath(m.consoleSkill)
	fi, err := os.Stat(path)
	if err != nil {
		return noOutput
	}
	// A latest.md the engine marked stale holds an earlier run's result: the
	// failed run rewrote it (so its mtime falls inside this run) but it is
	// never this run's output.
	if isStaleOutput(path) {
		return noOutput
	}
	if start := runCreated(r); !start.IsZero() && fi.ModTime().Before(start.Add(-consoleSkew)) {
		return noOutput
	}
	if end := runEnded(r); !end.IsZero() && fi.ModTime().After(end.Add(consoleSkew)) {
		return noOutput // a later run of the skill has rewritten it since
	}
	return readOutput(path)
}

// consoleContent assembles the console body: a status header (glyph + skill +
// status + elapsed + run handle), the latest action status on its own dim line
// when it was set after the console opened, a blank line, then the bound run's
// output. It stays robust when consoleRun is nil (the run has not reached the
// ledger yet), showing a "starting" header.
func (m model) consoleContent() string {
	glyph, st := iconBusy, inkStyle
	status := "starting"
	r := m.consoleRun()
	if r != nil {
		glyph, st = runGlyphStyle(r)
		status = runStatusLabel(r)
	} else if m.consoleFailed != "" {
		glyph, st, status = iconErr, errStyle, "did not start"
	}
	elapsed := int(m.consoleElapsed(r).Seconds())
	header := st.Render(glyph+" "+m.consoleSkill) + "  " + inkStyle.Render(status) + dimStyle.Render(fmt.Sprintf("  %ds", elapsed))
	if r != nil {
		header += dimStyle.Render("  " + shortRunID(r.ID))
	}
	var b strings.Builder
	b.WriteString(header)
	if m.statusVisible() && !m.statusAt.Before(m.consoleStart) && m.status != m.consoleFailed {
		b.WriteString("\n" + dimStyle.Render(m.status))
	}
	b.WriteString("\n\n")
	if r == nil && m.consoleFailed != "" {
		b.WriteString(errStyle.Render(m.consoleFailed))
		return b.String()
	}
	b.WriteString(m.consoleOutputText(r))
	return b.String()
}

// refreshConsole re-renders the console content into the viewport and pins it to
// the bottom, so freshly written output stays in view as the run progresses. A
// live console locks onto its run the first time the record shows up, so a
// later run of the same skill can never steal it.
func (m *model) refreshConsole() {
	if m.consoleRunID == "" && m.consoleLive {
		if r := m.consoleRun(); r != nil {
			m.consoleRunID = r.ID
		}
	}
	m.consoleVP.SetContent(m.consoleContent())
	m.consoleVP.GotoBottom()
}

// updateConsole handles keys while the console is open: ctrl+c quits (after
// interrupting the in-flight run, as the dashboard does), esc/q close
// it (the run keeps going in the background), ctrl+x cancels the in-flight run
// but leaves the console up so the operator watches it settle, and everything
// else scrolls the viewport.
func (m model) updateConsole(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m.quitOrInterrupt()
	case "esc", "q":
		m.consoleActive = false
		return m, nil
	case "ctrl+x":
		return m.cancelRun()
	}
	var cmd tea.Cmd
	m.consoleVP, cmd = m.consoleVP.Update(msg)
	return m, cmd
}

// viewConsole renders the console: a gold title, the scrollable body, and a hint
// line - the same frame as the output viewer.
func (m model) viewConsole(w, h int) string {
	m.consoleVP.Width = w
	m.consoleVP.Height = h - 2
	if m.consoleVP.Height < 1 {
		m.consoleVP.Height = 1
	}
	title := sectionHeader(truncate("run - "+m.consoleSkill, w), w, true)
	keys := "↑↓ ←→ scroll   esc close"
	if m.consoleRunLive() {
		keys = "↑↓ ←→ scroll   ctrl+x cancel   esc close"
	}
	hint := helpStyle.Render(keys)
	return lipgloss.JoinVertical(lipgloss.Left, title, m.consoleVP.View(), hint)
}

// consoleRunLive reports whether the console's run can still be cancelled: its
// record is in flight, or a launch console is still waiting for its record
// while an op is running. A console on a settled run does not offer ctrl+x.
func (m model) consoleRunLive() bool {
	if r := m.consoleRun(); r != nil {
		return runInFlight(r)
	}
	return m.consoleLive && m.inflight > 0
}

// staleOutputSentinel heads an output/<skill>/latest.md the engine marked stale
// after a run that did not finish (runner.staleBannerSentinel).
const staleOutputSentinel = "<!-- aeon-stale -->"

// isStaleOutput reports whether the output file at path starts with the
// engine's stale marker.
func isStaleOutput(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, len(staleOutputSentinel))
	n, _ := io.ReadFull(f, head)
	return string(head[:n]) == staleOutputSentinel
}
