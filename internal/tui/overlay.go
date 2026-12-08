package tui

import (
	"strings"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// overlay identifies a full-body detail view drawn over the dashboard. Overlays
// are the dashboard's escape hatch from the fixed skills|runs|status+chat layout:
// each one takes the whole body, scrolls, and closes on esc. overlayNone (the
// zero value) means no overlay is open, so a zero-value model shows the base
// layout and the quit key still reaches the nav switch.
type overlay int

const (
	overlayNone overlay = iota
	overlayRunDetail
	overlayTrace
	overlayDoctor
	overlaySelfcheck
	overlaySkillDetail
	overlayEnvelope
	overlayResources
	overlayGrants
	overlayAuth
	overlayCompute
	overlayOutbox
	overlayDaemon
	overlayIntentions
	overlayLoginPick
	overlayOMP
	overlayComputeLog
	overlayPacks
	overlayToolchain
	overlayApprovals
	overlayRank
	overlayProfile
	overlayRecall
	overlayHealth
	overlayLogs
	overlaySkills
	overlayTraceBrief
	overlayKeyHelp
	overlayUsage
	overlayCLI
)

// overlayOpensAtBottom reports whether an overlay is a log tail that should open
// on its newest (last) line rather than the oldest of the tail.
func overlayOpensAtBottom(which overlay) bool {
	return which == overlayComputeLog
}

// overlayLoadedMsg carries pre-rendered overlay content back to Update. Overlays
// fetch read-only state off the UI goroutine, render it to a lipgloss string, and
// deliver it here so a slow shell-out never blocks keypresses. A stale msg (its
// which no longer matches the open overlay) is dropped by Update.
type overlayLoadedMsg struct {
	which   overlay
	content string
}

// overlayCmd runs fn - a read-only fetch-and-render - off the UI goroutine and
// delivers its content as an overlayLoadedMsg. fn must not write files or dirty
// git; overlays are a viewing surface, so actions go through the action cmds.
func overlayCmd(which overlay, fn func() string) tea.Cmd {
	return func() tea.Msg {
		return overlayLoadedMsg{which: which, content: fn()}
	}
}

// openOverlay puts the model into a scrollable overlay showing "loading..." and
// returns the command that fetches its content. arg carries the subject (a run
// id, a skill name) so the reload path can rebuild the exact same loader.
func (m model) openOverlay(which overlay, title, arg string) (tea.Model, tea.Cmd) {
	w := m.width
	if w <= 0 {
		w = 80
	}
	vp := viewport.New(w, m.bodyViewportHeight())
	vp.SetHorizontalStep(hscrollStep) // long trace/detail lines are reachable via ←/→
	loading := dimStyle.Render("loading...")
	vp.SetContent(loading)
	m.overlayVP = vp
	m.overlayTitle = title
	m.overlayArg = arg
	m.activeOverlay = which
	// A fresh overlay starts unfiltered; the raw seed is the loading placeholder
	// until the real content lands in the overlayLoadedMsg handler.
	m.overlayRaw = loading
	m.overlayFilter = ""
	m.overlayFiltering = false
	return m, overlayCmd(which, m.overlayLoader(which, arg))
}

// overlayLoader returns the read-only fetch-and-render closure for an overlay,
// bound to cfg and the subject arg. It is the single dispatch table shared by the
// open and reload paths, so a reload can never drift from the initial fetch. It
// returns nil for overlays with no loader (the login picker). Every loadX callee
// is a pure read - no file/git writes - safe to run on the 2s-independent overlay
// goroutine. The loadX functions live in the overlay_*.go files.
func (m model) overlayLoader(which overlay, arg string) func() string {
	cfg := m.cfg
	switch which {
	case overlayRunDetail:
		return func() string { return loadRunDetail(cfg, arg) }
	case overlayTrace:
		return func() string { return loadTrace(cfg, arg) }
	case overlayDoctor:
		return func() string { return loadDoctor(cfg) }
	case overlaySelfcheck:
		return func() string { return loadSelfcheck(cfg) }
	case overlaySkillDetail:
		return func() string { return loadSkillDetail(cfg, arg) }
	case overlayEnvelope:
		return func() string { return loadEnvelope(cfg, arg) }
	case overlayResources:
		return func() string { return loadResources(cfg) }
	case overlayGrants:
		return func() string { return loadGrants(cfg) }
	case overlayAuth:
		provs := m.authProviders
		return func() string { return loadAuth(cfg) + "\n" + authLoginable(cfg, provs) }
	case overlayCompute:
		return func() string { return loadCompute(cfg) }
	case overlayOutbox:
		return func() string { return loadOutbox(cfg) }
	case overlayDaemon:
		return func() string { return loadDaemon(cfg) }
	case overlayIntentions:
		if arg == "all" {
			return func() string { return loadIntentionsAll(cfg) }
		}
		return func() string { return loadIntentions(cfg) }
	case overlayOMP:
		return func() string { return loadOMP(cfg) }
	case overlayComputeLog:
		return func() string { return loadComputeLog(cfg) }
	case overlayPacks:
		return func() string { return loadPacks(cfg) }
	case overlayToolchain:
		return func() string { return loadToolchain(cfg) }
	case overlayKeyHelp:
		keys := m.keys
		return func() string { return keyHelpText(keys) }
	case overlayCLI:
		return func() string { return loadCLI(cfg, strings.Split(arg, "\n")) }
	}
	if fn := feedbackLoader(cfg, which, arg, m.overlayWrapWidth()); fn != nil {
		return fn
	}
	return m.runsExtraLoader(which, arg)
}

// updateOverlay handles keys while a scroll overlay is open: / filters, esc/q
// close it, r reloads, everything else scrolls. The login picker is interactive
// and handled separately in updateLoginPick; a live filter is handled in
// updateOverlayFilter.
func (m model) updateOverlay(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.activeOverlay == overlayLoginPick {
		return m.updateLoginPick(msg)
	}
	if m.overlayFiltering {
		return m.updateOverlayFilter(msg)
	}
	switch msg.String() {
	case "ctrl+c":
		return m.quitOrInterrupt()
	case "esc", "q":
		m.activeOverlay = overlayNone
		return m, nil
	case "?":
		// ? toggles the key reference: it opened it, so it closes it too.
		if m.activeOverlay == overlayKeyHelp {
			m.activeOverlay = overlayNone
			return m, nil
		}
	case "/":
		m.overlayFiltering = true
		return m, nil
	case "r":
		if fn := m.overlayLoader(m.activeOverlay, m.overlayArg); fn != nil {
			loading := dimStyle.Render("loading...")
			m.overlayVP.SetContent(loading)
			m.overlayRaw = loading
			return m, overlayCmd(m.activeOverlay, fn)
		}
	}
	var cmd tea.Cmd
	m.overlayVP, cmd = m.overlayVP.Update(msg)
	return m, cmd
}

// updateOverlayFilter handles keys while the scroll-overlay filter is active:
// runes and backspace edit the query and re-apply it live, esc clears and exits
// the filter (the overlay stays open), and enter keeps the filter and exits
// filter mode. The visible lines are re-derived from overlayRaw via filterLines,
// so the underlying content is never lost.
func (m model) updateOverlayFilter(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m.quitOrInterrupt()
	case "esc":
		m.overlayFiltering = false
		m.overlayFilter = ""
		m.overlayVP.SetContent(wrapToWidth(m.overlayRaw, m.overlayWrapWidth()))
		m.overlayVP.GotoTop()
		return m, nil
	case "enter":
		m.overlayFiltering = false
		return m, nil
	case "backspace":
		m.overlayFilter = dropLastRune(m.overlayFilter)
		m.overlayVP.SetContent(wrapToWidth(filterLines(m.overlayRaw, m.overlayFilter), m.overlayWrapWidth()))
		m.overlayVP.GotoTop()
		return m, nil
	}
	if t, ok := typedText(msg); ok {
		m.overlayFilter += t
		m.overlayVP.SetContent(wrapToWidth(filterLines(m.overlayRaw, m.overlayFilter), m.overlayWrapWidth()))
		m.overlayVP.GotoTop()
	}
	return m, nil
}

