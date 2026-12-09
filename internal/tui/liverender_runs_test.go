package tui

// Regressions from live PTY tests of the TUI: the runs list and run console
// follow the run itself (cursor by id, console bound to its record), an
// auto-started run does not cover an open view, and run text keeps the short
// handle every command takes.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/skill"
)

func TestLoadedMsgAnchorsCursorsByIdentity(t *testing.T) {
	a := &ledger.Record{ID: "run_1_x_aaaaaa", Skill: "x"}
	b := &ledger.Record{ID: "run_1_y_bbbbbb", Skill: "y"}
	c := &ledger.Record{ID: "run_2_z_cccccc", Skill: "z"}
	m := model{focus: focusRuns, cursor: 1, skillCursor: 1}
	m.snap.runs = []*ledger.Record{a, b}
	m.snap.skills = []*skill.Skill{{Name: "alpha"}, {Name: "beta"}}

	next := snapshot{runs: []*ledger.Record{c, a, b}, skills: []*skill.Skill{{Name: "aardvark"}, {Name: "alpha"}, {Name: "beta"}}}
	m, _ = upd(t, m, loadedMsg{snap: next})
	if r := m.selectedRun(); r == nil || r.ID != b.ID {
		t.Fatalf("selection should stay on run b after a new run lands on top, got %v", r)
	}
	if s := m.selectedSkill(); s == nil || s.Name != "beta" {
		t.Fatalf("skill selection should stay on beta, got %v", s)
	}
	// The selected run is gone: fall back to clamping the row.
	m, _ = upd(t, m, loadedMsg{snap: snapshot{runs: []*ledger.Record{c}}})
	if m.cursor != 0 {
		t.Fatalf("cursor should clamp when its run disappears, got %d", m.cursor)
	}
}

func TestPumpedRunKeepsOverlayOpen(t *testing.T) {
	m := model{runQueue: []runReq{{skill: "digest"}}, activeOverlay: overlayGrants}
	m, _ = upd(t, m, tickMsg(time.Time{}))
	if m.runCancel == nil {
		t.Fatal("the queued run should start")
	}
	if m.consoleActive || m.activeOverlay != overlayGrants {
		t.Fatalf("an auto-started run must not replace the open overlay (console=%v overlay=%v)", m.consoleActive, m.activeOverlay)
	}
	if !strings.Contains(plainLog(m), "started digest - L to watch") {
		t.Fatalf("the auto-start should leave a transcript note:\n%s", plainLog(m))
	}

	plain := model{runQueue: []runReq{{skill: "digest"}}}
	plain, _ = upd(t, plain, tickMsg(time.Time{}))
	if !plain.consoleActive {
		t.Fatal("on the plain dashboard an auto-started run opens its console")
	}
}

func TestPumpKeepsCompletionStatus(t *testing.T) {
	m := model{inflight: 1, runCancel: func() {}, runQueue: []runReq{{skill: "b"}}, activeOverlay: overlayGrants}
	m, _ = upd(t, m, actionMsg{status: "a completed (abc123)", settlesRun: true})
	if m.status != "a completed (abc123)" {
		t.Fatalf("pump overwrote the completion status: %q", m.status)
	}
	if !strings.Contains(plainLog(m), "started b") {
		t.Fatalf("pumped start should be noted in the transcript:\n%s", plainLog(m))
	}
}

func TestLiveConsoleIgnoresPreviousRun(t *testing.T) {
	ws := t.TempDir()
	t0 := time.Now()
	pinClock(t, t0)
	ok := true
	old := &ledger.Record{ID: "run_0_choosy_old111", Skill: "choosy", Status: ledger.StatusCompleted, SkillSuccess: &ok,
		CreatedAt: t0.Add(-10 * time.Minute), UpdatedAt: t0.Add(-9 * time.Minute)}
	out := filepath.Join(ws, "output", "choosy", "latest.md")
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, []byte("OLD OUTPUT"), 0o644); err != nil {
		t.Fatal(err)
	}
	past := t0.Add(-9 * time.Minute)
	_ = os.Chtimes(out, past, past)

	m := model{cfg: &config.File{WorkspaceDir: ws}}
	m.snap.runs = []*ledger.Record{old}
	tm, _ := m.openLiveConsole("choosy")
	m = tm.(model)
	body := ansi.Strip(m.consoleContent())
	if !strings.Contains(body, "starting") || strings.Contains(body, "completed") {
		t.Fatalf("before the new record lands the console reads starting, got:\n%s", body)
	}
	if strings.Contains(body, "OLD OUTPUT") || !strings.Contains(body, "(no output yet)") {
		t.Fatalf("the previous run's output must not show as the new run's:\n%s", body)
	}

	// The new record lands; the console binds to it (not the old one).
	fresh := &ledger.Record{ID: "run_1_choosy_new222", Skill: "choosy", Status: ledger.StatusRunning, CreatedAt: t0.Add(time.Second)}
	m, _ = upd(t, m, loadedMsg{snap: snapshot{runs: []*ledger.Record{fresh, old}}})
	m.refreshConsole()
	if m.consoleRunID != fresh.ID {
		t.Fatalf("console should bind to the new run, got %q", m.consoleRunID)
	}
	if body := ansi.Strip(m.consoleContent()); !strings.Contains(body, "running") || !strings.Contains(body, "new222") {
		t.Fatalf("console should show the new run:\n%s", body)
	}
}

