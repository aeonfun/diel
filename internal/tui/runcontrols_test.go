package tui

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// newReactModel builds a runs-focused model over a fresh scaffolded workspace so
// execSlash's transcript/persist path has a real aeon.toml to write against.
func newReactModel(t *testing.T) model {
	t.Helper()
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	m := model{cfg: cfg, focus: focusRuns}
	m.initChat()
	return m
}

// TestCancelRunKey drives ctrl+x through Update: it fires the in-flight run's
// cancel, clears runCancel, and sets a settling status without quitting.
func TestCancelRunKey(t *testing.T) {
	cancelled := false
	m := model{focus: focusRuns, inflight: 1, runCancel: func() { cancelled = true }}
	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlX})
	nm := tm.(model)
	if !cancelled {
		t.Fatal("ctrl+x did not cancel the in-flight run")
	}
	if nm.runCancel != nil {
		t.Fatal("runCancel should be cleared after cancelRun")
	}
	if nm.status != "cancelling run - settling..." {
		t.Fatalf("unexpected status %q", nm.status)
	}
	if nm.statusErr {
		t.Fatal("cancel status should not be an error")
	}
	if isQuit(cmd) {
		t.Fatal("cancelRun must not quit the TUI")
	}
}

// TestCancelRunNoInflight: ctrl+x with nothing running just reports it and never
// panics.
func TestCancelRunNoInflight(t *testing.T) {
	m := model{focus: focusRuns}
	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlX})
	nm := tm.(model)
	if nm.status != "no run in flight" {
		t.Fatalf("unexpected status %q", nm.status)
	}
	if cmd != nil {
		t.Fatal("no-run cancel should not dispatch a command")
	}
}

// TestReactUpKey: + on the runs list dispatches an up-reaction on the selected
// run and shows the working indicator (inflight bumps to 1).
func TestReactUpKey(t *testing.T) {
	m := model{
		focus: focusRuns,
		snap:  snapshot{runs: []*ledger.Record{{ID: "run_abc", Skill: "heartbeat"}}},
	}
	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'+'}})
	nm := tm.(model)
	if nm.inflight != 1 {
		t.Fatalf("inflight = %d, want 1", nm.inflight)
	}
	if cmd == nil {
		t.Fatal("react should dispatch a command")
	}
}

// TestReactKeyNoRun: + with an empty run list sets a status and does not dispatch.
func TestReactKeyNoRun(t *testing.T) {
	m := model{focus: focusRuns}
	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'+'}})
	nm := tm.(model)
	if nm.inflight != 0 {
		t.Fatalf("inflight = %d, want 0 with no run selected", nm.inflight)
	}
	if cmd != nil {
		t.Fatal("react with no run should not dispatch")
	}
	if nm.status != "no run selected" {
		t.Fatalf("unexpected status %q", nm.status)
	}
}

// TestSlashReactBadArg: /react with an unrecognized argument prints the usage
// line and does not dispatch.
func TestSlashReactBadArg(t *testing.T) {
	m := newReactModel(t)
	m.snap.runs = []*ledger.Record{{ID: "run_abc", Skill: "heartbeat"}}
	before := len(m.chatLog)
	tm, cmd := m.execSlash("/react sideways")
	nm := tm.(model)
	if cmd != nil {
		t.Fatal("bad-arg /react should not dispatch")
	}
	if nm.inflight != 0 {
		t.Fatalf("bad-arg /react should not increment inflight, got %d", nm.inflight)
	}
	joined := strings.Join(nm.chatLog[before:], "\n")
	if !strings.Contains(joined, "usage: /react <up|down>") {
		t.Fatalf("expected the usage message, got:\n%s", joined)
	}
}

// TestSlashReactUp: /react up with a selected run dispatches the reaction and
// shows the working indicator.
func TestSlashReactUp(t *testing.T) {
	m := newReactModel(t)
	m.snap.runs = []*ledger.Record{{ID: "run_abc", Skill: "heartbeat"}}
	tm, cmd := m.execSlash("/react up")
	nm := tm.(model)
	if nm.inflight != 1 {
		t.Fatalf("inflight = %d, want 1", nm.inflight)
	}
	if cmd == nil {
		t.Fatal("/react up with a selected run should dispatch")
	}
}

// TestRunFilter drives the runs-list filter through Update: / enters filter mode,
// typing a substring narrows filteredRuns to the one matching run (and the cursor
// follows it), and esc clears the filter back to the full history.
func TestRunFilter(t *testing.T) {
	m := model{
		focus: focusRuns,
		snap: snapshot{runs: []*ledger.Record{
			{ID: "r1", Skill: "heartbeat"},
			{ID: "r2", Skill: "digest"},
			{ID: "r3", Skill: "scout"},
		}},
	}
	tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	m = tm.(model)
	if !m.runFiltering {
		t.Fatal("/ should enter filter mode on the runs list")
	}
	for _, r := range "dige" {
		tm, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = tm.(model)
	}
	if fr := m.filteredRuns(); len(fr) != 1 {
		t.Fatalf("filteredRuns len = %d, want 1", len(fr))
	}
	if sr := m.selectedRun(); sr == nil || sr.Skill != "digest" {
		t.Fatalf("selectedRun = %v, want the digest run", sr)
	}
	tm, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = tm.(model)
	if m.runFiltering {
		t.Fatal("esc should exit filter mode")
	}
	if m.runFilter != "" {
		t.Fatalf("esc should clear the filter, got %q", m.runFilter)
	}
	if len(m.filteredRuns()) != 3 {
		t.Fatalf("cleared filter should show all runs, got %d", len(m.filteredRuns()))
	}
}

// TestFilterLines pins the pure overlay-filter helper: only matching lines
// survive, the match is case-insensitive, and an empty query is a passthrough.
func TestFilterLines(t *testing.T) {
	raw := "alpha one\nbeta two\nalpha three\ngamma"
	if got, want := filterLines(raw, "alpha"), "alpha one\nalpha three"; got != want {
		t.Fatalf("filterLines(alpha) = %q, want %q", got, want)
	}
	if filterLines(raw, "") != raw {
		t.Fatal("empty query should return the content unchanged")
	}
	if got := filterLines(raw, "GAMMA"); got != "gamma" {
		t.Fatalf("case-insensitive match failed, got %q", got)
	}
}

// TestOverlayFilterKeys drives the scroll-overlay filter through Update: / enters
// filter mode, runes accumulate, and esc clears the query while leaving the
// overlay itself open.
func TestOverlayFilterKeys(t *testing.T) {
	m := model{activeOverlay: overlayRunDetail, overlayRaw: "alpha\nbeta\nalpha two"}
	m.overlayVP = viewport.New(40, 10)
	m.overlayVP.SetContent(m.overlayRaw)

	tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	m = tm.(model)
	if !m.overlayFiltering {
		t.Fatal("/ should enter overlay filter mode")
	}
	for _, r := range "beta" {
		tm, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = tm.(model)
	}
	if m.overlayFilter != "beta" {
		t.Fatalf("overlayFilter = %q, want beta", m.overlayFilter)
	}
	tm, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = tm.(model)
	if m.overlayFiltering {
		t.Fatal("esc should exit overlay filter mode")
	}
	if m.overlayFilter != "" {
		t.Fatalf("esc should clear the overlay filter, got %q", m.overlayFilter)
	}
	if m.activeOverlay != overlayRunDetail {
		t.Fatal("esc while filtering should keep the overlay open")
	}
}