// overlayWrapWidth is the column limit for wrapping overlay content: the full
// terminal width, matching the width viewOverlay hands the overlay viewport.
func (m model) overlayWrapWidth() int {
	if m.width > 0 {
		return m.width
	}
	return 80
}

// hangMark is an invisible column marker a renderer puts in a line where its
// wrapped continuation should hang (the start of a description or title column):
// wrapToWidth folds the overflow under that column instead of column 0, and
// strips the marker. A line without one hangs under its own leading indent.
const hangMark = "\x1f"

// minHangBody is the narrowest column a hanging continuation may wrap into;
// below it the line wraps flush left instead of into a sliver.
const minHangBody = 12

// wrapToWidth soft-wraps ANSI-styled content to limit columns so long lines fold
// onto the next line instead of clipping off the right edge of the viewport.
// ansi.Wrap is style-aware and hard-breaks any single token longer than limit
// (an export command, a long URL), so no text is ever lost past the edge. A
// folded line keeps its alignment: the overflow hangs under the hangMark column
// (or the line's own indent), so a table's titles and snippets stay in their
// column instead of breaking back to column 0.
func wrapToWidth(s string, limit int) string {
	if limit < 1 {
		return strings.ReplaceAll(s, hangMark, "")
	}
	lines := strings.Split(s, "\n")
	for i, ln := range lines {
		lines[i] = hangWrap(ln, limit)
	}
	return strings.Join(lines, "\n")
}

