package tui

import (
	"errors"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/version"
)

// TestRenderOMP renders the /omp overlay from injected resolutions (no omp is
// run): every state names the pin and the override env; a mismatch or a missing
// omp points at /omp setup; a match does not.
func TestRenderOMP(t *testing.T) {
	cases := []struct {
		name string
		r    omp.Resolution
		want []string
		not  []string
	}{
		{"match", omp.Resolution{Pinned: "18.1.22", Path: "/c/omp", Source: "cache", Version: "18.1.22", Matches: true},
			[]string{"18.1.22", "/c/omp", "cache", "match", "yes"}, []string{"/omp setup"}},
		{"mismatch", omp.Resolution{Pinned: "18.1.22", Path: "/usr/bin/omp", Source: "path", Version: "18.1.11"},
			[]string{"18.1.11", "path", "no", "mismatch", "/omp setup"}, nil},
		{"version error", omp.Resolution{Pinned: "18.1.22", Path: "/x/omp", Source: "env", Err: errors.New("exit 1")},
			[]string{"env", "unknown", "exit 1"}, nil},
		{"missing", omp.Resolution{Pinned: "18.1.22", Err: errors.New("omp not found on PATH")},
			[]string{"(none)", "not found", "/omp setup"}, nil},
	}
	for _, c := range cases {
		out := ansi.Strip(renderOMP(c.r))
		for _, w := range append(c.want, "pinned", omp.PathEnv) {
			if !strings.Contains(out, w) {
				t.Errorf("%s: missing %q in\n%s", c.name, w, out)
			}
		}
		for _, n := range c.not {
			if strings.Contains(out, n) {
				t.Errorf("%s: unexpected %q in\n%s", c.name, n, out)
			}
		}
	}
}

// TestOMPSlashOpensOverlay: bare /omp opens the read-only overlay (its loader is
// not run here, so no omp is invoked); an unknown argument prints usage.
func TestOMPSlashOpensOverlay(t *testing.T) {
	m := newReactModel(t)
	tm, cmd := m.execSlash("/omp")
	mm := tm.(model)
	if mm.activeOverlay != overlayOMP || cmd == nil {
		t.Fatalf("/omp should open the omp overlay, got overlay=%v cmd=%v", mm.activeOverlay, cmd != nil)
	}
	if mm.overlayLoader(overlayOMP, "") == nil {
		t.Fatal("overlayOMP needs a loader for open and reload")
	}

	tm, _ = newReactModel(t).execSlash("/omp bogus")
	mm = tm.(model)
	if mm.activeOverlay != overlayNone || mm.confirmActive {
		t.Fatal("/omp with an unknown argument should neither open nor confirm")
	}
	if last := ansi.Strip(mm.chatLog[len(mm.chatLog)-1]); !strings.Contains(last, "usage: /omp") {
		t.Fatalf("want usage line, got %q", last)
	}
}

// TestOMPSetupConfirmGated: /omp setup asks first (naming the pinned version) and
// fetches nothing; y dispatches the setup with the working indicator.
func TestOMPSetupConfirmGated(t *testing.T) {
	calls := 0
	old := ompEnsure
	ompEnsure = func(string, bool) (string, error) { calls++; return "/cache/omp", nil }
	defer func() { ompEnsure = old }()

	m := newReactModel(t)
	tm, cmd := m.execSlash("/omp setup")
	m = tm.(model)
	if !m.confirmActive || m.confirmKind != "omp-setup" || cmd != nil {
		t.Fatalf("/omp setup must confirm first, got active=%v kind=%q cmd=%v", m.confirmActive, m.confirmKind, cmd != nil)
	}
	if !strings.Contains(m.confirmPrompt, omp.PinnedVersion) {
		t.Fatalf("prompt should name the pin, got %q", m.confirmPrompt)
	}
	if calls != 0 || m.inflight != 0 {
		t.Fatalf("nothing may run before the confirm, calls=%d inflight=%d", calls, m.inflight)
	}

	tm, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = tm.(model)
	if m.confirmActive || m.inflight != 1 || cmd == nil {
		t.Fatalf("y should dispatch the setup, got active=%v inflight=%d cmd=%v", m.confirmActive, m.inflight, cmd != nil)
	}
}

