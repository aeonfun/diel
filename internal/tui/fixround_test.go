package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aeonfun/aeon-next/internal/chat"
	"github.com/aeonfun/aeon-next/internal/heartbeat"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// TestHistoryRecallWalksSlashCommands: ctrl+p steps through every history
// entry even when they are slash commands; a recalled /command keeps the
// popup shut so the popup never takes over ctrl+p/ctrl+n.
func TestHistoryRecallWalksSlashCommands(t *testing.T) {
	m := newReactModel(t)
	m.focus = focusChat
	m.chatHistory = []string{"/version", "/due", "/wake"}
	m.chatHistIdx = len(m.chatHistory)
	key := func(k tea.KeyType) {
		m, _ = upd(t, m, tea.KeyMsg{Type: k})
	}
	key(tea.KeyCtrlP)
	if v := m.chatInput.Value(); v != "/wake" || len(m.activeSuggestions()) != 0 {
		t.Fatalf("first ctrl+p = %q, popup rows %d", v, len(m.activeSuggestions()))
	}
	key(tea.KeyCtrlP)
	if v := m.chatInput.Value(); v != "/due" {
		t.Fatalf("second ctrl+p = %q, want /due", v)
	}
	key(tea.KeyCtrlP)
	key(tea.KeyCtrlN)
	if v := m.chatInput.Value(); v != "/due" {
		t.Fatalf("ctrl+n = %q, want /due", v)
	}
	// An edit ends the recall and the popup comes back.
	m = typeText(m, " ")
	m.chatInput.SetValue("/du")
	m.chatHistIdx = len(m.chatHistory)
	if len(m.activeSuggestions()) == 0 {
		t.Fatal("popup should return once the line is edited")
	}
}

// TestRunFilterMatchesShownStatus: the runs filter matches the status the list
// shows (skipped, interrupted), not only the raw ledger status.
func TestRunFilterMatchesShownStatus(t *testing.T) {
	f := false
	m := model{}
	m.snap.runs = []*ledger.Record{
		{ID: "run_1_a_aaaaaa", Skill: "a", Status: ledger.StatusCompleted, SkillSuccess: &f, Error: "interrupted by operator"},
		{ID: "run_1_b_bbbbbb", Skill: "b", Status: ledger.StatusCompleted},
	}
	m.runFilter = "interr"
	if got := m.filteredRuns(); len(got) != 1 || got[0].Skill != "a" {
		t.Fatalf("filter interr = %+v", got)
	}
}

// TestFilterKeepsSpaces: the overlay and runs filters take the space bar, and
// backspace removes a whole character.
func TestFilterKeepsSpaces(t *testing.T) {
	m := newReactModel(t)
	m.overlayRaw = "turn 1 start\nturn 2 done\n"
	m.overlayFiltering = true
	for _, k := range []tea.KeyMsg{
		{Type: tea.KeyRunes, Runes: []rune("turn")},
		{Type: tea.KeySpace, Runes: []rune{' '}},
		{Type: tea.KeyRunes, Runes: []rune("2é")},
		{Type: tea.KeyBackspace},
	} {
		tm, _ := m.updateOverlayFilter(k)
		m = tm.(model)
	}
	if m.overlayFilter != "turn 2" {
		t.Fatalf("overlay filter = %q, want %q", m.overlayFilter, "turn 2")
	}
	tm, _ := m.updateRunFilter(tea.KeyMsg{Type: tea.KeySpace})
	if got := tm.(model).runFilter; got != " " {
		t.Fatalf("run filter after space = %q", got)
	}
}

