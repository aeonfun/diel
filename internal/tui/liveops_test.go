package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/aeonfun/aeon-next/internal/pack"
	"github.com/aeonfun/aeon-next/internal/runner"
)

// Regression tests for the operator actions a live PTY session of the TUI
// turned up: scoped commits, pack install reporting, hand edits of aeon.toml,
// and busy checks before a confirm.

// firstDisabledSkill is a skill the scaffold ships disabled, to toggle on.
func firstDisabledSkill(t *testing.T, m model) string {
	t.Helper()
	for _, s := range m.snap.skills {
		if !s.Enabled {
			return s.Name
		}
	}
	t.Fatal("scaffold has no disabled skill to toggle")
	return ""
}

// TestToggleCommitsOnlyAeonToml: /enable (and x) commits aeon.toml, plus the
// workflow when the skill's schedule or secrets changed it, and /source set
// aeon.toml and the workflow that carries the engine pin. A file the operator
// had staged stays staged and out of the commit; it used to ride along with
// the toggle.
func TestToggleCommitsOnlyAeonToml(t *testing.T) {
	m := newPackModel(t)
	ws := m.cfg.WorkspaceDir
	mustWrite(t, filepath.Join(ws, "notes.txt"), "operator work\n")
	gitIn(t, ws, "add", "notes.txt")

	name := firstDisabledSkill(t, m)
	msg := toggleSkillCmd(m.cfg, name, "enable")().(actionMsg)
	if msg.isErr || !strings.Contains(msg.status, "committed") {
		t.Fatalf("toggle status = %+v", msg)
	}
	if files := gitIn(t, ws, "show", "--name-only", "--format=", "HEAD"); files != "aeon.toml" && files != ".github/workflows/aeon.yml\naeon.toml" {
		t.Fatalf("toggle commit holds %q, want aeon.toml and at most the workflow", files)
	}
	if got := gitIn(t, ws, "diff", "--cached", "--name-only"); got != "notes.txt" {
		t.Fatalf("staged after toggle = %q, want notes.txt still staged", got)
	}

	msg = sourceSetCmd(m.cfg, "owner/engine", "main")().(actionMsg)
	if msg.isErr || !strings.Contains(msg.status, "committed") {
		t.Fatalf("source status = %+v", msg)
	}
	if files := gitIn(t, ws, "show", "--name-only", "--format=", "HEAD"); files != ".github/workflows/aeon.yml\naeon.toml" {
		t.Fatalf("source commit holds %q, want aeon.toml and the workflow", files)
	}
	if wf := gitIn(t, ws, "show", "HEAD:.github/workflows/aeon.yml"); !strings.Contains(wf, `ENGINE_PIN: "owner/engine@main"`) {
		t.Fatalf("source commit did not pin the engine:\n%s", wf)
	}
	if got := gitIn(t, ws, "diff", "--cached", "--name-only"); got != "notes.txt" {
		t.Fatalf("staged after source set = %q, want notes.txt still staged", got)
	}
}

// TestPackReinstallReportsRealState: reinstalling a pack whose skill the
// operator enabled keeps that skill enabled, and the report says so instead of
// "(disabled)".
func TestPackReinstallReportsRealState(t *testing.T) {
	m := newPackModel(t)
	ws := m.cfg.WorkspaceDir
	req, err := parsePackInstall([]string{"research"}, ws)
	if err != nil {
		t.Fatal(err)
	}
	m, msg := runPackMsg(t, m, installPackCmd(m.cfg, req))
	if msg.action.isErr || !strings.Contains(msg.action.status, "(disabled)") {
		t.Fatalf("fresh install should be disabled: %+v", msg.action)
	}
	if err := pack.SetSkillEnabled(ws, "research-brief", "enable"); err != nil {
		t.Fatal(err)
	}
	_, msg = runPackMsg(t, m, installPackCmd(m.cfg, req))
	if msg.action.isErr {
		t.Fatalf("reinstall failed: %+v", msg.action)
	}
	if strings.Contains(msg.action.status, "(disabled)") || !strings.Contains(msg.action.status, "enabled: research-brief") {
		t.Fatalf("reinstall status should report the kept enabled skill: %q", msg.action.status)
	}
	if head := ansi.Strip(msg.lines[0]); strings.Contains(head, "(disabled)") {
		t.Fatalf("reinstall transcript line claims disabled: %q", head)
	}
}

