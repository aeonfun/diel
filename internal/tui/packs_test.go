package tui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/pack"
	"github.com/aeonfun/aeon-next/internal/scaffold"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// newPackModel scaffolds a workspace with the research example vendored at
// examples/research (so the catalog name resolves), commits it to a fresh git
// repo, and returns a chat-capable model with a loaded snapshot. The operator's
// git config is kept out so signing or hooks never touch the test.
func newPackModel(t *testing.T) model {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	global := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(global, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.com")
	}
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_GLOBAL"} {
		t.Setenv(k, "")
	}
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(filepath.Join(dir, "examples", "research"), os.DirFS(filepath.Join("..", "..", "examples", "research"))); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "init", "-q")
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "init")
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	m := model{cfg: cfg, focus: focusChat}
	m.initChat()
	m.snap = load(cfg)
	return m
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// runPackMsg runs a pack action cmd and feeds its packResultMsg through Update,
// the way the bubbletea loop would, returning the settled model.
func runPackMsg(t *testing.T, m model, cmd tea.Cmd) (model, packResultMsg) {
	t.Helper()
	msg, ok := cmd().(packResultMsg)
	if !ok {
		t.Fatal("pack action did not return a packResultMsg")
	}
	tm, _ := m.Update(msg)
	return tm.(model), msg
}

// TestPackInstallSlash: /pack install <catalog name> asks first, naming the
// resolved source, the ref, and that skills install disabled; y dispatches the
// install. The install itself writes the pack disabled, reports its skills and
// scan findings, and commits every path it touched.
func TestPackInstallSlash(t *testing.T) {
	m := newPackModel(t)
	ws := m.cfg.WorkspaceDir

	tm, _ := m.execSlash("/pack install research")
	m = tm.(model)
	if !m.confirmActive || m.confirmKind != "pack-install" {
		t.Fatalf("/pack install should open the confirm; active=%v kind=%q", m.confirmActive, m.confirmKind)
	}
	wantSrc := filepath.Join(ws, "examples", "research")
	for _, want := range []string{"research", wantSrc, "ref default", "disabled"} {
		if !strings.Contains(m.confirmPrompt, want) {
			t.Fatalf("confirm prompt %q should mention %q", m.confirmPrompt, want)
		}
	}
	if strings.Contains(m.confirmPrompt, "WARNING") {
		t.Fatal("a plain install must not carry the wide-scope warning")
	}
	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = tm.(model)
	if m.inflight != 1 || cmd == nil {
		t.Fatalf("confirming should dispatch the install; inflight=%d cmd=%v", m.inflight, cmd != nil)
	}

	req, err := parsePackInstall([]string{"research"}, ws)
	if err != nil {
		t.Fatal(err)
	}
	m, msg := runPackMsg(t, m, installPackCmd(m.cfg, req))
	if msg.action.isErr || !msg.action.reloadCfg {
		t.Fatalf("install action = %+v, want success with reloadCfg", msg.action)
	}
	for _, want := range []string{"research-brief", "0 scan finding", "committed"} {
		if !strings.Contains(m.status, want) {
			t.Fatalf("status %q should mention %q", m.status, want)
		}
	}
	if m.inflight != 0 {
		t.Fatalf("inflight = %d after the result, want 0", m.inflight)
	}
	if !strings.Contains(strings.Join(m.chatLog, "\n"), "installed pack research") {
		t.Fatal("the install report should land in the transcript")
	}
	if sk := m.cfg.Skill("research-brief"); sk.Enabled {
		t.Fatal("a pack skill must install disabled")
	}
	if got := gitIn(t, ws, "log", "-1", "--format=%s"); got != "tui: install pack research" {
		t.Fatalf("last commit = %q", got)
	}
	if dirty := gitIn(t, ws, "status", "--porcelain"); dirty != "" {
		t.Fatalf("install left uncommitted changes:\n%s", dirty)
	}
}

