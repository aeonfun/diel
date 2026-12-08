package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/outbound"
	"github.com/aeonfun/aeon-next/internal/providerpause"
	"github.com/aeonfun/aeon-next/internal/secrets"
)

// TestChatRunNeverUsesHiddenSelection: from chat, the runs-list cursor is not
// drawn, so a command without an id never acts on it. /approve and /choose
// take the only run awaiting one (and say so), /detail the newest run; two
// candidates are an error that lists them.
func TestChatRunNeverUsesHiddenSelection(t *testing.T) {
	m := selectRun(t, feedbackModel(t), plainRunID)
	m.focus = focusChat // the plain run stays under the (hidden) cursor

	tm, _ := m.execSlash("/approve")
	got := tm.(model)
	if !got.confirmActive || got.confirmArg != approvalRunID {
		t.Fatalf("/approve should target the only pending approval, got active=%v arg=%q", got.confirmActive, got.confirmArg)
	}
	if !strings.Contains(plainLog(got), "using run "+shortRunID(approvalRunID)+" (evolve), the only one awaiting approval") {
		t.Fatalf("/approve should say which run it used:\n%s", plainLog(got))
	}
	tm, _ = m.execSlash("/choose a")
	if got := tm.(model); got.confirmArg != choiceRunID {
		t.Fatalf("/choose a should target the only run awaiting a pick, got %q", got.confirmArg)
	}
	tm, _ = m.execSlash("/detail")
	got = tm.(model)
	if got.activeOverlay != overlayRunDetail || got.overlayArg != m.snap.runs[0].ID {
		t.Fatalf("/detail should open the newest run, got %v %q", got.activeOverlay, got.overlayArg)
	}

	second := &ledger.Record{ID: "run_20260923T130000Z_digest_bbbbbb", Skill: "digest", Status: "acknowledged",
		Approval: &ledger.Approval{State: ledger.ApprovalPending, Kind: ledger.ApprovalProposal, Prompt: "Ship it?"}}
	m.snap.runs = append([]*ledger.Record{second}, m.snap.runs...)
	tm, _ = m.execSlash("/reject")
	got = tm.(model)
	if got.confirmActive || !got.statusErr || !strings.Contains(got.status, "2 runs are awaiting approval") || !strings.Contains(got.status, "give an id") {
		t.Fatalf("two pending approvals should ask for an id, got active=%v status=%q", got.confirmActive, got.status)
	}

	empty := newReactModel(t)
	empty.focus = focusChat
	tm, cmd := empty.execSlash("/react up")
	if got := tm.(model); cmd != nil || !strings.Contains(got.status, "no runs yet") {
		t.Fatalf("/react with no runs should say so, got %q", got.status)
	}
}

// TestPaletteRunItemsNeedVisibleSelection: react, choose and approve rows only
// appear while the runs list (and so its cursor) is on screen, and name the run.
func TestPaletteRunItemsNeedVisibleSelection(t *testing.T) {
	m := selectRun(t, feedbackModel(t), approvalRunID)
	labels := func(m model) string {
		var out []string
		for _, it := range m.buildPalette() {
			out = append(out, it.label)
		}
		return strings.Join(out, "\n")
	}
	if l := labels(m); !strings.Contains(l, "approve evolve ("+shortRunID(approvalRunID)+")") || !strings.Contains(l, "react up on evolve ("+shortRunID(approvalRunID)+")") {
		t.Fatalf("runs focus should offer the run's actions:\n%s", l)
	}
	m.focus = focusSkills
	if l := labels(m); strings.Contains(l, "approve evolve") || strings.Contains(l, "react up") {
		t.Fatalf("with the cursor hidden the palette must not offer run actions:\n%s", l)
	}
}

// TestListKeysFollowTheHighlightedSkill: on the skills list, t and L act on the
// highlighted skill's latest run, never the runs-list selection.
func TestListKeysFollowTheHighlightedSkill(t *testing.T) {
	m := selectRun(t, feedbackModel(t), approvalRunID) // the evolve run is selected
	m.focus = focusSkills
	m.skillCursor = -1
	for i, s := range m.snap.skills {
		if s.Name == "digest" {
			m.skillCursor = i
		}
	}
	if m.skillCursor < 0 {
		t.Fatal("digest not in the roster")
	}
	key := func(m model, k string) model {
		tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)})
		return tm.(model)
	}
	if got := key(m, "t"); got.activeOverlay != overlayTrace || got.overlayArg != choiceRunID {
		t.Fatalf("t on digest should trace digest's latest run %s, got %v %q", choiceRunID, got.activeOverlay, got.overlayArg)
	}
	if got := key(m, "L"); !got.consoleActive || got.consoleSkill != "digest" || got.consoleRunID != choiceRunID {
		t.Fatalf("L on digest should watch digest's latest run, got skill=%q run=%q", got.consoleSkill, got.consoleRunID)
	}
	m.focus = focusRuns
	if got := key(m, "L"); got.consoleRunID != approvalRunID {
		t.Fatalf("L on the runs list should watch the selected run, got %q", got.consoleRunID)
	}
}

