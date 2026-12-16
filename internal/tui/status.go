package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// Status lifetime. A footer status is a transient notice, not a permanent
// banner: it shows for statusTTL (errors for statusErrTTL, so a failure is not
// missed) and then the footer returns to the keybar. Anything that must not be
// lost (errors, busy and queue notices) is also copied into the chat transcript
// by noteStatus, so expiry never drops information.
const (
	statusTTL    = 8 * time.Second
	statusErrTTL = 20 * time.Second
)

// statusUnset is a sentinel parked in m.status while a message is handled, so the
// Update wrapper can tell "this message set a status" (even the same text again,
// which restarts its clock) from "this message left the status alone". It holds
// a control byte no real status contains, and it never survives Update.
const statusUnset = "\x00status-unset"

// nowFunc is the clock the status expiry reads; tests pin it.
var nowFunc = time.Now

// Update is the bubbletea entry point. It wraps update (the real dispatch) with
// status bookkeeping that every handler shares without having to remember it:
// a status set during the message is stamped with the time it was set (so it
// can expire) and, when it is an error or a busy/queue notice, appended to the
// chat transcript so a later status cannot overwrite it unseen.
func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	prev, prevErr := m.status, m.statusErr
	logLen := len(m.chatLog)
	m.status = statusUnset
	next, cmd := m.update(msg)
	mm, ok := next.(model)
	if !ok {
		return next, cmd
	}
	switch mm.status {
	case statusUnset:
		// Untouched by this message: keep the previous status and its clock.
		mm.status, mm.statusErr = prev, prevErr
	case "":
		mm.statusErr = false
	default:
		mm.statusAt = nowFunc()
		// A handler that already printed the status (logErr, then maybe a usage
		// line after it) must not get it appended a second time.
		if !loggedSince(mm.chatLog, logLen, mm.status) {
			mm.noteStatus(mm.status, mm.statusErr)
		}
	}
	return mm, cmd
}

// loggedSince reports whether a transcript line appended at or after index from
// already carries s.
func loggedSince(log []string, from int, s string) bool {
	if from < 0 || from > len(log) {
		return false
	}
	for _, l := range log[from:] {
		if strings.Contains(ansi.Strip(l), s) {
			return true
		}
	}
	return false
}

// statusVisible reports whether the footer should still show the status. A
// status with no timestamp (a model built directly in a test) never expires.
func (m model) statusVisible() bool {
	if m.status == "" || m.status == statusUnset {
		return false
	}
	if m.statusAt.IsZero() {
		return true
	}
	ttl := statusTTL
	if m.statusErr {
		ttl = statusErrTTL
	}
	return nowFunc().Sub(m.statusAt) < ttl
}

// statusWorthKeeping is the set of statuses copied into the transcript: every
// error, and the busy / queue / emergency-stop notices that used to vanish under
// the "working" spinner or the next run's completion line.
func statusWorthKeeping(s string, isErr bool) bool {
	if isErr {
		return true
	}
	l := strings.ToLower(s)
	for _, k := range []string{"busy", "queued", "emergency stop", "started "} {
		if strings.Contains(l, k) {
			return true
		}
	}
	return false
}

// noteStatus appends a status worth keeping to the chat transcript (error style
// for errors, dim otherwise), skipping it when the transcript's last line already
// says the same thing - a slash command that logged its own error and also set
// the status must not print it twice.
func (m *model) noteStatus(s string, isErr bool) {
	if !statusWorthKeeping(s, isErr) {
		return
	}
	m.logStatus(s, isErr)
}

// logErr prints an error line into the transcript and makes it the footer
// status too. An error that went only to the transcript left the footer showing
// whatever older status was still up (a stale error for up to statusErrTTL), so
// the newest error never reached the footer.
func (m *model) logErr(s string) {
	m.chatLog = append(m.chatLog, errStyle.Render(s))
	m.status = s
	m.statusErr = true
}

