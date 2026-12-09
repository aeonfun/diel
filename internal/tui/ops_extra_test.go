package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/computeruse"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/heartbeat"
	"github.com/aeonfun/aeon-next/internal/runner"
)

// opsActions runs cmd (recursing into batches) and collects every actionMsg it
// settles with. Only call it on cmds that are safe to execute in a test: never
// on a confirmed /tick with the loop enabled and the lock free, which would
// reach omp.
func opsActions(cmd tea.Cmd) []actionMsg {
	if cmd == nil {
		return nil
	}
	switch msg := cmd().(type) {
	case actionMsg:
		return []actionMsg{msg}
	case tea.BatchMsg:
		var out []actionMsg
		for _, c := range msg {
			out = append(out, opsActions(c)...)
		}
		return out
	}
	return nil
}

// opsOneAction asserts cmd settles with exactly one actionMsg and returns it.
func opsOneAction(t *testing.T, cmd tea.Cmd) actionMsg {
	t.Helper()
	got := opsActions(cmd)
	if len(got) != 1 {
		t.Fatalf("got %d actionMsg, want 1: %+v", len(got), got)
	}
	return got[0]
}

// opsSlash runs a slash line through execSlash on a chat-focused model.
func opsSlash(m model, line string) (model, tea.Cmd) {
	m.focus = focusChat
	tm, cmd := m.execSlash(line)
	return tm.(model), cmd
}

// opsLastLog is the transcript's newest line, for asserting what a command printed.
func opsLastLog(m model) string {
	if len(m.chatLog) == 0 {
		return ""
	}
	return m.chatLog[len(m.chatLog)-1]
}

// TestOpsIntentionsAll: the default overlay stays open-only, while /intentions
// all opens the same overlay over every intention with its status column.
func TestOpsIntentionsAll(t *testing.T) {
	m := newReactModel(t)
	ws := m.cfg.WorkspaceDir
	now := time.Date(2026, 9, 23, 10, 0, 0, 0, time.UTC)
	open, err := heartbeat.Add(ws, "keep tending", "", now)
	if err != nil {
		t.Fatal(err)
	}
	gone, err := heartbeat.Add(ws, "finished thing", "", now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := heartbeat.SetStatus(ws, gone.ID, heartbeat.Done, now); err != nil {
		t.Fatal(err)
	}

	if got := loadIntentions(m.cfg); strings.Contains(got, "finished thing") || !strings.Contains(got, "keep tending") {
		t.Fatalf("default intentions overlay should be open-only:\n%s", got)
	}

	m, cmd := opsSlash(m, "/intentions all")
	if m.activeOverlay != overlayIntentions || m.overlayArg != "all" {
		t.Fatalf("overlay = %v arg %q, want intentions/all", m.activeOverlay, m.overlayArg)
	}
	msg, ok := cmd().(overlayLoadedMsg)
	if !ok {
		t.Fatal("/intentions all should load the overlay")
	}
	for _, want := range []string{"keep tending", "finished thing", "done", "open", opsShortID(open.ID)} {
		if !strings.Contains(msg.content, want) {
			t.Fatalf("all-intentions overlay missing %q:\n%s", want, msg.content)
		}
	}
}

// TestOpsIntendAndStatus: /intend stores the raw note, and tend/done take the
// short hash the overlay shows; drop goes through the confirm first.
func TestOpsIntendAndStatus(t *testing.T) {
	m := newReactModel(t)
	ws := m.cfg.WorkspaceDir

	m, cmd := opsSlash(m, "/intend ship  the widget")
	if m.inflight != 1 {
		t.Fatalf("inflight = %d, want 1", m.inflight)
	}
	if a := opsOneAction(t, cmd); a.isErr || !strings.Contains(a.status, "added intention") {
		t.Fatalf("intend status = %+v", a)
	}
	list, err := heartbeat.List(ws)
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %v, %v; want one intention", list, err)
	}
	if list[0].Note != "ship  the widget" {
		t.Fatalf("note = %q, want the raw text kept", list[0].Note)
	}
	short := opsShortID(list[0].ID)

	m, cmd = opsSlash(m, "/intentions tend "+short)
	if a := opsOneAction(t, cmd); a.isErr {
		t.Fatalf("tend failed: %+v", a)
	}
	if in, _ := heartbeat.Get(ws, list[0].ID); in.Status != heartbeat.Tending {
		t.Fatalf("status = %s, want tending", in.Status)
	}

	m, cmd = opsSlash(m, "/intentions drop "+short)
	if !m.confirmActive || m.confirmKind != "intent-drop" || m.confirmArg != list[0].ID {
		t.Fatalf("drop should confirm with the full id; kind %q arg %q", m.confirmKind, m.confirmArg)
	}
	if cmd != nil {
		t.Fatal("drop must not fire before the confirm")
	}
	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = tm.(model)
	if a := opsOneAction(t, cmd); a.isErr {
		t.Fatalf("drop failed: %+v", a)
	}
	if in, _ := heartbeat.Get(ws, list[0].ID); in.Status != heartbeat.Dropped {
		t.Fatalf("status = %s, want dropped", in.Status)
	}

	m, cmd = opsSlash(m, "/intentions done nope")
	if cmd != nil || !strings.Contains(opsLastLog(m), "no such intention") {
		t.Fatalf("unknown id should print an error, got %q", opsLastLog(m))
	}
}