// TestPackInstallWideScopeWarns: --allow-wide-scope survives the confirm and
// the prompt says loudly what it lifts.
func TestPackInstallWideScopeWarns(t *testing.T) {
	m := newPackModel(t)
	tm, _ := m.execSlash("/pack install research --ref v1 --allow-wide-scope")
	m = tm.(model)
	if !m.confirmActive {
		t.Fatal("/pack install should open the confirm")
	}
	for _, want := range []string{"WARNING --allow-wide-scope", "ref v1"} {
		if !strings.Contains(m.confirmPrompt, want) {
			t.Fatalf("confirm prompt %q should mention %q", m.confirmPrompt, want)
		}
	}
	req, err := parsePackInstall(strings.Fields(m.confirmArg), m.cfg.WorkspaceDir)
	if err != nil || !req.wide || req.ref != "v1" {
		t.Fatalf("confirm arg %q re-parsed to %+v (%v)", m.confirmArg, req, err)
	}
}

// TestPackInstallFromEngineSource: a catalog name whose vendored copy is not
// found from this workspace resolves to its directory in the engine source, and
// the confirm names it. When the fetch fails the install ends in the plain
// not-vendored message. A missing source prints usage.
func TestPackInstallFromEngineSource(t *testing.T) {
	m := newPackModel(t)
	tm, _ := m.execSlash("/pack install crypto")
	m = tm.(model)
	repo, ref := pack.EnginePin(m.cfg.WorkspaceDir)
	if want := repo + "@" + ref + "#examples/crypto"; !m.confirmActive || !strings.Contains(m.confirmPrompt, want) {
		t.Fatalf("confirm %v %q, want it to name %s", m.confirmActive, m.confirmPrompt, want)
	}
	t.Setenv("AEON_GIT_BASE", "file://"+filepath.ToSlash(filepath.Join(t.TempDir(), "none")))
	t.Setenv("AEON_SOURCE_TOKEN", "x")
	req, err := parsePackInstall([]string{"crypto"}, m.cfg.WorkspaceDir)
	if err != nil {
		t.Fatal(err)
	}
	_, msg := runPackMsg(t, m, installPackCmd(m.cfg, req))
	if !msg.action.isErr || !strings.Contains(msg.action.status, "pack crypto is not vendored here") || !strings.Contains(msg.action.status, "install it by path or git URL") {
		t.Fatalf("failed fetch status = %+v", msg.action)
	}
	m.confirmActive = false
	tm, _ = m.execSlash("/pack install")
	m = tm.(model)
	if !strings.Contains(m.chatLog[len(m.chatLog)-1], "usage") {
		t.Fatalf("last line = %q, want usage", m.chatLog[len(m.chatLog)-1])
	}
}

// TestPackRemoveSlash: /pack remove asks first, listing the skills and dirs it
// deletes; the removal then commits, deletions included.
func TestPackRemoveSlash(t *testing.T) {
	m := newPackModel(t)
	req, _ := parsePackInstall([]string{"research"}, m.cfg.WorkspaceDir)
	m, _ = runPackMsg(t, m, installPackCmd(m.cfg, req))
	m.snap = load(m.cfg)

	tm, _ := m.execSlash("/pack remove research")
	m = tm.(model)
	if !m.confirmActive || m.confirmKind != "pack-remove" {
		t.Fatalf("/pack remove should open the confirm; active=%v kind=%q", m.confirmActive, m.confirmKind)
	}
	for _, want := range []string{"research-brief", "packs/research", "skills/research-brief"} {
		if !strings.Contains(m.confirmPrompt, want) {
			t.Fatalf("confirm prompt %q should mention %q", m.confirmPrompt, want)
		}
	}
	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = tm.(model)
	if m.inflight != 1 || cmd == nil {
		t.Fatal("confirming should dispatch the remove")
	}

	ent := m.installedPack("research")
	m, msg := runPackMsg(t, m, removePackCmd(m.cfg, *ent))
	if msg.action.isErr || !strings.Contains(m.status, "committed") {
		t.Fatalf("remove status = %q (err=%v)", m.status, msg.action.isErr)
	}
	ws := m.cfg.WorkspaceDir
	if _, err := os.Stat(filepath.Join(ws, "skills", "research-brief")); !os.IsNotExist(err) {
		t.Fatal("the pack skill dir should be gone")
	}
	if got := gitIn(t, ws, "log", "-1", "--format=%s"); got != "tui: remove pack research" {
		t.Fatalf("last commit = %q", got)
	}
	if dirty := gitIn(t, ws, "status", "--porcelain"); dirty != "" {
		t.Fatalf("remove left uncommitted changes:\n%s", dirty)
	}
	tm, _ = m.execSlash("/pack remove nope")
	m = tm.(model)
	if m.confirmActive || !strings.Contains(m.chatLog[len(m.chatLog)-1], "not installed") {
		t.Fatal("removing a pack that is not installed should error, not confirm")
	}
}