// TestConsoleFailedRunShowsError: a failed run's console shows its error, not
// a stale latest.md of an earlier run.
func TestConsoleFailedRunShowsError(t *testing.T) {
	m := newReactModel(t)
	ws := m.cfg.WorkspaceDir
	out := filepath.Join(ws, "output", "digest", "latest.md")
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, []byte(staleOutputSentinel+"\n> stale result\n\nold body\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := false
	now := time.Now()
	r := &ledger.Record{ID: "run_1_digest_35c04c", Skill: "digest", Status: ledger.StatusCompleted, SkillSuccess: &f,
		Error: "model_not_found", CreatedAt: now.Add(-time.Minute), UpdatedAt: now.Add(time.Minute)}
	m.snap.runs = []*ledger.Record{r}
	m.consoleSkill = "digest"
	got := m.consoleOutputText(r)
	if strings.Contains(got, "old body") || !strings.Contains(got, "model_not_found") {
		t.Fatalf("console body = %q", got)
	}
	if strings.Contains(readOutput(out), "aeon-stale") {
		t.Fatal("readOutput shows the raw stale marker")
	}
}

// TestConsoleLaunchFailureLeavesStarting: a launch that fails before its run
// reaches the ledger shows the error in the console, not "starting" forever.
func TestConsoleLaunchFailureLeavesStarting(t *testing.T) {
	m := newReactModel(t)
	tm, _ := m.openLiveConsole("heartbeat")
	m = tm.(model)
	m.inflight = 1
	m, _ = upd(t, m, actionMsg{status: "heartbeat: run x is completed; only a partial or failed completed run can resume", isErr: true, settlesRun: true})
	got := m.consoleContent()
	if strings.Contains(got, "starting") || !strings.Contains(got, "did not start") || !strings.Contains(got, "can resume") {
		t.Fatalf("console = %q", got)
	}
}

// TestWakeNowHeartbeatOff: /wake now with the loop off says no tick runs, as
// the CLI does.
func TestWakeNowHeartbeatOff(t *testing.T) {
	m := newReactModel(t)
	m.cfg.Heartbeat.Enabled = false
	msg := wakeNowCmd(m.cfg)().(actionMsg)
	if !strings.Contains(msg.status, "no tick runs") || strings.Contains(msg.status, "the next heartbeat tick runs") {
		t.Fatalf("wake now = %q", msg.status)
	}
}

// TestOMPStatusAccepted: /omp status opens the same overlay as /omp.
func TestOMPStatusAccepted(t *testing.T) {
	m := newReactModel(t)
	got, _ := opsSlash(m, "/omp status")
	if got.activeOverlay != overlayOMP {
		t.Fatalf("/omp status: overlay=%v log=%q", got.activeOverlay, opsLastLog(got))
	}
}

// TestIntentionAddShowsFullID: the id the TUI prints is the one the CLI takes.
func TestIntentionAddShowsFullID(t *testing.T) {
	m := newReactModel(t)
	msg := addIntentionCmd(m.cfg, "x")().(actionMsg)
	open, err := heartbeat.OpenIntentions(m.cfg.WorkspaceDir)
	if err != nil || len(open) != 1 {
		t.Fatalf("open = %v %v", open, err)
	}
	if !strings.Contains(msg.status, "added intention "+open[0].ID+" ") || !strings.HasPrefix(open[0].ID, "int-") {
		t.Fatalf("add status = %q (id %s)", msg.status, open[0].ID)
	}
}

// TestOutputUnknownSkill: /output of a name that is no skill is refused.
func TestOutputUnknownSkill(t *testing.T) {
	m := newReactModel(t)
	got, _ := opsSlash(m, "/output nosuch")
	if got.outputOpen || !strings.Contains(opsLastLog(got), "no such skill: nosuch") {
		t.Fatalf("/output nosuch: open=%v log=%q", got.outputOpen, opsLastLog(got))
	}
}

// TestRunDetailFutureDeadline: a deadline minutes ahead reads "in 4m", not "now".
func TestRunDetailFutureDeadline(t *testing.T) {
	ahead := time.Now().Add(4*time.Minute + 30*time.Second)
	if got := rdTimeStr(ahead); !strings.HasSuffix(got, "(in 4m)") {
		t.Fatalf("future = %q", got)
	}
	if got := rdTimeStr(time.Now().Add(-2 * time.Minute)); !strings.HasSuffix(got, "(2m)") {
		t.Fatalf("past = %q", got)
	}
}

// TestChatEditAsksFirst: a settings-assistant turn that edits aeon.toml shows
// the diff and asks; n discards the edit and leaves the file as it was.
func TestChatEditAsksFirst(t *testing.T) {
	m := newReactModel(t)
	path := filepath.Join(m.cfg.WorkspaceDir, "aeon.toml")
	pre, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	post := strings.Replace(string(pre), "version = 1", "version = 1\n# edited", 1)
	m.chatStreaming = true
	m, _ = upd(t, m, chatDoneMsg{res: chat.TurnResult{Assistant: "done", Pending: &chat.Pending{Before: pre, After: []byte(post)}}})
	if !m.confirmActive || m.confirmKind != "chat-apply" || m.chatPending == nil {
		t.Fatalf("confirm active=%v kind=%q", m.confirmActive, m.confirmKind)
	}
	if !strings.Contains(strings.Join(m.chatLog, "\n"), "# edited") {
		t.Fatal("the pending diff is not in the transcript")
	}
	m, _ = upd(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if m.chatPending != nil || m.confirmActive {
		t.Fatal("n should discard the pending edit")
	}
	if got, _ := os.ReadFile(path); string(got) != string(pre) {
		t.Fatal("aeon.toml changed after n")
	}
}