// TestResolveIntentionID: the resolver works on the open intentions by the
// handle the overlay shows (<ts>-<hash>, matched by prefix). Two identical notes
// share the hash but not the handle, so each resolves on its own; a shared
// prefix is an ambiguity error listing both; a done/dropped intention resolves
// only by its full id or full handle.
func TestResolveIntentionID(t *testing.T) {
	now := time.Date(2026, 9, 23, 10, 0, 0, 0, time.UTC)
	a := heartbeat.Intention{ID: heartbeat.NewID("same note", now), Note: "same note", Status: heartbeat.Open}
	b := heartbeat.Intention{ID: heartbeat.NewID("same note", now.Add(time.Hour)), Note: "same note", Status: heartbeat.Tending}
	open := []heartbeat.Intention{b, a}
	if shA, shB := opsShortID(a.ID), opsShortID(b.ID); shA == shB || !strings.HasPrefix(shA, "20260923T100000Z-") {
		t.Fatalf("handles must be unique and carry the timestamp: %q %q", shA, shB)
	}
	for _, c := range []struct{ ref, want string }{
		{a.ID, a.ID},              // exact id
		{opsShortID(a.ID), a.ID},  // full handle
		{opsShortID(b.ID), b.ID},  // same hash, other handle
		{"20260923T10", a.ID},     // unique handle prefix
		{"20260923t11", b.ID},     // case-insensitive, like the autocomplete
		{"int-20260923T11", b.ID}, // unique id prefix
	} {
		if id, err := resolveIntentionID(open, c.ref); err != nil || id != c.want {
			t.Fatalf("resolve(%q) = %q, %v; want %q", c.ref, id, err, c.want)
		}
	}
	// A unique suffix (the hash) resolves like a run's short handle; a hash two
	// notes share, like a shared handle prefix, lists every candidate instead of
	// guessing.
	c := heartbeat.Intention{ID: heartbeat.NewID("other note", now), Note: "other note", Status: heartbeat.Open}
	if id, err := resolveIntentionID(append(open, c), c.ID[len(c.ID)-6:]); err != nil || id != c.ID {
		t.Fatalf("unique hash suffix = %q, %v; want %q", id, err, c.ID)
	}
	hash := a.ID[len(a.ID)-6:]
	if _, err := resolveIntentionID(open, hash); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("a shared hash should be ambiguous, got %v", err)
	}
	_, err := resolveIntentionID(open, "20260923T1")
	if err == nil || !strings.Contains(err.Error(), "ambiguous") ||
		!strings.Contains(err.Error(), opsShortID(a.ID)) || !strings.Contains(err.Error(), opsShortID(b.ID)) {
		t.Fatalf("shared prefix should be ambiguous and list both, got %v", err)
	}
	// Not open: only a complete id or handle passes through (the store validates it).
	done := heartbeat.NewID("finished", now.Add(2*time.Hour))
	if id, err := resolveIntentionID(open, opsShortID(done)); err != nil || id != done {
		t.Fatalf("full handle of a closed intention = %q, %v; want %q", id, err, done)
	}
	if _, err := resolveIntentionID(open, "20260923T12"); err == nil {
		t.Fatal("a prefix must not reach past the open intentions")
	}
}