// logStatus appends s to the transcript as a status line, unfiltered (a run's
// outcome line, which statusWorthKeeping alone would drop), with the same
// last-line dedupe as noteStatus.
func (m *model) logStatus(s string, isErr bool) {
	if n := len(m.chatLog); n > 0 && strings.Contains(ansi.Strip(m.chatLog[n-1]), s) {
		return
	}
	st := dimStyle
	if isErr {
		st = errStyle
	}
	m.chatLog = append(m.chatLog, st.Render("· "+s))
	m.refreshChatVP()
}

// helpGroup is one titled block of the `?` key reference.
type helpGroup struct {
	title string
	rows  [][2]string // key, description
}

// bindingRows turns key bindings into key/description rows via their own help
// text, so the reference always matches what Update acts on.
func bindingRows(bs ...key.Binding) [][2]string {
	rows := make([][2]string, 0, len(bs))
	for _, b := range bs {
		h := b.Help()
		rows = append(rows, [2]string{h.Key, h.Desc})
	}
	return rows
}

// keyHelpText renders the full key reference shown by `?`: grouped rows with the
// key column padded so descriptions line up and a hang mark so a long
// description wraps under itself. It replaces the old one-line ShowAll help,
// which was clipped to the footer width.
func keyHelpText(k keyMap) string {
	if len(k.Quit.Keys()) == 0 {
		k = defaultKeys()
	}
	groups := []helpGroup{
		{"navigation (lists)", append(bindingRows(k.Up, k.Down, k.Focus), [2]string{"/", "filter the runs list (runs focused)"})},
		{"runs and skills (lists)", bindingRows(k.Run, k.RunVar, k.Output, k.Console, k.Detail, k.Trace, k.Perms, k.React)},
		{"actions (lists)", bindingRows(k.Toggle, k.Watchdog, k.Cancel, k.Chat, k.Palette, k.Refresh, k.Sidebar, k.Help, k.Quit)},
		{"chat", [][2]string{
			{"enter", "send, or run a /command"},
			{"/", "commands (tab completes)"},
			{"up/down", "scroll the transcript"},
			{"ctrl+p/ctrl+n", "input history"},
			{"ctrl+r", "search input history (again for older, enter keep, esc cancel)"},
			{"tab", "leave chat for the lists"},
			{"pgup/pgdown", "page the transcript"},
			{"esc", "close the popup, cancel the turn, clear the input, then leave chat"},
			{"ctrl+x", "cancel the running skill"},
			{"ctrl+c", "quit (a running skill or turn is stopped first)"},
		}},
		{"overlays", [][2]string{
			{"arrows", "scroll"},
			{"/", "filter lines (not in the output viewer)"},
			{"r", "reload (not in the output viewer)"},
			{"esc/q", "close (o also closes the output viewer)"},
		}},
		{"run console", [][2]string{
			{"arrows", "scroll"},
			{"ctrl+x", "cancel the run it watches"},
			{"esc/q", "close (the run keeps going)"},
		}},
		{"command palette", [][2]string{
			{"type", "filter commands"},
			{"up/down or ctrl+k/ctrl+j", "move"},
			{"enter", "run the command"},
			{"esc", "close"},
		}},
		{"confirm (y/n)", [][2]string{
			{"y/enter", "go ahead"},
			{"n/esc", "cancel"},
		}},
		{"runs list markers", [][2]string{
			{"?", "a choose-best run awaits a /choose pick"},
			{"!", "a run awaits /approve or /reject"},
		}},
	}
	keyW := 0
	for _, g := range groups {
		for _, r := range g.rows {
			if n := len([]rune(r[0])); n > keyW {
				keyW = n
			}
		}
	}
	var b strings.Builder
	for i, g := range groups {
		if i > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(titleStyle.Render(g.title))
		for _, r := range g.rows {
			b.WriteString("\n" + labelStyle.Render(fmt.Sprintf("  %-*s", keyW, r[0])) + "  " + hangMark + inkStyle.Render(r[1]))
		}
	}
	return b.String()
}
