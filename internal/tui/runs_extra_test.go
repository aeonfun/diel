package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/aeonfun/diel/internal/due"
	"github.com/aeonfun/diel/internal/health"
	"github.com/aeonfun/diel/internal/ledger"
	"github.com/aeonfun/diel/internal/skill"
)

// runsModel is a chat-ready model with two skills and two runs, enough for the
// run and observability slash commands to resolve names and ids.
func runsModel() model {
	m := idRefModel()
	m.snap.skills = []*skill.Skill{{Name: "digest", Enabled: true}, {Name: "heartbeat", Enabled: true}}
	return m
}

// lastChat is the newest transcript line, for asserting on an error or table.
func lastChat(m model) string {
	if len(m.chatLog) == 0 {
		return ""
	}
	return m.chatLog[len(m.chatLog)-1]
}

// pressPalette opens the palette on the first item of kind and presses enter.
func pressPalette(t *testing.T, m model, kind, arg string) model {
	t.Helper()
	items := m.buildPalette()
	idx := -1
	for i, it := range items {
		if it.kind == kind && (arg == "" || it.arg == arg) {
			idx = i
			break
		}
	}
	if idx < 0 {
		t.Fatalf("palette has no %s item: %+v", kind, items)
	}
	m.paletteOpen = true
	m.paletteItems = items
	m.paletteInput = textinput.New()
	m.paletteCursor = idx
	tm, cmd := m.updatePalette(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)
	if cmd != nil {
		t.Fatalf("palette %s must not dispatch before the confirm", kind)
	}
	return m
}

// TestPaletteOutwardActionsConfirm: watchdog, sync, enable, disable, and reconcile
// from the palette open the same y/n confirm as their keys and slash commands
// instead of firing directly; y then dispatches.
func TestPaletteOutwardActionsConfirm(t *testing.T) {
	cases := []struct {
		kind, prompt string
		enabled      bool
	}{
		{"watchdog", watchdogPrompt, true},
		{"sync", syncPrompt, true},
		{"reconcile", reconcilePrompt, true},
		{"disable", "disable skill digest?", true},
		{"enable", "enable skill digest?", false},
	}
	for _, c := range cases {
		m := newReactModel(t)
		m.snap.skills = []*skill.Skill{{Name: "digest", Enabled: c.enabled}}
		m = pressPalette(t, m, c.kind, "")
		if !m.confirmActive || m.confirmKind != c.kind {
			t.Fatalf("%s: palette should open the confirm, active=%v kind=%q", c.kind, m.confirmActive, m.confirmKind)
		}
		if m.confirmPrompt != c.prompt {
			t.Fatalf("%s: prompt = %q, want %q", c.kind, m.confirmPrompt, c.prompt)
		}
		if m.inflight != 0 {
			t.Fatalf("%s: nothing may be in flight before the y, got %d", c.kind, m.inflight)
		}
		tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
		m = tm.(model)
		if m.inflight != 1 || cmd == nil {
			t.Fatalf("%s: y should dispatch; inflight=%d cmd=%v", c.kind, m.inflight, cmd)
		}
	}
}

// TestPaletteDispatchNoLongerFiresOutward: dispatchPalette itself returns nothing
// for the confirm-gated kinds, so no path reaches them unconfirmed.
func TestPaletteDispatchNoLongerFiresOutward(t *testing.T) {
	m := newReactModel(t)
	for _, k := range []string{"watchdog", "sync", "reconcile", "enable", "disable"} {
		if cmd := m.dispatchPalette(context.Background(), paletteItem{kind: k, arg: "digest"}); cmd != nil {
			t.Fatalf("dispatchPalette(%s) must not fire without a confirm", k)
		}
	}
}

// TestSlashReconcileConfirms: /reconcile asks first and only dispatches on y.
func TestSlashReconcileConfirms(t *testing.T) {
	m := newReactModel(t)
	tm, cmd := m.execSlash("/reconcile")
	m = tm.(model)
	if !m.confirmActive || m.confirmKind != "reconcile" || cmd != nil {
		t.Fatalf("/reconcile should open the confirm; active=%v kind=%q", m.confirmActive, m.confirmKind)
	}
	tm, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	m = tm.(model)
	if m.inflight != 0 || m.status != "cancelled" {
		t.Fatalf("n should cancel reconcile; inflight=%d status=%q", m.inflight, m.status)
	}
}