// TestResolveIntentionIDNoDiskRead: resolving reads only the snapshot's open
// list, never the store, so execSlash does no file I/O on the UI goroutine.
func TestResolveIntentionIDNoDiskRead(t *testing.T) {
	m := newReactModel(t)
	in, err := heartbeat.Add(m.cfg.WorkspaceDir, "on disk only", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// Not in the snapshot: a prefix of its handle must not be found by a disk scan.
	if _, err := resolveIntentionID(m.snap.intentions, opsShortID(in.ID)[:10]); err == nil {
		t.Fatal("resolver should not scan the store")
	}
}

// TestOpsIntentionSuggestions: after tend/done/drop the popup offers the open
// intentions' short ids; after the bare command it offers the subcommands.
func TestOpsIntentionSuggestions(t *testing.T) {
	m := newReactModel(t)
	in, _ := heartbeat.Add(m.cfg.WorkspaceDir, "an idea", "", time.Now())
	m.snap.intentions = []heartbeat.Intention{in}
	m.chatInput.SetValue("/intentions done ")
	sugs := m.chatSuggestions()
	if len(sugs) != 1 || sugs[0].insert != "/intentions done "+in.ID {
		t.Fatalf("id suggestions = %+v", sugs)
	}
	m.chatInput.SetValue("/compute ")
	if sugs := m.chatSuggestions(); len(sugs) == 0 || sugs[0].insert != "/compute stop" {
		t.Fatalf("compute suggestions = %+v", sugs)
	}
}

// TestOpsWake: /wake prints the schedule (none, then a floored one), and
// /wake set schedules through the WakeFloor clamp.
func TestOpsWake(t *testing.T) {
	m := newReactModel(t)
	ws := m.cfg.WorkspaceDir

	m, _ = opsSlash(m, "/wake")
	// The scaffold leaves the heartbeat loop off, so nothing is due now.
	if joined := strings.Join(m.chatLog, "\n"); !strings.Contains(joined, "no wake scheduled") || !strings.Contains(joined, "due now: false; heartbeat loop disabled") {
		t.Fatalf("/wake with none scheduled:\n%s", joined)
	}

	m, cmd := opsSlash(m, "/wake set 1m  quick  check")
	a := opsOneAction(t, cmd)
	if a.isErr || !strings.Contains(a.status, "floored up") {
		t.Fatalf("1m is under the floor and should be clamped: %+v", a)
	}
	nw, ok, err := heartbeat.Next(ws)
	if err != nil || !ok {
		t.Fatalf("Next = %v, %v", ok, err)
	}
	if nw.Reason != "quick  check" || nw.Floor != heartbeat.WakeFloor {
		t.Fatalf("wake = %+v, want raw reason and the WakeFloor", nw)
	}

	m.chatLog = nil
	m, _ = opsSlash(m, "/wake")
	joined := strings.Join(m.chatLog, "\n")
	for _, want := range []string{"next wake", "requested", "clamped    yes", "quick  check", "due now    false"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("/wake missing %q:\n%s", want, joined)
		}
	}

	m, cmd = opsSlash(m, "/wake set soon")
	if cmd != nil || !strings.Contains(opsLastLog(m), "neither a duration") {
		t.Fatalf("bad wake target should print an error, got %q", opsLastLog(m))
	}

	// /wake now clears the wake, so the next tick is due at once.
	_, cmd = opsSlash(m, "/wake now")
	if a := opsOneAction(t, cmd); a.isErr || !strings.Contains(a.status, "wake cleared") {
		t.Fatalf("/wake now = %+v", a)
	}
	if due, err := heartbeat.Due(ws, time.Now()); err != nil || !due {
		t.Fatalf("after /wake now the tick must be due, got %v, %v", due, err)
	}
}