// TestPackVerifySlash: /pack verify asks first (it fetches the source again and
// commits), naming the source; y dispatches async. The result lists every
// lifecycle step in the transcript and a pass marks the lock verified.
func TestPackVerifySlash(t *testing.T) {
	m := newPackModel(t)
	req, _ := parsePackInstall([]string{"research"}, m.cfg.WorkspaceDir)
	m, _ = runPackMsg(t, m, installPackCmd(m.cfg, req))
	m.snap = load(m.cfg)

	tm, cmd := m.execSlash("/pack verify research")
	m = tm.(model)
	if !m.confirmActive || m.confirmKind != "pack-verify" || m.inflight != 0 || cmd != nil {
		t.Fatalf("/pack verify should open the confirm, not run; active=%v kind=%q inflight=%d", m.confirmActive, m.confirmKind, m.inflight)
	}
	for _, want := range []string{"research", req.src, "commits"} {
		if !strings.Contains(m.confirmPrompt, want) {
			t.Fatalf("confirm prompt %q should mention %q", m.confirmPrompt, want)
		}
	}
	tm, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = tm.(model)
	if m.inflight != 1 || cmd == nil {
		t.Fatal("confirming should dispatch the verify")
	}
	m, msg := runPackMsg(t, m, verifyPackCmd(m.cfg, "research"))
	if msg.action.isErr || !strings.Contains(m.status, "passed") {
		t.Fatalf("verify status = %q (err=%v)", m.status, msg.action.isErr)
	}
	log := strings.Join(m.chatLog, "\n")
	for _, step := range []string{"add", "connect", "use", "disable", "re-enable", "remove"} {
		if !strings.Contains(log, step) {
			t.Fatalf("transcript should list step %q:\n%s", step, log)
		}
	}
	lock, _ := pack.LoadLock(m.cfg.WorkspaceDir)
	if !lock.Packs[0].Verified {
		t.Fatal("a passing verify should mark the lock entry verified")
	}
	if dirty := gitIn(t, m.cfg.WorkspaceDir, "status", "--porcelain"); dirty != "" {
		t.Fatalf("verify left uncommitted changes:\n%s", dirty)
	}
}

// TestPacksOverlay: the /packs loader shows the installed pack's lock fields and
// the catalog, with a vendored entry's path and a remote-only one's engine
// source.
func TestPacksOverlay(t *testing.T) {
	m := newPackModel(t)
	req, _ := parsePackInstall([]string{"research"}, m.cfg.WorkspaceDir)
	m, _ = runPackMsg(t, m, installPackCmd(m.cfg, req))

	tm, cmd := m.execSlash("/packs")
	m = tm.(model)
	if m.activeOverlay != overlayPacks || cmd == nil {
		t.Fatal("/packs should open the packs overlay")
	}
	out := loadPacks(m.cfg)
	repo, ref := pack.EnginePin(m.cfg.WorkspaceDir)
	for _, want := range []string{
		"installed  1 pack(s)", "research 0.1.0", "verification-pending", "research-brief",
		"installed at", "research (installed)", "installable: " + filepath.Join(m.cfg.WorkspaceDir, "examples", "research"),
		"crypto", "installable: " + repo + "@" + ref + "#examples/crypto",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("packs overlay missing %q:\n%s", want, out)
		}
	}
}