// TestReactUsesOperatorFallback: the TUI's reaction leaves the operator empty so
// the runner records $DIEL_OPERATOR, not a hardcoded "operator".
func TestReactUsesOperatorFallback(t *testing.T) {
	t.Setenv("DIEL_OPERATOR", "operator")
	m := newReactModel(t)
	store := ledger.New(m.cfg.WorkspaceDir)
	rec := &ledger.Record{ID: "run_20260923T080000Z_digest_abc123", Skill: "digest", Status: ledger.StatusCompleted}
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}
	_ = reactCmd(m.cfg, rec.ID, "up")() // a commit error in a non-git dir is fine; the record is saved first
	got, err := store.Load(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Reaction == nil || got.Reaction.Operator != "operator" {
		t.Fatalf("reaction operator = %+v, want operator from DIEL_OPERATOR", got.Reaction)
	}
}

// TestRunOptionsCarryFlags: a request's flags, var, and scheduled marker map onto
// runner.Options, and every TUI run opts out of /dev/tty computer-use prompts.
func TestRunOptionsCarryFlags(t *testing.T) {
	o := runReq{skill: "digest", model: "openai-codex/gpt-6-sol", confirm: true, varStr: "x", varSet: true, noGit: true, noScore: true, noNotify: true, timeout: time.Hour}.runOptions()
	if o.Skill != "digest" || o.Model != "openai-codex/gpt-6-sol" || !o.Confirm || o.Var != "x" || !o.VarSet || !o.NoGit || !o.NoScore || !o.NoNotify || o.Timeout != time.Hour {
		t.Fatalf("manual options lost a field: %+v", o)
	}
	if o.TriggerKind != "manual" || o.Scheduled || !o.NoTTYPrompt {
		t.Fatalf("manual run: trigger=%q scheduled=%v noTTY=%v", o.TriggerKind, o.Scheduled, o.NoTTYPrompt)
	}
	s := runReq{skill: "digest", scheduled: true}.runOptions()
	if !s.Scheduled || s.TriggerKind != "" || !s.NoTTYPrompt {
		t.Fatalf("scheduled run should infer its trigger like run-due: %+v", s)
	}
}

// TestParseRunArgs covers the /run flag grammar: leading flags, -- ending them,
// a var that keeps its spacing, and errors for unknown flags and bad durations.
func TestParseRunArgs(t *testing.T) {
	req, _, err := parseRunArgs("digest", "--no-git --no-score --no-notify --timeout 90m a  b")
	if err != nil {
		t.Fatal(err)
	}
	if !req.noGit || !req.noScore || !req.noNotify || req.timeout != 90*time.Minute || req.varStr != "a  b" || !req.varSet {
		t.Fatalf("flags + var: %+v", req)
	}
	req, _, err = parseRunArgs("digest", "--timeout=2h -- --not-a-flag")
	if err != nil {
		t.Fatal(err)
	}
	if req.timeout != 2*time.Hour || req.varStr != "--not-a-flag" {
		t.Fatalf("-- should end flags: %+v", req)
	}
	req, _, err = parseRunArgs("digest", "--model openai-codex/gpt-6-sol topic")
	if err != nil || req.model != "openai-codex/gpt-6-sol" || req.varStr != "topic" {
		t.Fatalf("model override: %+v %v", req, err)
	}
	req, _, err = parseRunArgs("digest", "plain topic --no-git")
	if err != nil {
		t.Fatal(err)
	}
	if req.noGit || req.varStr != "plain topic --no-git" {
		t.Fatalf("a flag after the var starts is part of the var: %+v", req)
	}
	req, _, _ = parseRunArgs("digest", "")
	if req.varSet {
		t.Fatal("no var must leave varSet false so the config default applies")
	}
	for _, bad := range []string{"--bogus", "--timeout", "--timeout nope", "--timeout -5m", "--timeout 0s", "--no-git=1", "--model", "--model nonsense"} {
		if _, _, err := parseRunArgs("digest", bad); err == nil {
			t.Fatalf("%q should be rejected", bad)
		}
	}
}