// TestParseWakeAt: a duration is relative to now; HH:MM is today, or tomorrow
// once it has passed.
func TestParseWakeAt(t *testing.T) {
	now := time.Date(2026, 9, 23, 10, 30, 0, 0, time.UTC)
	if at, err := parseWakeAt("45m", now); err != nil || !at.Equal(now.Add(45*time.Minute)) {
		t.Fatalf("45m = %v, %v", at, err)
	}
	if at, err := parseWakeAt("11:00", now); err != nil || !at.Equal(time.Date(2026, 9, 23, 11, 0, 0, 0, time.UTC)) {
		t.Fatalf("11:00 = %v, %v", at, err)
	}
	if at, err := parseWakeAt("09:15", now); err != nil || !at.Equal(time.Date(2026, 9, 24, 9, 15, 0, 0, time.UTC)) {
		t.Fatalf("09:15 = %v, %v", at, err)
	}
	if _, err := parseWakeAt("-5m", now); err == nil {
		t.Fatal("a negative duration should be rejected")
	}
}

// TestOpsTickDisabled: with the loop disabled /tick reports it and never opens
// the confirm, matching `heartbeat tick`; the cmd itself also refuses.
func TestOpsTickDisabled(t *testing.T) {
	m := newReactModel(t)
	m.cfg.Heartbeat.Enabled = false
	m, cmd := opsSlash(m, "/tick")
	if m.confirmActive || cmd != nil {
		t.Fatal("a disabled loop must not reach the confirm")
	}
	if !strings.Contains(opsLastLog(m), "heartbeat loop disabled") {
		t.Fatalf("got %q, want the disabled notice", opsLastLog(m))
	}
	if a := opsOneAction(t, heartbeatTickCmd(t.Context(), m.cfg)); !strings.Contains(a.status, "disabled") {
		t.Fatalf("tick cmd on a disabled loop = %+v", a)
	}
}

// enableLoop turns on the heartbeat loop and the monolith skill it runs.
func enableLoop(cfg *config.File) {
	cfg.Heartbeat.Enabled = true
	if cfg.Skills == nil {
		cfg.Skills = map[string]config.SkillConfig{}
	}
	sk := cfg.Skills["monolith"]
	sk.Enabled = true
	cfg.Skills["monolith"] = sk
}

// TestOpsTickMonolithDisabled: an enabled loop whose monolith skill is
// disabled cannot tick, so /tick says why and the cmd refuses too.
func TestOpsTickMonolithDisabled(t *testing.T) {
	m := newReactModel(t)
	enableLoop(m.cfg)
	sk := m.cfg.Skills["monolith"]
	sk.Enabled = false
	m.cfg.Skills["monolith"] = sk
	m, cmd := opsSlash(m, "/tick")
	if m.confirmActive || cmd != nil {
		t.Fatal("a loop without monolith must not reach the confirm")
	}
	if !strings.Contains(opsLastLog(m), "monolith skill it runs is disabled") {
		t.Fatalf("got %q, want the monolith notice", opsLastLog(m))
	}
	if a := opsOneAction(t, heartbeatTickCmd(t.Context(), m.cfg)); !strings.Contains(a.status, "monolith") {
		t.Fatalf("tick cmd without monolith = %+v", a)
	}
}