func TestConsoleElapsedFrozenAndInterruptedLabel(t *testing.T) {
	t0 := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	pinClock(t, t0)
	no := false
	done := t0.Add(-40 * time.Second)
	r := &ledger.Record{ID: "run_0_digest_abc123", Skill: "digest", Status: ledger.StatusCompleted, SkillSuccess: &no,
		Error: "run interrupted before it finished", CreatedAt: t0.Add(-100 * time.Second), UpdatedAt: done, CompletedAt: &done}
	m := model{}
	m.snap.runs = []*ledger.Record{r}
	tm, _ := m.openConsoleRun(r)
	m = tm.(model)
	body := ansi.Strip(m.consoleContent())
	if !strings.Contains(body, "60s") {
		t.Fatalf("elapsed should run from created to completed (60s), got:\n%s", body)
	}
	if !strings.Contains(body, "interrupted") || strings.Contains(body, "completed") {
		t.Fatalf("an interrupted run should read interrupted, got:\n%s", body)
	}
	started := time.Now()
	if runStatusLabel(&ledger.Record{Status: ledger.StatusCompleted, SkillSuccess: &no, Error: "omp exit 1", Deadline: &started}) != ledger.StatusFailed {
		t.Fatal("a plain failure is not interrupted, and reads failed, not completed")
	}
	if got := runStatusLabel(&ledger.Record{Status: ledger.StatusCompleted, SkillSuccess: &no, Error: "not signed in to any model provider"}); got != ledger.StatusSkipped {
		t.Fatalf("a run refused before it started reads %q, want skipped", got)
	}
}

func TestConsoleKeyBindsSelectedRun(t *testing.T) {
	newer := &ledger.Record{ID: "run_2_digest_new999", Skill: "digest", Status: ledger.StatusRunning}
	older := &ledger.Record{ID: "run_1_digest_old111", Skill: "digest", Status: ledger.StatusCompleted}
	m := model{focus: focusRuns, cursor: 1}
	m.snap.runs = []*ledger.Record{newer, older}
	m, _ = upd(t, m, keyPress("L"))
	if !m.consoleActive || m.consoleRunID != older.ID {
		t.Fatalf("L should bind the console to the selected run, got %q", m.consoleRunID)
	}
}

func TestReactStatusKeepsShortHandle(t *testing.T) {
	m := newReactModel(t)
	gitIn(t, m.cfg.WorkspaceDir, "init", "-q")
	gitIn(t, m.cfg.WorkspaceDir, "-c", "user.email=t@example.com", "-c", "user.name=t", "add", "-A")
	gitIn(t, m.cfg.WorkspaceDir, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-qm", "init")
	rec := &ledger.Record{ID: "run_20260923T080000Z_followup-patrol_abc123", Skill: "followup-patrol", Status: ledger.StatusCompleted}
	if err := ledger.New(m.cfg.WorkspaceDir).Save(rec); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@example.com")
	msg := reactCmd(m.cfg, rec.ID, "up")().(actionMsg)
	if msg.isErr || !strings.Contains(msg.status, "abc123") {
		t.Fatalf("status should carry the run's short handle, got %q", msg.status)
	}
	if len(rec.ID) <= 28 {
		t.Fatal("fixture id should be longer than the old 28-column cut")
	}
}

func TestRunsListAgeUsesCreatedTime(t *testing.T) {
	now := time.Now()
	r := &ledger.Record{ID: "run_1_digest_abc123", Skill: "digest", Status: ledger.StatusRunning,
		CreatedAt: now.Add(-3 * time.Hour), UpdatedAt: now}
	m := model{focus: focusRuns}
	m.snap.runs = []*ledger.Record{r}
	if got := ansi.Strip(m.viewRuns(60, 6)); !strings.Contains(got, "3h") {
		t.Fatalf("age should come from the created time (3h), got:\n%s", got)
	}
	title, _ := m.outputTarget()
	if !strings.Contains(title, "abc123") {
		t.Fatalf("output title should carry the short handle, got %q", title)
	}
}

func TestRunsAndSkillsColumnsAt80(t *testing.T) {
	five := 5
	ok := true
	now := time.Now()
	m := model{focus: focusRuns}
	m.snap.runs = []*ledger.Record{{ID: "run_1_choosy_abc123", Skill: "choosy", Status: "completed", SkillSuccess: &ok, Score: &five,
		CreatedAt: now.Add(-3 * time.Minute)}}
	m.snap.skills = []*skill.Skill{{Name: "followup-patrol", Schedule: "0 9 * * *", Model: "small"}}
	runs := ansi.Strip(m.viewRuns(40, 6)) // the runs panel at 80 cols, sidebar hidden
	for _, want := range []string{"abc123", "choosy", "★5", "3m"} {
		if !strings.Contains(runs, want) {
			t.Fatalf("runs row at 80 cols missing %q:\n%s", want, runs)
		}
	}
	skills := ansi.Strip(m.viewSkills(40, 6))
	if !strings.Contains(skills, "small") {
		t.Fatalf("skills row at 80 cols should keep the model readable:\n%s", skills)
	}
	wide := ansi.Strip(m.viewSkills(60, 6))
	if !strings.Contains(wide, "followup-patrol ") {
		t.Fatalf("a wider panel should not truncate the name:\n%s", wide)
	}
}