// hangWrap wraps one line to limit with a hanging indent (see wrapToWidth).
func hangWrap(line string, limit int) string {
	hang := -1
	if i := strings.Index(line, hangMark); i >= 0 {
		hang = ansi.StringWidth(line[:i])
		line = line[:i] + strings.ReplaceAll(line[i+len(hangMark):], hangMark, "")
	}
	if ansi.StringWidth(line) <= limit {
		return line
	}
	if hang < 0 {
		plain := ansi.Strip(line)
		hang = len(plain) - len(strings.TrimLeft(plain, " "))
	}
	if hang <= 0 || limit-hang < minHangBody {
		return ansi.Wrap(line, limit, "")
	}
	head := ansi.Truncate(line, hang, "")
	body := strings.Split(ansi.Wrap(ansi.TruncateLeft(line, hang, ""), limit-hang, ""), "\n")
	pad := strings.Repeat(" ", hang)
	for i := 1; i < len(body); i++ {
		body[i] = pad + body[i]
	}
	return head + strings.Join(body, "\n")
}

// filterLines narrows multi-line content to only the lines that contain q
// (case-insensitive); an empty query returns the content unchanged. Kept pure -
// no viewport, no model - so the overlay filter is testable directly and shared
// by the loaded, reload, and edit paths.
func filterLines(raw, q string) string {
	if strings.TrimSpace(q) == "" {
		return raw
	}
	ql := strings.ToLower(q)
	var out []string
	for _, ln := range strings.Split(raw, "\n") {
		if strings.Contains(strings.ToLower(ln), ql) {
			out = append(out, ln)
		}
	}
	return strings.Join(out, "\n")
}

// viewOverlay renders the active scroll overlay: a gold title, the scrollable
// content, and a hint line - the same frame as the output viewer.
func (m model) viewOverlay(w, h int) string {
	if m.activeOverlay == overlayLoginPick {
		return m.viewLoginPick(w, h)
	}
	m.overlayVP.Width = w
	m.overlayVP.Height = h - 2
	if m.overlayVP.Height < 1 {
		m.overlayVP.Height = 1
	}
	title := sectionHeader(truncate(m.overlayTitle, w), w, true)
	hint := helpStyle.Render("↑↓ ←→ scroll  / filter  r reload  esc close")
	if m.overlayFiltering || m.overlayFilter != "" {
		hint = helpStyle.Render(truncate("filter /"+m.overlayFilter+"   enter keep  esc clear", w))
	}
	return lipgloss.JoinVertical(lipgloss.Left, title, m.overlayVP.View(), hint)
}

// kv renders a "label: value" detail line: a gold label padded to width w, then
// the value in the muted ink tone. The shared building block for the detail
// overlays so every view lines its columns up the same way.
func kv(label, value string, w int) string {
	if strings.TrimSpace(value) == "" {
		value = "-"
	}
	pad := w - len([]rune(label))
	if pad < 1 {
		pad = 1
	}
	return labelStyle.Render(label) + strings.Repeat(" ", pad) + inkStyle.Render(value)
}

// typedText is the text a key adds to a one-line filter or search query:
// printable runes, and the space bar, which bubbletea reports as its own key
// type rather than as runes (so a multi-word filter like "turn 2" keeps its
// space).
func typedText(msg tea.KeyMsg) (string, bool) {
	switch msg.Type {
	case tea.KeyRunes:
		return string(msg.Runes), true
	case tea.KeySpace:
		return " ", true
	}
	return "", false
}

// dropLastRune is backspace on a filter or query: it removes the last
// character, never half of a multi-byte one.
func dropLastRune(s string) string {
	if rs := []rune(s); len(rs) > 0 {
		return string(rs[:len(rs)-1])
	}
	return s
}