// TestSlashRunFlagsQueue: /run and a bare /<skill> thread their flags and var
// through the queue (busy workspace, so the request is inspectable), and a bad
// flag is an error line that runs nothing.
func TestSlashRunFlagsQueue(t *testing.T) {
	m := runsModel()
	m.runCancel = func() {}
	tm, _ := m.execSlash("/run digest --no-git --timeout 10m -- --topic")
	m = tm.(model)
	if len(m.runQueue) != 1 {
		t.Fatalf("expected one queued run, got %+v", m.runQueue)
	}
	q := m.runQueue[0]
	if q.skill != "digest" || !q.noGit || q.timeout != 10*time.Minute || q.varStr != "--topic" {
		t.Fatalf("queued request lost its flags: %+v", q)
	}

	tm, _ = m.execSlash("/heartbeat --no-notify ping")
	m = tm.(model)
	if len(m.runQueue) != 2 || !m.runQueue[1].noNotify || m.runQueue[1].varStr != "ping" {
		t.Fatalf("bare /<skill> should take flags too: %+v", m.runQueue)
	}

	m2 := runsModel()
	tm, cmd := m2.execSlash("/run digest --timeout soon")
	m2 = tm.(model)
	if cmd != nil || m2.runCancel != nil || len(m2.runQueue) != 0 {
		t.Fatal("a bad flag must not start or queue a run")
	}
	if !strings.Contains(lastChat(m2), "--timeout") {
		t.Fatalf("expected a --timeout error line, got %q", lastChat(m2))
	}
}

// TestRunBusyRequeueKeepsFlags: a lock-race requeue keeps the whole request,
// flags and scheduled marker included.
func TestRunBusyRequeueKeepsFlags(t *testing.T) {
	m := model{inflight: 1, runCancel: func() {}}
	req := runReq{skill: "a", noGit: true, noScore: true, timeout: time.Minute, scheduled: true}
	tm, _ := m.Update(runBusyMsg{req: req})
	m = tm.(model)
	if len(m.runQueue) != 1 || m.runQueue[0] != req {
		t.Fatalf("requeue lost fields: %+v", m.runQueue)
	}
}

// TestRunDueSkillsConfirmsThenEnqueues: /run-due-skills names every due skill in the confirm,
// then y starts the first as a scheduled run and queues the rest.
func TestRunDueSkillsConfirmsThenEnqueues(t *testing.T) {
	m := runsModel()
	m.snap.dueItems = []due.Item{{Name: "digest"}, {Name: "heartbeat"}}
	tm, cmd := m.execSlash("/run-due-skills")
	m = tm.(model)
	if !m.confirmActive || m.confirmKind != "run-due-skills" || cmd != nil {
		t.Fatalf("/run-due-skills should confirm first; active=%v kind=%q", m.confirmActive, m.confirmKind)
	}
	if !strings.Contains(m.confirmPrompt, "digest") || !strings.Contains(m.confirmPrompt, "heartbeat") {
		t.Fatalf("prompt should list the due skills: %q", m.confirmPrompt)
	}
	tm, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = tm.(model)
	if cmd == nil || m.runCancel == nil || m.consoleSkill != "digest" {
		t.Fatalf("y should dispatch digest; runCancel=%v console=%q", m.runCancel != nil, m.consoleSkill)
	}
	if len(m.runQueue) != 1 || m.runQueue[0].skill != "heartbeat" || !m.runQueue[0].scheduled {
		t.Fatalf("heartbeat should queue as a scheduled run: %+v", m.runQueue)
	}

	empty := runsModel()
	tm, _ = empty.execSlash("/run-due-skills")
	empty = tm.(model)
	if empty.confirmActive || !strings.Contains(lastChat(empty), "no skills due") {
		t.Fatal("/run-due-skills with nothing due should just say so")
	}
}