// TestOMPSetupCmdStatus drives the setup action with a stubbed Ensure: success
// reports the path, failure is an error status. Fetch is always allowed.
func TestOMPSetupCmdStatus(t *testing.T) {
	t.Setenv(omp.PathEnv, "")
	old, oldInspect := ompEnsure, ompInspect
	defer func() { ompEnsure, ompInspect = old, oldInspect }()
	pinned := strings.TrimPrefix(omp.PinnedVersion, "v")
	ompInspect = func(string) omp.Resolution {
		return omp.Resolution{Pinned: pinned, Path: "/cache/omp", Source: "cache", Version: pinned, Matches: true}
	}

	var gotBinary string
	var gotFetch bool
	ompEnsure = func(b string, fetch bool) (string, error) { gotBinary, gotFetch = b, fetch; return "/cache/omp", nil }
	cfg := &config.File{}
	cfg.OMP.Binary = "omp-custom"
	msg := ompSetupCmd(cfg)().(actionMsg)
	if msg.isErr || !strings.Contains(msg.status, "/cache/omp") || !strings.Contains(msg.status, pinned) {
		t.Fatalf("success status = %+v", msg)
	}
	if gotBinary != "omp-custom" || !gotFetch {
		t.Fatalf("Ensure called with binary=%q fetch=%v", gotBinary, gotFetch)
	}

	ompEnsure = func(string, bool) (string, error) { return "", errors.New("checksum mismatch") }
	msg = ompSetupCmd(nil)().(actionMsg)
	if !msg.isErr || !strings.Contains(msg.status, "checksum mismatch") {
		t.Fatalf("failure status = %+v", msg)
	}
}

