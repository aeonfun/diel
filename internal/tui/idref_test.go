package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/textinput"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

func idRefModel() model {
	m := model{
		focus: focusChat,
		snap: snapshot{runs: []*ledger.Record{
			{ID: "run_20260911T101010Z_digest_a1b2c3", Skill: "digest", Status: "completed"},
			{ID: "run_20260911T090000Z_heartbeat_d4e5f6", Skill: "heartbeat", Status: "running"},
		}},
	}
	m.chatInput = textinput.New()
	return m
}

// TestRunRef resolves a run by its short handle, full id, and reports nil for an
// unknown reference.
func TestRunRef(t *testing.T) {
	m := idRefModel()
	if r := m.runRef("a1b2c3"); r == nil || r.Skill != "digest" {
		t.Fatalf("short handle a1b2c3 should resolve to digest, got %v", r)
	}
	if r := m.runRef("run_20260911T090000Z_heartbeat_d4e5f6"); r == nil || r.Skill != "heartbeat" {
		t.Fatal("full id should resolve")
	}
	if r := m.runRef("nope"); r != nil {
		t.Fatalf("unknown ref should be nil, got %v", r)
	}
}

// TestSlashTraceByID opens the trace overlay for an explicit run id.
func TestSlashTraceByID(t *testing.T) {
	m := idRefModel()
	tm, _ := m.execSlash("/trace a1b2c3")
	m = tm.(model)
	if m.activeOverlay != overlayTrace || m.overlayArg != "run_20260911T101010Z_digest_a1b2c3" {
		t.Fatalf("/trace a1b2c3 should open trace for that run; overlay=%v arg=%q", m.activeOverlay, m.overlayArg)
	}
}

// TestSlashReactByID reacts on a run given by id, and rejects a missing rank.
func TestSlashReactByID(t *testing.T) {
	m := idRefModel()
	tm, cmd := m.execSlash("/react up d4e5f6")
	m = tm.(model)
	if m.inflight != 1 || cmd == nil {
		t.Fatalf("/react up d4e5f6 should dispatch a reaction; inflight=%d cmd=%v", m.inflight, cmd)
	}

	m2 := idRefModel()
	before := len(m2.chatLog)
	tm, _ = m2.execSlash("/react d4e5f6")
	m2 = tm.(model)
	if m2.inflight != 0 || len(m2.chatLog) <= before {
		t.Fatal("/react without a rank should print usage and not dispatch")
	}
}

// TestTraceAutocomplete suggests short run handles after "/trace ".
func TestTraceAutocomplete(t *testing.T) {
	m := idRefModel()
	m.chatInput.SetValue("/trace a1")
	sugs := m.chatSuggestions()
	if len(sugs) != 1 || sugs[0].insert != "/trace a1b2c3" {
		t.Fatalf("/trace a1 should suggest /trace a1b2c3, got %+v", sugs)
	}
}

// TestRunsRowShowsID renders the runs panel and checks the short id is shown.
func TestRunsRowShowsID(t *testing.T) {
	m := idRefModel()
	m.focus = focusRuns
	view := m.viewRuns(40, 10)
	if !strings.Contains(view, "a1b2c3") {
		t.Fatalf("runs panel should show the short run id; got:\n%s", view)
	}
}