// TestToggleSyncsWorkflowSecrets: enabling or disabling a skill from the TUI
// re-renders the workflow's skill secret block as `pack enable` does, so
// `secrets workflow --check` stays clean.
func TestToggleSyncsWorkflowSecrets(t *testing.T) {
	m := newReactModel(t)
	wf := secrets.WorkflowPath(m.cfg.WorkspaceDir)
	raw, err := os.ReadFile(wf)
	if err != nil {
		t.Fatal(err)
	}
	stale := strings.Replace(string(raw), secrets.BlockBegin+"\n", secrets.BlockBegin+"\n          STALE_SKILL_SECRET: ${{ secrets.STALE_SKILL_SECRET }}\n", 1)
	if stale == string(raw) {
		t.Fatal("no managed block in the scaffold workflow")
	}
	if err := os.WriteFile(wf, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	msg := toggleSkillCmd(m.cfg, "digest", "enable")().(actionMsg)
	if msg.isErr || !strings.Contains(msg.status, "digest enabled") || !strings.Contains(msg.status, "the workflow now maps") {
		t.Fatalf("toggle status = %+v", msg)
	}
	cfg, err := config.Load(m.cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	items, err := secrets.Required(cfg, cfg.WorkspaceDir)
	if err != nil {
		t.Fatal(err)
	}
	now, _ := os.ReadFile(wf)
	if _, _, changed, err := secrets.Sync(now, cfg, items); err != nil || changed {
		t.Fatalf("the workflow should be in sync after the toggle (changed=%v err=%v)", changed, err)
	}
	if strings.Contains(string(now), "STALE_SKILL_SECRET") {
		t.Fatal("the stale secret line should be gone")
	}
}

// TestSlashSkillAsksForDisabledSkill: /run and a bare /<skill> ask before
// launching a disabled skill, like enter on the skills list; yes launches it.
func TestSlashSkillAsksForDisabledSkill(t *testing.T) {
	m := newReactModel(t)
	m.snap = load(m.cfg)
	if s := m.skillByName("digest"); s == nil || s.Enabled {
		t.Fatal("the scaffold should leave digest disabled")
	}
	m.runCancel = func() {} // queue rather than launch a real run
	for _, line := range []string{"/digest", "/run digest topic"} {
		got, _ := opsSlash(m, line)
		if !got.confirmActive || got.confirmKind != "run" || !strings.Contains(got.confirmPrompt, "Run disabled skill") {
			t.Fatalf("%s should ask first, got active=%v prompt=%q", line, got.confirmActive, got.confirmPrompt)
		}
		got, _ = upd(t, got, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
		if len(got.runQueue) != 1 || got.runQueue[0].skill != "digest" || !got.runQueue[0].confirm {
			t.Fatalf("%s: yes should queue the confirmed run, got %+v", line, got.runQueue)
		}
	}
}

// TestSmallTUIFixes covers the audit nits that are one-line behaviors.
func TestSmallTUIFixes(t *testing.T) {
	// A choose-best result names /choose, not the CLI.
	out := tuiHints("## Variant B\n\naeon choose run_20261015T120000Z_digest_abc123 a|b|neither\n")
	if !strings.Contains(out, "/choose a|b|neither abc123") || strings.Contains(out, "aeon choose") {
		t.Fatalf("choose hint = %q", out)
	}

	// The reject confirm quotes the run's question and says the PR is closed.
	r := &ledger.Record{ID: "run_x_evolve_aaaaaa", Skill: "evolve", Approval: &ledger.Approval{
		State: ledger.ApprovalPending, Kind: ledger.ApprovalProposal, Ref: "https://github.com/o/r/pull/1", Prompt: "Merge the tuned prompt?"}}
	p := approvePrompt(r, "reject")
	if !strings.HasPrefix(p, "Reject evolve run") || !strings.Contains(p, "The run asks: Merge the tuned prompt?") || !strings.Contains(p, "This will close the PR.") {
		t.Fatalf("reject prompt = %q", p)
	}

	// A catalog pack from the engine source shows the ref it fetches.
	req := packInstallReq{name: "research", src: "aeonfun/aeon-next@v0.1.0#examples/research"}
	if p := installPrompt(req); !strings.Contains(p, "(ref v0.1.0)") || strings.Contains(p, "ref default") {
		t.Fatalf("install prompt = %q", p)
	}
	req.ref = "v0.2.0"
	if p := installPrompt(req); !strings.Contains(p, "@v0.2.0#examples/research (ref v0.2.0)") {
		t.Fatalf("install prompt with --ref = %q", p)
	}

	// The key reference names the keys it was missing.
	help := ansi.Strip(keyHelpText(defaultKeys()))
	for _, want := range []string{"p/ctrl+p", "ctrl+k/ctrl+j", "o also closes the output viewer", "cancel the run it watches"} {
		if !strings.Contains(help, want) {
			t.Fatalf("key reference missing %q:\n%s", want, help)
		}
	}

	// An open panel hides the chat keybar.
	m := model{focus: focusChat, showSidebar: true, activeOverlay: overlayDoctor, keys: defaultKeys()}
	if f := ansi.Strip(m.viewFooter(200)); strings.Contains(f, "enter send") {
		t.Fatalf("footer under an overlay shows the chat keys: %q", f)
	}
	m.activeOverlay = overlayNone
	if f := ansi.Strip(m.viewFooter(200)); !strings.Contains(f, "enter send") {
		t.Fatalf("plain chat footer should show the chat keys: %q", f)
	}
}

// TestWizardEscSaysWhenNothingChanged: esc on the first step of /setup closes
// it with nothing applied and no login handoff; esc later applies the answers
// so far, and says aeon.toml is unchanged when they changed nothing (it no
// longer switches the evolve toggle off on the way).
func TestWizardEscSaysWhenNothingChanged(t *testing.T) {
	m := newChatModel(t)
	before, _ := os.ReadFile(m.cfg.Path)
	m.startWizard()
	m, cmd := upd(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.wizardActive || m.activeOverlay != overlayNone || m.awaitSetupLogin || !strings.Contains(m.status, "nothing changed") || cmd == nil {
		t.Fatalf("esc on the first step should just close: wizard=%v overlay=%v login=%v status=%q", m.wizardActive, m.activeOverlay, m.awaitSetupLogin, m.status)
	}
	if err := os.WriteFile(m.cfg.Path, []byte(strings.Replace(string(before), "[skills.evolve]\nenabled = false", "[skills.evolve]\nenabled = true", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(m.cfg.Path)
	if err != nil || !cfg.Skill("evolve").Enabled {
		t.Fatalf("could not enable evolve for the test: %v", err)
	}
	m.cfg = cfg
	before, _ = os.ReadFile(m.cfg.Path)
	m.startWizard()
	m.wiz.step = stSoulIdentity
	m.loadStep()
	m, _ = upd(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	if after, _ := os.ReadFile(m.cfg.Path); string(after) != string(before) {
		t.Fatalf("esc with no answers changed aeon.toml:\n%s", after)
	}
	if !strings.Contains(m.status, "aeon.toml unchanged") {
		t.Fatalf("status = %q", m.status)
	}
}

// fakeSelf points selfExe at a script that prints its arguments, for the CLI
// views.
func fakeSelf(t *testing.T) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "aeon")
	if err := os.WriteFile(p, []byte("#!/bin/sh\necho \"ran: $*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := selfExe
	selfExe = func() (string, error) { return p, nil }
	t.Cleanup(func() { selfExe = old })
}

// TestParityCommandsRoute: the read-only commands open a CLI view with the
// exact argv, the writes dispatch or confirm, and bad arguments are error
// lines that open nothing.
func TestParityCommandsRoute(t *testing.T) {
	fakeSelf(t)
	m := newReactModel(t)
	m.snap = load(m.cfg)
	views := map[string]string{
		"/outbound":                    "outbound list",
		"/outbound show acme":          "outbound show acme",
		"/provider":                    "provider status",
		"/circuit status":              "circuit status",
		"/update":                      "update check",
		"/secrets":                     "secrets status",
		"/history --days 3 --headless": "history --days 3 --headless",
	}
	for line, argv := range views {
		got, _ := opsSlash(m, line)
		if got.activeOverlay != overlayCLI || strings.ReplaceAll(got.overlayArg, "\n", " ") != argv {
			t.Fatalf("%s: overlay=%v arg=%q, want the CLI view of %q", line, got.activeOverlay, got.overlayArg, argv)
		}
		if out := ansi.Strip(got.overlayLoader(overlayCLI, got.overlayArg)()); !strings.Contains(out, "$ aeon "+argv) || !strings.Contains(out, "ran: "+argv) {
			t.Fatalf("%s: view = %q", line, out)
		}
	}
	for _, line := range []string{"/pull", "/approvals poll", "/provider unpause anthropic", "/circuit reset digest"} {
		got, cmd := opsSlash(m, line)
		if cmd == nil || got.inflight != 1 {
			t.Fatalf("%s should dispatch, inflight=%d", line, got.inflight)
		}
	}
	for line, kind := range map[string]string{"/update apply": "update-apply", "/pack update": ""} {
		got, _ := opsSlash(m, line)
		if kind == "" {
			if got.confirmActive || !strings.Contains(got.status, "no packs installed") {
				t.Fatalf("%s with no packs should say so, got %q", line, got.status)
			}
			continue
		}
		if !got.confirmActive || got.confirmKind != kind {
			t.Fatalf("%s should ask first, got active=%v kind=%q", line, got.confirmActive, got.confirmKind)
		}
	}
	for _, line := range []string{"/secrets set FOO", "/history --json", "/fetch", "/outbound approve", "/resume", "/langfuse send", "/circuit reset ../x", "/approvals bogus"} {
		got, cmd := opsSlash(m, line)
		if cmd != nil || got.activeOverlay != overlayNone || got.confirmActive || !got.statusErr {
			t.Fatalf("%s should be an error line, got overlay=%v confirm=%v status=%q", line, got.activeOverlay, got.confirmActive, got.status)
		}
	}
	got, _ := opsSlash(m, "/langfuse")
	if !strings.Contains(plainLog(got), "langfuse export off") {
		t.Fatalf("/langfuse should print the export status:\n%s", plainLog(got))
	}
}

// TestProviderAndCircuitWrites: unpause lifts a pause, and circuit reset ends
// a streak, each under the run lock.
func TestProviderAndCircuitWrites(t *testing.T) {
	m := newReactModel(t)
	ws := m.cfg.WorkspaceDir
	now := time.Now().UTC()
	if err := providerpause.Set(ws, "anthropic", "auth", now.Add(time.Hour), now); err != nil {
		t.Fatal(err)
	}
	if msg := providerUnpauseCmd(m.cfg, "anthropic")().(actionMsg); msg.isErr || !strings.Contains(msg.status, "anthropic unpaused") {
		t.Fatalf("unpause = %+v", msg)
	}
	if _, paused := providerpause.Check(ws, "anthropic", now); paused {
		t.Fatal("anthropic is still paused")
	}
	if msg := providerUnpauseCmd(m.cfg, "anthropic")().(actionMsg); msg.status != "anthropic was not paused" {
		t.Fatalf("second unpause = %+v", msg)
	}

	store := ledger.New(ws)
	if err := os.WriteFile(store.CronPath(), []byte(`{"digest":{"total_runs":3,"total_successes":0,"total_failures":3,"consecutive_fails":3}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if msg := circuitResetCmd(m.cfg, "digest")().(actionMsg); msg.isErr || !strings.Contains(msg.status, "digest circuit reset") {
		t.Fatalf("circuit reset = %+v", msg)
	}
	if msg := circuitResetCmd(m.cfg, "heartbeat")().(actionMsg); msg.status != "heartbeat has no failure streak" {
		t.Fatalf("reset with no streak = %+v", msg)
	}
}

// TestResumeAsksAndQueues: /resume confirms naming the run, and the yes queues
// a resume of that run with the confirmation (the CLI's --confirm) and flags.
func TestResumeAsksAndQueues(t *testing.T) {
	m := feedbackModel(t)
	m.runCancel = func() {}
	// A settled run that cannot resume is refused at once, before any confirm.
	if got, _ := opsSlash(m, "/resume "+shortRunID(plainRunID)); got.confirmActive || !strings.Contains(got.status, "only a partial or failed completed run can resume") {
		t.Fatalf("/resume of an acknowledged run: active=%v status=%q", got.confirmActive, got.status)
	}
	for _, r := range m.snap.runs {
		if r.ID == plainRunID {
			r.Status = ledger.StatusPartial
		}
	}
	got, _ := opsSlash(m, "/resume "+shortRunID(plainRunID)+" --force --no-git")
	if !got.confirmActive || got.confirmKind != "run" || !strings.Contains(got.confirmPrompt, "Resume heartbeat run "+shortRunID(plainRunID)) {
		t.Fatalf("/resume should ask first, got active=%v prompt=%q", got.confirmActive, got.confirmPrompt)
	}
	got, _ = upd(t, got, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if len(got.runQueue) != 1 {
		t.Fatalf("queue = %+v", got.runQueue)
	}
	q := got.runQueue[0]
	if q.resume != plainRunID || !q.force || !q.noGit || !q.confirm || q.skill != "heartbeat" {
		t.Fatalf("queued resume = %+v", q)
	}
	if got, _ := opsSlash(m, "/resume "+shortRunID(plainRunID)+" some var"); got.confirmActive || !strings.Contains(got.status, "resume takes no var") {
		t.Fatalf("a var should be refused, got %q", got.status)
	}
}

// TestOutboundApproveShowsVersion: /outbound approve names the version hash
// and shows the card before anything is recorded; the yes records an approval
// of exactly that version.
func TestOutboundApproveShowsVersion(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv(outbound.KeyEnv, "test-outbound-key-0123456789abcdef0123")
	ws := t.TempDir()
	toml := "version = 1\n[security]\noutbound = \"approve\"\n[scheduler]\nowner = \"local\"\n[sandbox]\nmode = \"macos\"\n" +
		"[grants.disclose]\ncapabilities = [\"outbound_send\"]\ntargets = [\"acme/widget\"]\n"
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(ws, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	const id = "acme-widget-2026-10-09-auth"
	dir := filepath.Join(ws, filepath.FromSlash(outbound.DraftDir))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	draft := "---\nrepo: acme/widget\nseverity: high\nconfidence: high\nfingerprint: acme/widget|authz|src/a.go|handle|missing-check\nchannel: pvr\n" +
		"title: \"Widget: handler skips the auth check\"\nstatus: pending-operator-send\nauto_send: false\ncwe: CWE-862\ndetected_at: 2026-10-09\n---\n\n" +
		"<!-- REPORT-BODY-START -->\nThe handler skips the auth check.\n<!-- REPORT-BODY-END -->\n"
	if err := os.WriteFile(filepath.Join(dir, id+".md"), []byte(draft), 0o644); err != nil {
		t.Fatal(err)
	}
	dr, err := outbound.ReadDraft(ws, id)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := outbound.Save(ws, &outbound.Record{ID: id, Draft: dr.Path, Hash: dr.Hash, Channel: dr.Channel, Repo: dr.Repo, State: outbound.StatePending, CardedAt: now}, now); err != nil {
		t.Fatal(err)
	}
	m := model{cfg: cfg, focus: focusChat}
	m.initChat()
	got, _ := opsSlash(m, "/outbound approve acme-widget")
	version := dr.Hash[:8]
	if !got.confirmActive || got.confirmKind != "outbound-approve" || got.confirmArg != id+" "+version {
		t.Fatalf("approve should ask first with the version, got active=%v kind=%q arg=%q status=%q", got.confirmActive, got.confirmKind, got.confirmArg, got.status)
	}
	for _, want := range []string{"version " + version, "acme/widget", "sends this version on its next dispatch"} {
		if !strings.Contains(got.confirmPrompt, want) {
			t.Fatalf("approve prompt missing %q:\n%s", want, got.confirmPrompt)
		}
	}
	msg := outboundDecideCmd(cfg, id, "approve", version)().(actionMsg)
	if msg.isErr || !strings.Contains(msg.status, "approved "+id+" version "+version) {
		t.Fatalf("approve = %+v", msg)
	}
	if rec, _ := outbound.Load(ws, id); rec == nil || rec.State != outbound.StateApproved {
		t.Fatalf("record after approve: %+v", rec)
	}

	off := newReactModel(t)
	if got, _ := opsSlash(off, "/outbound approve "+id); got.confirmActive || !strings.Contains(got.status, "set [security] outbound = \"approve\"") {
		t.Fatalf("approve with outbound off should say how to turn it on, got %q", got.status)
	}
}