// TestEnableDisableSlash: /enable and /disable reuse the toggle confirm, skip it
// when the skill is already in that state, and refuse an unknown skill.
func TestEnableDisableSlash(t *testing.T) {
	m := model{snap: snapshot{skills: []*skill.Skill{{Name: "digest", Enabled: true}, {Name: "research-brief"}}}}
	m.chatInput = textinput.New()

	tm, _ := m.execSlash("/enable research-brief")
	m = tm.(model)
	if !m.confirmActive || m.confirmKind != "enable" || m.confirmArg != "research-brief" {
		t.Fatalf("/enable should arm the enable confirm; kind=%q arg=%q", m.confirmKind, m.confirmArg)
	}
	tm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = tm.(model)
	if m.inflight != 1 || cmd == nil {
		t.Fatal("confirming /enable should dispatch the toggle")
	}

	m.inflight = 0
	tm, _ = m.execSlash("/disable digest")
	m = tm.(model)
	if !m.confirmActive || m.confirmKind != "disable" {
		t.Fatal("/disable should arm the disable confirm")
	}
	m.confirmActive = false

	tm, _ = m.execSlash("/enable digest")
	m = tm.(model)
	if m.confirmActive || !strings.Contains(m.chatLog[len(m.chatLog)-1], "already enabled") {
		t.Fatal("/enable on an enabled skill should say so, not confirm")
	}
	tm, _ = m.execSlash("/disable nope")
	m = tm.(model)
	if m.confirmActive || !strings.Contains(m.chatLog[len(m.chatLog)-1], "no such skill") {
		t.Fatal("/disable on an unknown skill should error")
	}
}

// TestPackSuggestions: autocomplete offers the subcommands, catalog names for
// install, installed packs for verify and remove, and only the skills a toggle
// would change for /enable and /disable.
func TestPackSuggestions(t *testing.T) {
	m := model{snap: snapshot{
		skills: []*skill.Skill{{Name: "digest", Enabled: true}, {Name: "research-brief"}},
		packs:  []pack.Entry{{Name: "research"}},
	}}
	cases := map[string]string{
		"/pack i":           "/pack install ",
		"/pack install res": "/pack install research",
		"/pack remove r":    "/pack remove research",
		"/pack verify ":     "/pack verify research",
		"/enable ":          "/enable research-brief",
		"/disable ":         "/disable digest",
		"/tool":             "/toolchain",
	}
	for input, want := range cases {
		ti := textinput.New()
		ti.SetValue(input)
		m.chatInput = ti
		sugs := m.chatSuggestions()
		if len(sugs) != 1 || sugs[0].insert != want {
			var got []string
			for _, s := range sugs {
				got = append(got, s.insert)
			}
			t.Fatalf("%q suggested %q, want only %q", input, got, want)
		}
	}
}

// TestToolchainOverlay: the /toolchain loader lists each enabled skill's
// declared tools, flagging one with no staging recipe; a disabled skill's tools
// are left out.
func TestToolchainOverlay(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	for name, enabled := range map[string]bool{"tc-on": true, "tc-off": false} {
		sd := filepath.Join(dir, "skills", name)
		if err := os.MkdirAll(sd, 0o755); err != nil {
			t.Fatal(err)
		}
		manifest := "name = \"" + name + "\"\ntoolchain = [\"semgrep\", \"no-such-tool-" + name + "\"]\n"
		if err := os.WriteFile(filepath.Join(sd, "skill.toml"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sd, "SKILL.md"), []byte("# "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(filepath.Join(dir, "aeon.toml"), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		on := "false"
		if enabled {
			on = "true"
		}
		_, _ = f.WriteString("\n[skills." + name + "]\nenabled = " + on + "\n")
		_ = f.Close()
	}
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	m := model{cfg: cfg}
	m.chatInput = textinput.New()
	tm, cmd := m.execSlash("/toolchain")
	if tm.(model).activeOverlay != overlayToolchain || cmd == nil {
		t.Fatal("/toolchain should open the toolchain overlay")
	}
	out := loadToolchain(cfg)
	for _, want := range []string{"tc-on", "semgrep", "no-such-tool-tc-on", "no staging recipe"} {
		if !strings.Contains(out, want) {
			t.Fatalf("toolchain overlay missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "tc-off") {
		t.Fatalf("a disabled skill's toolchain should not be listed:\n%s", out)
	}
}