// TestOpsTickConfirmGating: an enabled /tick asks first; n cancels without a
// dispatch; y dispatches it as a tracked, cancelable run. The confirmed cmd is
// never executed here (it would reach omp).
func TestOpsTickConfirmGating(t *testing.T) {
	m := newReactModel(t)
	enableLoop(m.cfg)
	m, cmd := opsSlash(m, "/tick")
	if !m.confirmActive || m.confirmKind != "tick" || cmd != nil {
		t.Fatalf("/tick should arm the confirm; active %v kind %q", m.confirmActive, m.confirmKind)
	}
	if !strings.Contains(m.confirmPrompt, "may call the model") {
		t.Fatalf("prompt = %q", m.confirmPrompt)
	}
	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	m = tm.(model)
	if cmd != nil || m.inflight != 0 || m.runCancel != nil {
		t.Fatal("n must not dispatch the tick")
	}

	m, _ = opsSlash(m, "/tick")
	tm, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = tm.(model)
	if cmd == nil || m.inflight != 1 || m.runCancel == nil {
		t.Fatalf("y should dispatch a tracked tick; inflight %d cancel %v", m.inflight, m.runCancel != nil)
	}
	// ctrl+x interrupts it like a run.
	tm, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlX})
	if tm.(model).runCancel != nil {
		t.Fatal("ctrl+x should cancel the in-flight tick")
	}

	// A run already in flight means the lock is taken: report busy, do not stack.
	busy := newReactModel(t)
	busy.runCancel = func() {}
	tm, cmd = busy.runOpsConfirmed("tick", "")
	if cmd != nil || !strings.Contains(tm.(model).status, "workspace busy") {
		t.Fatalf("tick over an in-flight run = %q, want workspace busy", tm.(model).status)
	}
}

// TestOpsTickBusyLock: when another holder has the workspace lock the tick cmd
// reports busy and returns without running the loop.
func TestOpsTickBusyLock(t *testing.T) {
	m := newReactModel(t)
	enableLoop(m.cfg)
	release, ok, err := runner.AcquireRunLock(m.cfg.WorkspaceDir, time.Now())
	if err != nil || !ok {
		t.Fatalf("AcquireRunLock = %v, %v", ok, err)
	}
	defer release()
	a := opsOneAction(t, heartbeatTickCmd(t.Context(), m.cfg))
	if a.isErr || !strings.Contains(a.status, "workspace busy") {
		t.Fatalf("tick under a held lock = %+v, want workspace busy", a)
	}
}