// TestPaletteRunDue: the palette offers "run due skills (N)" only while something
// is due, and choosing it opens the same confirm as /run-due-skills.
func TestPaletteRunDue(t *testing.T) {
	m := runsModel()
	for _, it := range m.buildPalette() {
		if it.kind == "run-due-skills" {
			t.Fatal("no run-due-skills item when nothing is due")
		}
	}
	m.snap.dueItems = []due.Item{{Name: "digest"}, {Name: "heartbeat"}}
	found := false
	for _, it := range m.buildPalette() {
		if it.kind == "run-due-skills" && it.label == "run due skills (2)" {
			found = true
		}
	}
	if !found {
		t.Fatal("palette should offer run due skills (2)")
	}
	m = pressPalette(t, m, "run-due-skills", "")
	if !m.confirmActive || m.confirmKind != "run-due-skills" {
		t.Fatal("palette run-due-skills should open the confirm")
	}
}

// TestSlashDueTable: /due prints the CLI table with slot, lateness, reason, and
// policy.
func TestSlashDueTable(t *testing.T) {
	m := runsModel()
	slot := time.Now().UTC().Add(-90 * time.Minute)
	m.snap.dueItems = []due.Item{{Name: "digest", Slot: &slot, Reason: "missed slot", Policy: "catch-up"}}
	tm, _ := m.execSlash("/due")
	m = tm.(model)
	out := strings.Join(m.chatLog, "\n")
	for _, want := range []string{"SLOT", "LATE", "REASON", "POLICY", "digest", slot.Format("2006-01-02T15:04Z"), "1h30m", "missed slot", "catch-up"} {
		if !strings.Contains(out, want) {
			t.Fatalf("/due output missing %q:\n%s", want, out)
		}
	}
}

// TestFormatLateness matches the CLI's lateness rendering.
func TestFormatLateness(t *testing.T) {
	for d, want := range map[time.Duration]string{
		30 * time.Second:  "<1m",
		12 * time.Minute:  "12m",
		2 * time.Hour:     "2h",
		125 * time.Minute: "2h5m",
	} {
		if got := formatLateness(d); got != want {
			t.Fatalf("formatLateness(%v) = %q, want %q", d, got, want)
		}
	}
}

// TestHealthOverlay: /health opens the ranking overlay rendered from the pure
// snapshot rank, and loading it writes nothing under memory/skill-health.
func TestHealthOverlay(t *testing.T) {
	m := newReactModel(t)
	m.snap.health = []health.Row{{Skill: "digest", Rank: 1, Runs: 3, Successes: 2, Failures: 1, ScoredRuns: 2, AvgScore: 7.5, LastScore: 8, Flags: []string{"flaky"}}}
	tm, _ := m.execSlash("/health")
	m = tm.(model)
	if m.activeOverlay != overlayHealth {
		t.Fatalf("/health should open the health overlay, got %v", m.activeOverlay)
	}
	out := m.overlayLoader(overlayHealth, "")()
	for _, want := range []string{"RANK", "digest", "7.5", "flaky"} {
		if !strings.Contains(out, want) {
			t.Fatalf("health overlay missing %q:\n%s", want, out)
		}
	}
	if _, err := os.Stat(filepath.Join(health.Dir(m.cfg.WorkspaceDir), "ranking.md")); err == nil {
		t.Fatal("the health overlay must not write memory/skill-health/ranking.md")
	}
	if !strings.Contains(renderHealth(nil, 80), "No completed runs") {
		t.Fatal("an empty ranking should say so")
	}
}

// TestHealthOverlayUnscored: a skill with no score (quiet heartbeat) shows no
// rank number and no average, and the title counts it apart from the ranked.
func TestHealthOverlayUnscored(t *testing.T) {
	out := ansi.Strip(renderHealth([]health.Row{
		{Skill: "digest", Rank: 1, Runs: 2, Successes: 2, ScoredRuns: 2, AvgScore: 4, LastScore: 4},
		{Skill: "heartbeat", Unscored: true, Runs: 3, Successes: 3, QuietRuns: 3},
	}, 120))
	if !strings.Contains(out, "1 ranked, 1 unscored") {
		t.Fatalf("title should count ranked and unscored apart:\n%s", out)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "heartbeat") {
			if f := strings.Fields(l); len(f) < 6 || f[0] != "-" || f[5] != "-" {
				t.Fatalf("unscored row should show - for rank and avg: %q", l)
			}
			return
		}
	}
	t.Fatalf("heartbeat row missing:\n%s", out)
}