// TestPackInstallErrorPrefixedOnce: a path that is gone by the time the
// confirmed install runs is reported once as a pack install error, not as
// "pack install: pack install: ...".
func TestPackInstallErrorPrefixedOnce(t *testing.T) {
	m := newPackModel(t)
	gone := filepath.Join(t.TempDir(), "gone")
	if err := os.Mkdir(gone, 0o755); err != nil {
		t.Fatal(err)
	}
	req, err := parsePackInstall([]string{gone}, m.cfg.WorkspaceDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	_, msg := runPackMsg(t, m, installPackCmd(m.cfg, req))
	if !msg.action.isErr || !strings.Contains(msg.action.status, "does not exist") {
		t.Fatalf("want a does-not-exist error: %+v", msg.action)
	}
	if n := strings.Count(msg.action.status, "pack install:"); n != 1 {
		t.Fatalf("status = %q, want the pack install prefix once", msg.action.status)
	}
}

// TestPackInstallRejectsBareWord: a source that is not a catalog name, an
// existing path, or a git URL is refused before the confirm; URLs and existing
// paths still reach it.
func TestPackInstallRejectsBareWord(t *testing.T) {
	tm, _ := newReactModel(t).execSlash("/pack install nonexistent")
	m := tm.(model)
	if m.confirmActive {
		t.Fatal("a bare unknown word must not reach the install confirm")
	}
	if last := ansi.Strip(m.chatLog[len(m.chatLog)-1]); !strings.Contains(last, "not a catalog pack") {
		t.Fatalf("want a clear refusal, got %q", last)
	}
	for _, src := range []string{"https://example.com/p.git", "git@example.com:o/p.git", "ssh://example.com/p", "file:///tmp/p", t.TempDir()} {
		tm, _ := newReactModel(t).execSlash("/pack install " + src)
		if !tm.(model).confirmActive {
			t.Fatalf("/pack install %s should reach the confirm", src)
		}
	}
}

// TestPackInstallSourceShapeMatchesPack: the TUI takes the sources the pack
// package takes, scp remotes without a user included, and refuses the paths it
// refuses (a slash before the colon, ./, a Windows drive) before the confirm.
func TestPackInstallSourceShapeMatchesPack(t *testing.T) {
	for _, src := range []string{"github.com:aeonfun/aeon-next.git", "gh-work:org/repo", "myhost:/srv/git/pack.git"} {
		tm, _ := newReactModel(t).execSlash("/pack install " + src)
		if !tm.(model).confirmActive {
			t.Errorf("/pack install %s should reach the confirm", src)
		}
	}
	for _, c := range []struct{ src, want string }{
		{"packs/my:pack", "not a catalog pack"},
		{"./no:such", "does not exist"},
		{"C:/nonexistent/pack", "does not exist"},
		{"Research", "did you mean research?"},
	} {
		tm, _ := newReactModel(t).execSlash("/pack install " + c.src)
		m := tm.(model)
		if m.confirmActive {
			t.Errorf("/pack install %s must not reach the confirm", c.src)
			continue
		}
		last := ansi.Strip(m.chatLog[len(m.chatLog)-1])
		if !strings.Contains(last, c.want) || strings.Count(last, "pack install:") != 1 {
			t.Errorf("/pack install %s: got %q, want %q with the pack install prefix once", c.src, last, c.want)
		}
	}
}

// TestHandEditedConfigAdopted: an aeon.toml edited outside the TUI is picked up
// by the next snapshot (a pure read) and adopted by Update, so /tick sees the
// heartbeat enabled without a restart. An unchanged file is not re-read, and a
// broken edit keeps the loaded config and says why.
func TestHandEditedConfigAdopted(t *testing.T) {
	m := newReactModel(t)
	m.snap = load(m.cfg)
	if m.cfg.Heartbeat.Enabled {
		t.Fatal("scaffold heartbeat should start disabled")
	}
	path := m.cfg.Path
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(raw), "[heartbeat]\nenabled = false", "[heartbeat]\nenabled = true", 1)
	if edited == string(raw) {
		t.Fatal("could not find the [heartbeat] enabled line to edit")
	}
	// The loop runs monolith, which a fresh init ships disabled.
	withMonolith := strings.Replace(edited, "[skills.monolith]\nenabled = false", "[skills.monolith]\nenabled = true", 1)
	if withMonolith == edited {
		t.Fatal("could not find the [skills.monolith] enabled line to edit")
	}
	edited = withMonolith
	mustWrite(t, path, edited)
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	snap := load(m.cfg)
	if snap.cfg == nil || !snap.cfg.Heartbeat.Enabled {
		t.Fatal("a changed aeon.toml should be re-read into the snapshot")
	}
	tm, _ := m.Update(loadedMsg{snap: snap})
	m = tm.(model)
	if !m.cfg.Heartbeat.Enabled {
		t.Fatal("Update should adopt the re-read config")
	}
	tm, _ = m.execSlash("/tick")
	if mm := tm.(model); !mm.confirmActive || mm.confirmKind != "tick" {
		t.Fatal("/tick should see the hand-enabled heartbeat")
	}
	if again := load(m.cfg); again.cfg != nil {
		t.Fatal("an unchanged aeon.toml must not be re-read")
	}
	mustWrite(t, path, edited+"\n[[[broken\n")
	if err := os.Chtimes(path, later.Add(time.Minute), later.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	bad := load(m.cfg)
	if bad.cfg != nil || bad.err == nil || !strings.Contains(bad.err.Error(), "aeon.toml") {
		t.Fatalf("a broken edit should keep the config and report it; cfg=%v err=%v", bad.cfg != nil, bad.err)
	}
}

// TestBusyRefusedBeforeConfirm: while a run holds the lock, the lock-taking
// confirms (toggle, source, pack) are refused up front with BusyStatus instead
// of asking y/n and then failing.
func TestBusyRefusedBeforeConfirm(t *testing.T) {
	m := newReactModel(t)
	m.snap = load(m.cfg)
	release, ok, err := runner.AcquireRunLock(m.cfg.WorkspaceDir, time.Now())
	if err != nil || !ok {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}
	defer release()
	name := firstDisabledSkill(t, m)
	for _, line := range []string{
		"/enable " + name,
		"/source set owner/engine",
		"/source clear",
		"/pack install https://example.com/p.git",
	} {
		tm, _ := m.execSlash(line)
		mm := tm.(model)
		if mm.confirmActive || mm.status != BusyStatus {
			t.Fatalf("%s while busy: confirm=%v status=%q", line, mm.confirmActive, mm.status)
		}
	}
	tm, _ := m.askConfirm("disable", name, "disable?")
	if mm := tm.(model); mm.confirmActive {
		t.Fatal("the x key / palette toggle confirm must be refused while busy")
	}
	// A confirm that takes no lock is unaffected.
	tm, _ = m.askConfirm("watchdog", "", watchdogPrompt)
	if !tm.(model).confirmActive {
		t.Fatal("watchdog does not take the lock and must still confirm")
	}
	release()
	tm, _ = m.execSlash("/enable " + name)
	if !tm.(model).confirmActive {
		t.Fatal("once the lock frees, /enable should confirm again")
	}
}

// TestPalettePackItems: the palette offers the packs and toolchain overlays,
// and choosing one opens it.
func TestPalettePackItems(t *testing.T) {
	m := newReactModel(t)
	items := m.buildPalette()
	for _, want := range []struct {
		kind string
		ov   overlay
	}{{"packs", overlayPacks}, {"toolchain", overlayToolchain}} {
		var it *paletteItem
		for i := range items {
			if items[i].kind == want.kind {
				it = &items[i]
			}
		}
		if it == nil {
			t.Fatalf("palette missing %s", want.kind)
		}
		tm, _, ok := m.paletteGuarded(*it)
		if !ok || tm.(model).activeOverlay != want.ov {
			t.Fatalf("choosing %s should open its overlay", want.kind)
		}
	}
}