// TestOMPSetupPalette: the palette always offers omp setup (no omp is run on the
// snapshot path) and choosing it opens the same confirm as /omp setup.
func TestOMPSetupPalette(t *testing.T) {
	m := newReactModel(t)
	items := m.buildPalette()
	idx := -1
	for i, it := range items {
		if it.kind == "omp-setup" {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatal("palette should include omp setup")
	}
	m.paletteOpen = true
	m.paletteItems = items
	m.paletteInput = textinput.New()
	m.paletteCursor = idx
	tm, cmd := m.updatePalette(tea.KeyMsg{Type: tea.KeyEnter})
	m = tm.(model)
	if m.paletteOpen || !m.confirmActive || m.confirmKind != "omp-setup" || cmd != nil || m.inflight != 0 {
		t.Fatalf("palette omp setup must confirm first, got open=%v active=%v kind=%q cmd=%v inflight=%d",
			m.paletteOpen, m.confirmActive, m.confirmKind, cmd != nil, m.inflight)
	}
}

// TestOMPAutocomplete: /omp is listed and its one argument is suggested.
func TestOMPAutocomplete(t *testing.T) {
	m := model{}
	ti := textinput.New()
	for _, c := range []struct {
		in   string
		want int
	}{{"/omp ", 1}, {"/omp se", 1}, {"/omp x", 0}} {
		ti.SetValue(c.in)
		m.chatInput = ti
		sugs := m.chatSuggestions()
		if len(sugs) != c.want {
			t.Fatalf("%q: got %d suggestions %+v", c.in, len(sugs), sugs)
		}
		if c.want == 1 && sugs[0].insert != "/omp setup" {
			t.Fatalf("%q: insert = %q", c.in, sugs[0].insert)
		}
	}
	for _, name := range []string{"/omp", "/version"} {
		found := false
		for _, c := range slashCmds {
			found = found || c.name == name
		}
		if !found {
			t.Fatalf("%s slash command not registered", name)
		}
	}
}

// TestVersionSlash: /version prints one line with the build and the omp pin.
func TestVersionSlash(t *testing.T) {
	m := newReactModel(t)
	before := len(m.chatLog)
	tm, cmd := m.execSlash("/version")
	mm := tm.(model)
	if cmd != nil {
		t.Fatal("/version is synchronous")
	}
	if got := len(mm.chatLog) - before; got != 2 { // echo + the version line
		t.Fatalf("want echo + 1 line, got %d new lines", got)
	}
	line := ansi.Strip(mm.chatLog[len(mm.chatLog)-1])
	for _, w := range []string{version.Short(), version.Revision(), "built", omp.PinnedVersion} {
		if !strings.Contains(line, w) {
			t.Fatalf("version line %q missing %q", line, w)
		}
	}
}

// TestAuthArgs pins the re-exec argv: --repo is appended only when given.
func TestAuthArgs(t *testing.T) {
	cases := []struct {
		action, provider, repo string
		want                   []string
	}{
		{"login", "", "", []string{"auth", "login"}},
		{"token", "anthropic", "", []string{"auth", "token", "anthropic"}},
		{"token", "grok", "acme/widgets", []string{"auth", "token", "grok", "--repo", "acme/widgets"}},
	}
	for _, c := range cases {
		if got := authArgs(c.action, c.provider, c.repo); !reflect.DeepEqual(got, c.want) {
			t.Errorf("authArgs(%q,%q,%q) = %v, want %v", c.action, c.provider, c.repo, got, c.want)
		}
	}
}

// TestTokenRepoArg: an explicit owner/name reaches the paste prompt (shown and
// carried to the push), an invalid slug is refused, and the mint path names the
// target before the terminal handoff.
func TestTokenRepoArg(t *testing.T) {
	tm, _ := newReactModel(t).execSlash("/token grok acme/widgets")
	mm := tm.(model)
	if !mm.tokenPasteActive || mm.tokenPasteRepo != "acme/widgets" {
		t.Fatalf("paste prompt should target acme/widgets, got active=%v repo=%q", mm.tokenPasteActive, mm.tokenPasteRepo)
	}
	if view := ansi.Strip(mm.viewTokenPaste(100, 20)); !strings.Contains(view, "acme/widgets") {
		t.Fatalf("paste view should name the repo:\n%s", view)
	}
	mm.tokenInput.SetValue("sk-durable-token-value")
	m2, cmd := mm.updateTokenPaste(tea.KeyMsg{Type: tea.KeyEnter})
	if m3 := m2.(model); m3.tokenPasteRepo != "" || m3.inflight != 1 || cmd == nil {
		t.Fatalf("submit should dispatch and clear the target, got repo=%q inflight=%d", m3.tokenPasteRepo, m3.inflight)
	}

	tm, cmd = newReactModel(t).execSlash("/token grok not-a-slug")
	mm = tm.(model)
	if mm.tokenPasteActive || cmd != nil {
		t.Fatal("an invalid repo must not open the paste prompt")
	}
	if last := ansi.Strip(mm.chatLog[len(mm.chatLog)-1]); !strings.Contains(last, "invalid repo") {
		t.Fatalf("want invalid repo line, got %q", last)
	}

	// The mint asks first, naming provider, secret and repo: the terminal
	// handoff hides the transcript, so the confirm is where the target shows.
	tm, cmd = newReactModel(t).execSlash("/token claude acme/widgets")
	mm = tm.(model)
	if mm.tokenPasteActive || cmd != nil || !mm.confirmActive || mm.confirmKind != "token-mint" {
		t.Fatalf("anthropic should confirm before the mint; paste=%v cmd=%v confirm=%v kind=%q", mm.tokenPasteActive, cmd != nil, mm.confirmActive, mm.confirmKind)
	}
	for _, want := range []string{"anthropic", "CLAUDE_CODE_OAUTH_TOKEN", "acme/widgets"} {
		if !strings.Contains(mm.confirmPrompt, want) {
			t.Fatalf("mint confirm %q should name %q", mm.confirmPrompt, want)
		}
	}
	m2, cmd = mm.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if cmd == nil {
		t.Fatal("confirming should hand off to the mint")
	}
	if last := ansi.Strip(m2.(model).chatLog[len(m2.(model).chatLog)-1]); !strings.Contains(last, "acme/widgets") {
		t.Fatalf("mint line should name the target, got %q", last)
	}
	tm, cmd = newReactModel(t).execSlash("/token claude acme/widgets")
	mm = tm.(model)
	if m2, cmd = mm.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}}); cmd != nil || m2.(model).confirmActive {
		t.Fatal("declining the confirm must not mint")
	}

	// A provider that looks like a flag would be parsed as one by the CLI.
	for _, line := range []string{"/token --repo=x/y", "/token -h acme/widgets"} {
		tm, cmd = newReactModel(t).execSlash(line)
		mm = tm.(model)
		if mm.tokenPasteActive || mm.confirmActive || cmd != nil {
			t.Fatalf("%s must be refused", line)
		}
		if last := ansi.Strip(mm.chatLog[len(mm.chatLog)-1]); !strings.Contains(last, "invalid provider") {
			t.Fatalf("%s: want invalid provider line, got %q", line, last)
		}
	}
}