// TestSkillsOverlay: /skills renders the CLI roster table from the snapshot.
func TestSkillsOverlay(t *testing.T) {
	m := runsModel()
	m.snap.skills = []*skill.Skill{
		{Name: "digest", Enabled: true, Schedule: "0 8 * * *", WriteScope: "own-memory", Model: "fast", Tools: []string{"read", "web"}},
		{Name: "idle"},
	}
	tm, _ := m.execSlash("/skills")
	m = tm.(model)
	if m.activeOverlay != overlaySkills {
		t.Fatalf("/skills should open the roster overlay, got %v", m.activeOverlay)
	}
	out := m.overlayLoader(overlaySkills, "")()
	for _, want := range []string{"SCHEDULE", "digest", "0 8 * * *", "own-memory", "fast", "read,web", "idle", "1/2 on"} {
		if !strings.Contains(out, want) {
			t.Fatalf("skills overlay missing %q:\n%s", want, out)
		}
	}
}

// TestStatusByIDAliasesDetail: /status <id> opens the run detail; bare /status
// still prints the summary.
func TestStatusByIDAliasesDetail(t *testing.T) {
	m := runsModel()
	tm, _ := m.execSlash("/status d4e5f6")
	m = tm.(model)
	if m.activeOverlay != overlayRunDetail || m.overlayArg != "run_20260911T090000Z_heartbeat_d4e5f6" {
		t.Fatalf("/status <id> should open run detail; overlay=%v arg=%q", m.activeOverlay, m.overlayArg)
	}
	m2 := runsModel()
	tm, _ = m2.execSlash("/status")
	m2 = tm.(model)
	if m2.activeOverlay != overlayNone || !strings.Contains(strings.Join(m2.chatLog, "\n"), "provider") {
		t.Fatal("bare /status should stay the summary")
	}
	m3 := runsModel()
	tm, _ = m3.execSlash("/status nope")
	m3 = tm.(model)
	if m3.activeOverlay != overlayNone || !strings.Contains(lastChat(m3), "no such run") {
		t.Fatal("/status with an unknown id should report it")
	}
}

// TestTraceBrief: /trace --brief opens the brief trace (short ids resolve), an
// unknown flag is a usage line, and the brief render drops the report lines.
func TestTraceBrief(t *testing.T) {
	m := runsModel()
	tm, _ := m.execSlash("/trace --brief a1b2c3")
	m = tm.(model)
	if m.activeOverlay != overlayTraceBrief || m.overlayArg != "run_20260911T101010Z_digest_a1b2c3" {
		t.Fatalf("/trace --brief should open the brief trace; overlay=%v arg=%q", m.activeOverlay, m.overlayArg)
	}
	m2 := runsModel()
	tm, _ = m2.execSlash("/trace a1b2c3 --report-ish")
	m2 = tm.(model)
	if m2.activeOverlay != overlayNone || !strings.Contains(lastChat(m2), "usage: /trace") {
		t.Fatal("an unknown /trace flag should print usage")
	}

	w := newReactModel(t)
	rec := &ledger.Record{ID: "run_20260923T080000Z_digest_abc123", Skill: "digest", Status: ledger.StatusCompleted, TriggerKind: "manual"}
	if err := ledger.New(w.cfg.WorkspaceDir).Save(rec); err != nil {
		t.Fatal(err)
	}
	brief := loadTraceMode(w.cfg, rec.ID, false)
	full := loadTrace(w.cfg, rec.ID)
	if !strings.Contains(brief, rec.ID+" [digest] completed *") || strings.Contains(brief, "why:") {
		t.Fatalf("brief trace:\n%s", brief)
	}
	if !strings.Contains(full, "why: manual run") {
		t.Fatalf("report trace should keep why lines:\n%s", full)
	}
}