// TestOpsComputeStopResumeLog: stop fires with no confirm, resume confirms first,
// the palette offers the clear item only while stopped, and the log overlay
// shows the tail of the action log.
func TestOpsComputeStopResumeLog(t *testing.T) {
	m := newReactModel(t)
	ws := m.cfg.WorkspaceDir

	pal := m.opsPaletteItems()
	if len(pal) != 1 || pal[0].kind != "cu-stop" {
		t.Fatalf("palette before stop = %+v, want only the stop", pal)
	}

	m, cmd := opsSlash(m, "/computer-use stop")
	if m.confirmActive {
		t.Fatal("the emergency stop is a kill switch and must not confirm")
	}
	if a := opsOneAction(t, cmd); a.isErr || !computeruse.Stopped(ws) {
		t.Fatalf("stop = %+v, stopped %v", a, computeruse.Stopped(ws))
	}
	// The palette reads the snapshot, not the file: nothing changes until the
	// post-action reload lands, then the clear item appears.
	if pal := m.opsPaletteItems(); len(pal) != 1 {
		t.Fatalf("palette must not stat the stop file; got %+v before a reload", pal)
	}
	m.snap = load(m.cfg)
	if pal := m.opsPaletteItems(); len(pal) != 2 || pal[1].kind != "cu-resume" {
		t.Fatalf("palette while stopped = %+v, want the clear item", pal)
	}

	m, cmd = opsSlash(m, "/compute resume")
	if !m.confirmActive || cmd != nil {
		t.Fatal("resume should confirm first")
	}
	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = tm.(model)
	if a := opsOneAction(t, cmd); a.isErr || computeruse.Stopped(ws) {
		t.Fatalf("resume = %+v, stopped %v", a, computeruse.Stopped(ws))
	}

	if got := loadComputeLog(m.cfg); !strings.Contains(got, "no computer-use actions logged") {
		t.Fatalf("missing log = %q", got)
	}
	logPath := computeruse.LogPath(ws)
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	for i := 0; i < computeLogMaxLines+50; i++ {
		sb.WriteString(fmt.Sprintf("action-%03d\n", i))
	}
	if err := os.WriteFile(logPath, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	m, cmd = opsSlash(m, "/compute log")
	if m.activeOverlay != overlayComputeLog {
		t.Fatalf("overlay = %v, want the compute log", m.activeOverlay)
	}
	got := cmd().(overlayLoadedMsg).content
	if strings.Contains(got, "action-000") || strings.Contains(got, "action-049") || !strings.Contains(got, "action-050") || !strings.Contains(got, "action-249") || !strings.Contains(got, "last 200 lines") {
		t.Fatalf("log overlay should show only the tail:\n%s", got)
	}

	if got := loadCompute(m.cfg); !strings.Contains(got, "profile") {
		t.Fatalf("compute overlay missing the profile row:\n%s", got)
	}
}

// TestOpsTailLinesByteCap: the byte cap drops the partial first line.
func TestOpsTailLinesByteCap(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(p, []byte("aaaa\nbbbb\ncccc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lines, cut, err := opsTailLines(p, 7, 100)
	if err != nil || !cut || len(lines) != 1 || lines[0] != "cccc" {
		t.Fatalf("tail = %q cut %v err %v", lines, cut, err)
	}
}

// TestOpsRetryOneOutbox: the outbox line carries the short run id, and
// /retry-outbox <id> requeues just that dead letter.
func TestOpsRetryOneOutbox(t *testing.T) {
	m := newReactModel(t)
	ws := m.cfg.WorkspaceDir
	ids := []string{"run_20260923T100000Z_digest_aa11bb", "run_20260923T100100Z_digest_cc22dd"}
	for _, id := range ids {
		if err := channels.DeadLetter(ws, channels.OutboxItem{RunID: id, Skill: "digest", Title: "t", Attempts: channels.MaxOutboxAttempts}); err != nil {
			t.Fatal(err)
		}
	}
	dead, _ := channels.ListDead(ws)
	if line := opsOutboxLine(dead[0]); !strings.Contains(line, shortRunID(dead[0].RunID)) {
		t.Fatalf("outbox line missing the run id: %q", line)
	}

	m, cmd := opsSlash(m, "/retry-outbox cc22dd")
	if a := opsOneAction(t, cmd); a.isErr || !strings.Contains(a.status, "requeued cc22dd") {
		t.Fatalf("retry one = %+v", a)
	}
	dead, _ = channels.ListDead(ws)
	if len(dead) != 1 || dead[0].RunID != ids[0] {
		t.Fatalf("dead after retry = %+v, want only %s left", dead, ids[0])
	}

	// Only one dead letter is left, so the once-shared prefix now resolves uniquely.
	m, cmd = opsSlash(m, "/retry-outbox run_2026")
	if a := opsOneAction(t, cmd); a.isErr || !strings.Contains(a.status, "requeued aa11bb") {
		t.Fatalf("prefix retry = %+v", a)
	}
	_, cmd = opsSlash(m, "/retry-outbox aa11bb")
	if a := opsOneAction(t, cmd); !a.isErr || !strings.Contains(a.status, "no dead letter") {
		t.Fatalf("retry of a requeued id = %+v, want an error", a)
	}
}

// TestResolveDeadRunIDAmbiguous: a prefix shared by two dead letters is refused.
func TestResolveDeadRunIDAmbiguous(t *testing.T) {
	dead := []channels.OutboxItem{{RunID: "run_1_a_aa11bb"}, {RunID: "run_1_a_cc22dd"}}
	if _, err := resolveDeadRunID(dead, "run_1"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("err = %v, want ambiguous", err)
	}
	if id, err := resolveDeadRunID(dead, "aa11bb"); err != nil || id != "run_1_a_aa11bb" {
		t.Fatalf("short = %q, %v", id, err)
	}
}

// TestOpsSource: /source shows the default, set validates the slug and edits
// aeon.toml (reloading cfg), and clear confirms before reverting.
func TestOpsSource(t *testing.T) {
	m := newReactModel(t)

	m, _ = opsSlash(m, "/source")
	if !strings.Contains(opsLastLog(m), "this repo") {
		t.Fatalf("/source default = %q", opsLastLog(m))
	}

	m, cmd := opsSlash(m, "/source set not-a-slug")
	if cmd != nil || !strings.Contains(opsLastLog(m), "usage") {
		t.Fatalf("invalid slug should print usage, got %q", opsLastLog(m))
	}

	m, cmd = opsSlash(m, "/source set acme/aeon v1.2")
	if !m.confirmActive || m.confirmKind != "source-set" || cmd != nil || !strings.Contains(m.confirmPrompt, "acme/aeon@v1.2") {
		t.Fatalf("set should confirm first; active=%v kind=%q prompt=%q", m.confirmActive, m.confirmKind, m.confirmPrompt)
	}
	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = tm.(model)
	a := opsOneAction(t, cmd)
	if a.isErr || !a.reloadCfg || !strings.Contains(a.status, "acme/aeon@v1.2") {
		t.Fatalf("set = %+v", a)
	}
	tm, _ = m.Update(a)
	m = tm.(model)
	if m.cfg.Actions.SourceRepo != "acme/aeon" || m.cfg.Actions.SourceRef != "v1.2" {
		t.Fatalf("cfg after reload = %+v", m.cfg.Actions)
	}
	m, _ = opsSlash(m, "/source")
	if !strings.Contains(opsLastLog(m), "acme/aeon  ref v1.2") {
		t.Fatalf("/source after set = %q", opsLastLog(m))
	}

	m, cmd = opsSlash(m, "/source clear")
	if !m.confirmActive || m.confirmKind != "source-clear" || cmd != nil {
		t.Fatal("clear should confirm first")
	}
	tm, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = tm.(model)
	if a := opsOneAction(t, cmd); a.isErr || !strings.Contains(a.status, "cleared") {
		t.Fatalf("clear = %+v", a)
	}
	c, err := config.Load(m.cfg.Path)
	if err != nil || c.Actions.SourceRepo != "" {
		t.Fatalf("aeon.toml after clear: repo %q err %v", c.Actions.SourceRepo, err)
	}
}

// /model lists the model each tier resolves to and how to switch, resolving
// [omp] provider = "auto" from the login in the environment without omp.
func TestModelSlashShowsResolvedTiers(t *testing.T) {
	for _, k := range []string{"ANTHROPIC_API_KEY", "OPENROUTER_API_KEY", "OPENAI_CODEX_OAUTH_TOKEN"} {
		t.Setenv(k, "")
	}
	t.Setenv("ANTHROPIC_OAUTH_TOKEN", "sk-ant-oat01-placeholder")
	t.Setenv("HOME", t.TempDir())
	m := newReactModel(t)
	m.cfg.OMP.Provider = "auto"
	m.cfg.Models = config.Models{}
	got, _ := opsSlash(m, "/model")
	out := ansi.Strip(strings.Join(got.chatLog, "\n"))
	for _, want := range []string{"provider auto: anthropic", "standard", "anthropic default", "--model provider/model", "[models]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("/model lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "unresolved") {
		t.Fatalf("/model left a tier unresolved:\n%s", out)
	}
}