// TestTokenTargetNeverShowsRemoteURL: a non-GitHub origin makes OriginRepo
// return the whole remote URL, credentials included. The label must not show
// it (the transcript is persisted to disk) and nothing may be pushed to it.
func TestTokenTargetNeverShowsRemoteURL(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	const secret = "s3cr3t-tok"
	for _, remote := range []string{"https://user:" + secret + "@gitlab.example.com/acme/widgets.git", "git@gitlab.example.com:acme/widgets.git"} {
		dir := t.TempDir()
		for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", remote}} {
			c := exec.Command("git", args...)
			c.Dir = dir
			if out, err := c.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
		}
		m := newReactModel(t)
		m.cfg = &config.File{WorkspaceDir: dir}
		if label := tokenTargetLabel(tokenTarget(m.cfg, "")); strings.Contains(label, "gitlab") || strings.Contains(label, secret) {
			t.Fatalf("label %q shows the remote", label)
		}
		for _, provider := range []string{"claude", "grok"} {
			tm, cmd := m.startToken(provider, "")
			mm := tm.(model)
			if mm.tokenPasteActive || mm.confirmActive || cmd != nil {
				t.Fatalf("%s: an unresolvable origin must not reach the push (remote %s)", provider, remote)
			}
			log := ansi.Strip(strings.Join(mm.chatLog, "\n"))
			if strings.Contains(log, secret) || strings.Contains(log, "gitlab") {
				t.Fatalf("the transcript shows the remote:\n%s", log)
			}
		}
	}
}

// TestTokenTargetOrigin: with no explicit repo the target is the origin remote,
// the same derivation the CLI uses; with none it says so instead of going blank.
func TestTokenTargetOrigin(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/acme/widgets.git"}} {
		c := exec.Command("git", args...)
		c.Dir = dir
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	cfg := &config.File{WorkspaceDir: dir}
	if got := tokenTarget(cfg, ""); got != "acme/widgets" {
		t.Fatalf("origin target = %q", got)
	}
	if got := tokenTarget(cfg, "other/repo"); got != "other/repo" {
		t.Fatalf("explicit target = %q", got)
	}
	if got := tokenTargetLabel(tokenTarget(nil, "")); !strings.Contains(got, "none found") {
		t.Fatalf("missing target label = %q", got)
	}
}

// TestAuthLoginable: the /auth overlay lists the cached loginable catalog (no omp
// call when the cache is warm) and says so when the catalog is unavailable.
func TestAuthLoginable(t *testing.T) {
	out := ansi.Strip(authLoginable(nil, []string{"anthropic  Anthropic", "xai-oauth  xAI"}))
	for _, w := range []string{"loginable providers", "anthropic  Anthropic", "xai-oauth  xAI", "/login <provider>"} {
		if !strings.Contains(out, w) {
			t.Fatalf("missing %q in\n%s", w, out)
		}
	}
	if out := ansi.Strip(renderLoginable(nil)); !strings.Contains(out, "unavailable") {
		t.Fatalf("empty catalog should say unavailable:\n%s", out)
	}
}