// TestLogsOverlay: /logs resolves a short id (or defaults to the selected run),
// and the loader shows the record, the canonical result, and only the last 40
// omp.jsonl lines.
func TestLogsOverlay(t *testing.T) {
	m := newReactModel(t)
	ws := m.cfg.WorkspaceDir
	id := "run_20260923T080000Z_digest_abc123"
	result := filepath.Join(ws, "output", "digest", "result.md")
	if err := os.MkdirAll(filepath.Dir(result), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(result, []byte("CANONICAL BODY\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := &ledger.Record{ID: id, Skill: "digest", Status: ledger.StatusCompleted, ResultPath: result, Error: "boom"}
	if err := ledger.New(ws).Save(rec); err != nil {
		t.Fatal(err)
	}
	jsonl := filepath.Join(ws, ".diel", id, "omp.jsonl")
	if err := os.MkdirAll(filepath.Dir(jsonl), 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&b, "{\"n\":%d}\n", i)
	}
	if err := os.WriteFile(jsonl, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	m.snap.runs = []*ledger.Record{rec}

	tm, _ := m.execSlash("/logs abc123")
	m = tm.(model)
	if m.activeOverlay != overlayLogs || m.overlayArg != id {
		t.Fatalf("/logs abc123 should open logs for %s; overlay=%v arg=%q", id, m.activeOverlay, m.overlayArg)
	}
	out := loadLogs(m.cfg, id)
	for _, want := range []string{id, "CANONICAL BODY", "boom", `{"n":60}`, `{"n":99}`} {
		if !strings.Contains(out, want) {
			t.Fatalf("logs missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, `{"n":59}`) {
		t.Fatalf("logs should keep only the last 40 jsonl lines:\n%s", out)
	}

	m.activeOverlay = overlayNone
	m.overlayArg = ""
	tm, _ = m.execSlash("/logs")
	m = tm.(model)
	if m.activeOverlay != overlayLogs || m.overlayArg != id {
		t.Fatalf("bare /logs should default to the selected run; arg=%q", m.overlayArg)
	}
}

// TestTailFileBoundsRead: a byte window smaller than the file drops the cut
// first line and still returns the last n lines.
func TestTailFileBoundsRead(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.jsonl")
	if err := os.WriteFile(p, []byte("aaaa\nbbbb\ncccc\ndddd\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := tailFile(p, 10, 12) // window starts inside "bbbb"
	if err != nil {
		t.Fatal(err)
	}
	if got != "cccc\ndddd" {
		t.Fatalf("tailFile = %q, want cccc\\ndddd", got)
	}
	if _, err := tailFile(filepath.Join(t.TempDir(), "missing"), 10, 12); err == nil {
		t.Fatal("a missing file should error")
	}
}

// TestRunsSuggestions: /logs and /status autocomplete run handles like /trace.
func TestRunsSuggestions(t *testing.T) {
	m := runsModel()
	for _, prefix := range []string{"/logs ", "/status "} {
		m.chatInput.SetValue(prefix + "d4")
		sugs := m.chatSuggestions()
		if len(sugs) != 1 || sugs[0].insert != prefix+"d4e5f6" {
			t.Fatalf("%sd4 should suggest the run handle, got %+v", prefix, sugs)
		}
	}
}

func TestRunDueConfirmsFullTickEvenWhenNoSkillsDue(t *testing.T) {
	m := runsModel()
	tm, cmd := m.execSlash("/run-due")
	m = tm.(model)
	if cmd != nil || !m.confirmActive || m.confirmKind != "scheduler-tick" {
		t.Fatalf("/run-due should confirm full tick; active=%v kind=%q", m.confirmActive, m.confirmKind)
	}
	if !strings.Contains(m.confirmPrompt, "reconciles") || !strings.Contains(m.confirmPrompt, "heartbeat") {
		t.Fatalf("prompt should explain full tick: %q", m.confirmPrompt)
	}
	tm, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = tm.(model)
	if cmd == nil || m.inflight != 1 {
		t.Fatalf("full scheduler tick should launch CLI action; inflight=%d cmd=%v", m.inflight, cmd)
	}
}
