package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/ledger"
	"github.com/aeonfun/diel/internal/mcpproxy"
	"github.com/aeonfun/diel/internal/omp"
	"github.com/aeonfun/diel/internal/sandbox"
)

// wireBrowser gives cfg a computer-use browser server and an unscoped
// computer_use grant, so a browse skill's browser tool survives the capability
// strip and the run reaches the model.
func wireBrowser(cfg *config.File) {
	cfg.Tools.Servers = []config.ToolServer{{Name: "browser", Command: "mcp-browser", Capability: "computer_use"}}
	cfg.Grants = map[string]config.Grant{"cu": {Capabilities: []string{"computer_use"}}}
}

func setupBrowseSkill(t *testing.T) (string, *config.File) {
	t.Helper()
	// Force the local executor so the local-only preflight is exercised even when
	// the suite runs on GitHub Actions.
	t.Setenv("GITHUB_ACTIONS", "")
	// A run writes per-run files under os.TempDir() and omp's isolated HOME lives
	// at a fixed path there; give each test a private TMPDIR, and a HOME with no
	// ~/.omp like a fresh CI runner, so a test never touches the operator's.
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("HOME", filepath.Join(tmp, "home"))
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "browse", "skill.toml"),
		"name = \"browse\"\nruntime = \"local\"\nwrite_scope = \"own-memory\"\ncapabilities = [\"computer_use\"]\napproval = \"per_action\"\ntools = [\"read\", \"write\", \"browser.browser_navigate\"]\n")
	mustWrite(t, filepath.Join(root, "skills", "browse", "SKILL.md"), "# browse\nResearch a topic in the browser.\n")
	cfg, err := config.Load(filepath.Join(root, "diel.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["browse"] = config.SkillConfig{Enabled: true, Runtime: "local", WriteScope: "own-memory"}
	wireBrowser(cfg)
	return root, cfg
}

// TestComputerUseSkippedWhenDisabled: a computer-use skill fails closed when the
// subsystem is not configured - the run is skipped, not started.
func TestComputerUseSkippedWhenDisabled(t *testing.T) {
	root, cfg := setupBrowseSkill(t)
	fake := &fakeOMP{writeOK: filepath.Join(root, "output", "browse", "out.md"), text: "DONE"}
	// A config-shaped skip surfaces the reason as the returned error too; the
	// record still records it.
	rec, err := Run(context.Background(), cfg, Options{Skill: "browse", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if rec == nil || !strings.Contains(rec.Error, "computer use") {
		t.Fatalf("disabled computer use should skip with a reason, got rec %+v err %v", rec, err)
	}
	if fake.calls != 0 {
		t.Fatalf("the model must not run when computer use is refused, calls=%d", fake.calls)
	}
}

// TestComputerUseRemoteBackendOnActions: a remote-browser backend (browserbase)
// clears the computer-use preflight on the Actions executor - the run reaches the
// model with its guardrails instead of skipping "local-only". This is the step
// that adds cloud computer-use capacity.
func TestComputerUseRemoteBackendOnActions(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "browse", "skill.toml"),
		"name = \"browse\"\nruntime = \"any\"\nwrite_scope = \"own-memory\"\ncapabilities = [\"computer_use\"]\napproval = \"per_action\"\ntools = [\"browser.browser_navigate\"]\n")
	mustWrite(t, filepath.Join(root, "skills", "browse", "SKILL.md"), "# browse\nResearch a topic in the browser.\n")
	cfg, err := config.Load(filepath.Join(root, "diel.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["browse"] = config.SkillConfig{Enabled: true, Runtime: "any", WriteScope: "own-memory"}
	// Remote browser: no local profile, allowed off the local executor.
	cfg.ComputerUse = config.ComputerUse{Enabled: true, Backend: "browserbase", AllowDomains: []string{"example.com"}}
	wireBrowser(cfg)

	fake := &fakeOMP{writeOK: filepath.Join(root, "output", "browse", "out.md"), text: "DONE"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "browse", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rec.Error, "local-only") {
		t.Fatalf("remote backend on actions must not be refused as local-only: %q", rec.Error)
	}
	if fake.calls == 0 {
		t.Fatalf("a remote computer-use run on actions should reach the model; status %q error %q", rec.Status, rec.Error)
	}
	if !strings.Contains(fake.last.AppendSys, "Computer-use guardrails") {
		t.Fatalf("guardrails not injected on the remote backend:\n%s", fake.last.AppendSys)
	}
}

// TestComputerUseGuardrailsInjected: when the subsystem is properly configured
// the run proceeds and carries its guardrails into the system prompt.
func TestComputerUseGuardrailsInjected(t *testing.T) {
	root, cfg := setupBrowseSkill(t)
	cfg.ComputerUse = config.ComputerUse{
		Enabled:      true,
		ProfileDir:   filepath.Join(root, ".profile"),
		AllowDomains: []string{"example.com"},
	}
	fake := &fakeOMP{writeOK: filepath.Join(root, "output", "browse", "out.md"), text: "DONE"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "browse", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if fake.calls == 0 {
		t.Fatalf("a configured computer-use run should reach the model; status %q error %q", rec.Status, rec.Error)
	}
	if !strings.Contains(fake.last.AppendSys, "Computer-use guardrails") {
		t.Fatalf("guardrails not injected into the system prompt:\n%s", fake.last.AppendSys)
	}
	if !strings.Contains(fake.last.AppendSys, "example.com") {
		t.Fatalf("allowlist not in the system prompt:\n%s", fake.last.AppendSys)
	}
}

// TestWrapComputerUseServers: a computer-use server is rewritten to run behind the
// interceptor proxy (self + computer-use proxy + --workspace/--run/--log + -- cmd
// args), while a non-computer-use server in the same run is left untouched.
func TestWrapComputerUseServers(t *testing.T) {
	t.Parallel()
	cfg := &config.File{WorkspaceDir: "/ws"}
	cfg.Tools.Servers = []config.ToolServer{
		{Name: "bb", Command: "mcp-bb", Args: []string{"--flag"}, Capability: "computer_use"},
		{Name: "vercel", Command: "mcp-vercel", Capability: "deploy"},
	}
	in := []config.ToolServer{
		{Name: "bb", Command: "mcp-bb", Args: []string{"--flag"}, Capability: "computer_use"},
		{Name: "vercel", Command: "mcp-vercel", Capability: "deploy"},
	}
	approved := []string{"mcp__bb_start", "mcp__bb_navigate", "mcp__vercel_deploy"}
	out := wrapComputerUseServers(in, approved, cfg, cuWrap{RunID: "run-1", Spool: "/tmp/spool.log", CatalogFiles: map[string]string{"bb": "/tmp/bb.catalog.json"}})

	self, _ := os.Executable()
	var bb, vercel config.ToolServer
	for _, s := range out {
		switch s.Name {
		case "bb":
			bb = s
		case "vercel":
			vercel = s
		}
	}
	if bb.Command != self {
		t.Fatalf("computer-use server command should be the diel binary %q, got %q", self, bb.Command)
	}
	want := []string{"computer-use", "proxy", "--workspace", "/ws", "--server", "bb", "--run", "run-1", "--log", "/tmp/spool.log",
		"--catalog", "/tmp/bb.catalog.json", "--allow-tool", "mcp__bb_start", "--allow-tool", "mcp__bb_navigate", "--", "mcp-bb", "--flag"}
	if strings.Join(bb.Args, " ") != strings.Join(want, " ") {
		t.Fatalf("wrapped args mismatch:\n got %v\nwant %v", bb.Args, want)
	}
	if vercel.Command != "mcp-vercel" || len(vercel.Args) != 0 {
		t.Fatalf("non-computer-use server must be untouched, got %+v", vercel)
	}
}

// TestWrapComputerUseServersInteractive: the --interactive flag is added only when
// requested, so an unattended run stays fail-closed on confirm.
func TestWrapComputerUseServersInteractive(t *testing.T) {
	t.Parallel()
	cfg := &config.File{WorkspaceDir: "/ws"}
	cfg.Tools.Servers = []config.ToolServer{{Name: "bb", Command: "mcp-bb", Capability: "computer_use"}}
	in := []config.ToolServer{{Name: "bb", Command: "mcp-bb", Capability: "computer_use"}}
	out := wrapComputerUseServers(in, []string{"mcp__bb_start"}, cfg, cuWrap{Interactive: true})
	if !containsArg(out[0].Args, "--interactive") {
		t.Fatalf("--interactive should be present when interactive=true: %v", out[0].Args)
	}
	out = wrapComputerUseServers(in, []string{"mcp__bb_start"}, cfg, cuWrap{})
	if containsArg(out[0].Args, "--interactive") {
		t.Fatalf("--interactive must be absent when interactive=false: %v", out[0].Args)
	}
}

// TestBrowserToolNeedsComputerUseManifest: a skill that lists a browser tool but
// does not declare computer_use gets no browser, even with a config-wide
// computer_use grant. Its run never went through the preflight, the guardrails
// or the interceptor, so the tool is stripped and no browser server is written.
func TestBrowserToolNeedsComputerUseManifest(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("HOME", filepath.Join(tmp, "home"))
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "peek", "skill.toml"),
		"name = \"peek\"\nruntime = \"local\"\nwrite_scope = \"own-memory\"\ntools = [\"read\", \"browser.browser_navigate\"]\n")
	mustWrite(t, filepath.Join(root, "skills", "peek", "SKILL.md"), "# peek\nLook at a page.\n")
	cfg, err := config.Load(filepath.Join(root, "diel.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["peek"] = config.SkillConfig{Enabled: true, Runtime: "local", WriteScope: "own-memory"}
	cfg.ComputerUse = config.ComputerUse{Enabled: true, ProfileDir: filepath.Join(root, ".profile"), AllowDomains: []string{"example.com"}}
	wireBrowser(cfg)

	fake := &fakeOMP{writeOK: filepath.Join(root, "output", "peek", "out.md"), text: "DONE"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "peek", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !contains(rec.StrippedCaps, "computer_use") {
		t.Fatalf("computer_use must be stripped from a skill that does not declare it: %v", rec.StrippedCaps)
	}
	if fake.calls == 0 {
		t.Fatalf("the run should reach the model without the browser; status %q error %q", rec.Status, rec.Error)
	}
	for _, tool := range fake.last.Tools {
		if strings.Contains(tool, "browser") {
			t.Fatalf("browser tool reached a skill without computer_use: %v", fake.last.Tools)
		}
	}
	if fake.sawMCP {
		t.Fatal("no MCP server should be written for a skill whose only server is a stripped browser")
	}
}

// TestWrapPlainServersNeverPassesBrowserBare: a computer-use server is kept only
// when it is already behind the interceptor. One that is not (left bare, or not a
// stdio server) is dropped and reported, never passed to omp unwrapped, while a
// plain server still goes behind the plain proxy.
func TestWrapPlainServersNeverPassesBrowserBare(t *testing.T) {
	t.Parallel()
	cfg := &config.File{WorkspaceDir: "/ws"}
	cfg.Tools.Servers = []config.ToolServer{
		{Name: "bb", Command: "mcp-bb", Capability: "computer_use"},
		{Name: "remote", Transport: "http", Capability: "computer_use"},
		{Name: "notes", Command: "mcp-notes"},
	}
	approved := []string{"mcp__bb_start", "mcp__remote_start", "mcp__notes_read"}
	self, _ := os.Executable()

	out, unguarded := wrapPlainServers(cfg.Tools.Servers, approved, approved, cfg, nil)
	if strings.Join(unguarded, ",") != "bb,remote" {
		t.Fatalf("unwrapped browser servers must be reported, got %v", unguarded)
	}
	for _, s := range out {
		if s.Name == "bb" || s.Name == "remote" {
			t.Fatalf("a browser server must never be passed through bare: %+v", s)
		}
		if s.Name == "notes" && (s.Command != self || !containsArg(s.Args, "mcp-notes")) {
			t.Fatalf("a plain server should go behind the plain proxy: %+v", s)
		}
	}

	wrapped := wrapComputerUseServers(cfg.Tools.Servers[:1], approved, cfg, cuWrap{})
	out, unguarded = wrapPlainServers(wrapped, approved, approved, cfg, nil)
	if len(unguarded) != 0 || len(out) != 1 || out[0].Command != self || out[0].Args[0] != "computer-use" {
		t.Fatalf("a server behind the interceptor must be kept as is: out=%+v unguarded=%v", out, unguarded)
	}
}

func containsArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

// TestOmpToolsDedupsServerPrefix pins the real omp mount naming: a dotted
// skill.toml entry "server.tool" becomes mcp__<server>_<tool>, except when the
// server's own tool name already carries the server as a prefix, in which case
// omp de-duplicates instead of doubling it. Verified against a live
// @playwright/mcp server: a server configured as "browser" exposing a tool
// literally named "browser_navigate" mounts as mcp__browser_navigate, not
// mcp__browser_browser_navigate; a server configured under an unrelated name
// ("zzz") exposing the same tool mounts as mcp__zzz_browser_navigate, so the
// prefix is real and must be matched, not simply dropped.
func TestOmpToolsDedupsServerPrefix(t *testing.T) {
	t.Parallel()
	got := ompTools([]string{
		"browser.browser_navigate",
		"zzz.browser_navigate",
		"vercel.deploy",
	})
	want := []string{"mcp__browser_navigate", "mcp__zzz_browser_navigate", "mcp__vercel_deploy"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ompTools mismatch:\n got %v\nwant %v", got, want)
	}
}

// TestComputerUseKeepsStrictToolsAllowlist: a computer-use run passes omp the
// skill's declared tools as a strict --tools list, like any other run. #199 had
// dropped the list (omp could not discover a slow browser server in time), which
// handed the model every omp built-in - bash, fetch, omp's own browser - in yolo
// mode, around the interceptor. The pre-run probe plus the interceptor's catalog
// answer fixed discovery, so the list is back.
func TestComputerUseKeepsStrictToolsAllowlist(t *testing.T) {
	root, cfg := setupBrowseSkill(t)
	cfg.ComputerUse = config.ComputerUse{
		Enabled:      true,
		ProfileDir:   filepath.Join(root, ".profile"),
		AllowDomains: []string{"example.com"},
	}
	fake := &fakeOMP{writeOK: filepath.Join(root, "output", "browse", "out.md"), text: "DONE"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "browse", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if fake.calls == 0 {
		t.Fatalf("a configured computer-use run should reach the model; status %q error %q", rec.Status, rec.Error)
	}
	want := "read,write,mcp__browser_navigate"
	if got := strings.Join(fake.last.Tools, ","); got != want || fake.last.NoTools {
		t.Fatalf("computer-use run must pass the strict --tools list %q, got %q (NoTools=%v)", want, got, fake.last.NoTools)
	}
}

// TestComputerUsePinsBrowserUseConfigDir: a local computer-use run points
// browser-use at the config Diel wrote, so an operator or runner
// XDG_CONFIG_HOME cannot make it read an unrestricted one. It holds with no
// ~/.omp (a fresh Actions runner, where omp has no isolated HOME): the config
// lives in a per-run dir outside the workspace, removed when the run ends.
func TestComputerUsePinsBrowserUseConfigDir(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	root, cfg := setupBrowseSkill(t)
	if _, err := os.Stat(filepath.Join(os.Getenv("HOME"), ".omp")); err == nil {
		t.Fatal("test setup: HOME must lack ~/.omp so omp has no isolated HOME")
	}
	cfg.ComputerUse = config.ComputerUse{
		Enabled:      true,
		ProfileDir:   filepath.Join(root, ".profile"),
		AllowDomains: []string{"example.com"},
	}
	fake := &configSnoopOMP{fakeOMP: &fakeOMP{writeOK: filepath.Join(root, "output", "browse", "out.md"), text: "DONE"}}
	if _, err := Run(context.Background(), cfg, Options{Skill: "browse", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	}); err != nil {
		t.Fatal(err)
	}
	if fake.dir == "" {
		t.Fatal("a local computer-use run must set BROWSER_USE_CONFIG_DIR in the omp child env")
	}
	if !strings.HasPrefix(fake.dir, os.TempDir()) || strings.HasPrefix(fake.dir, root) {
		t.Fatalf("BROWSER_USE_CONFIG_DIR %s must be a per-run dir under TMPDIR, outside the workspace", fake.dir)
	}
	if !strings.Contains(fake.config, `"example.com"`) {
		t.Fatalf("BROWSER_USE_CONFIG_DIR %s must hold the provisioned allowlist config during the run: %s", fake.dir, fake.config)
	}
	if _, err := os.Stat(fake.dir); !os.IsNotExist(err) {
		t.Fatalf("per-run browser-use config dir %s must be removed after the run: %v", fake.dir, err)
	}
}

// configSnoopOMP records the pinned BROWSER_USE_CONFIG_DIR and the config it
// holds while omp runs, since the runner removes the dir once the run ends.
type configSnoopOMP struct {
	*fakeOMP
	dir, config string
}

func (f *configSnoopOMP) Run(ctx context.Context, req omp.Request) (omp.Result, error) {
	if f.dir == "" {
		env, cleanup, _ := omp.ChildEnvWithCleanup(req)
		defer cleanup()
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, "BROWSER_USE_CONFIG_DIR="); ok {
				f.dir = v
			}
		}
		if f.dir != "" {
			raw, _ := os.ReadFile(filepath.Join(f.dir, "config.json"))
			f.config = string(raw)
		}
	}
	return f.fakeOMP.Run(ctx, req)
}

// TestComputerUseSkipsWithoutGrantedBrowserTool: a computer-use skill whose
// browser tool is stripped (no computer_use grant) or never declared is skipped
// with the fix, instead of running a model with nothing real to drive.
func TestComputerUseSkipsWithoutGrantedBrowserTool(t *testing.T) {
	root, cfg := setupBrowseSkill(t)
	cfg.ComputerUse = config.ComputerUse{
		Enabled:      true,
		ProfileDir:   filepath.Join(root, ".profile"),
		AllowDomains: []string{"example.com"},
	}
	cfg.Grants = nil
	fake := &fakeOMP{writeOK: filepath.Join(root, "output", "browse", "out.md"), text: "DONE"}
	rec, _ := Run(context.Background(), cfg, Options{Skill: "browse", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if rec == nil || !strings.Contains(rec.Error, "no granted browser tool") {
		t.Fatalf("an ungranted browser tool should skip with the fix, got %+v", rec)
	}
	if fake.calls != 0 {
		t.Fatalf("the model must not run without a browser tool, calls=%d", fake.calls)
	}
}

// TestComputerUseActionLogIsStaged: the computer-use action log is the audit
// trail, so the publish step must stage memory/computer-use. It used to be left
// out, so the log stayed untracked and was lost on an ephemeral runner.
func TestComputerUseActionLogIsStaged(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "diel.toml"))
	if err != nil {
		t.Fatal(err)
	}
	g := &pathCaptureGit{}
	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoScore: true, NoNotify: true}, Deps{
		OMP:    &fakeOMP{text: "HEARTBEAT_OK"},
		Git:    g,
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	}); err != nil {
		t.Fatal(err)
	}
	if !contains(g.paths, filepath.Join("memory", "computer-use")) {
		t.Fatalf("memory/computer-use not staged; staged:\n%s", strings.Join(g.paths, "\n"))
	}
}

// TestWriteMCPMasksProfileServers: a profile-level server the run did not ask
// for is written as a disabled workspace entry, which overrides the profile
// entry of the same name (verified against omp 18.1.22), and the run's own
// servers stay enabled.
func TestWriteMCPMasksProfileServers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	mustWrite(t, filepath.Join(home, ".omp", "profiles", "diel", "agent", "mcp.json"),
		`{"mcpServers":{"browser":{"command":"browser-use","args":["--mcp"]},"own":{"command":"x"}}}`)
	mustWrite(t, filepath.Join(home, ".omp", "agent", "mcp.json"), `{"mcpServers":{"exa":{"command":"exa"}}}`)
	own := []config.ToolServer{{Name: "own", Command: "mcp-own"}}
	masked := maskedProfileServers("diel", own)
	if strings.Join(masked, ",") != "browser,exa" {
		t.Fatalf("masked = %v, want [browser exa]", masked)
	}
	path := filepath.Join(t.TempDir(), "mcp.json")
	if err := writeMCP(path, own, masked, nil); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	var v struct {
		Servers map[string]struct {
			Command string `json:"command"`
			Enabled *bool  `json:"enabled"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"browser", "exa"} {
		if e := v.Servers[name].Enabled; e == nil || *e {
			t.Fatalf("%s must be written disabled:\n%s", name, raw)
		}
	}
	if s := v.Servers["own"]; s.Command != "mcp-own" || s.Enabled != nil {
		t.Fatalf("the run's own server must stay enabled:\n%s", raw)
	}
}

// TestResolveCatalogTools: a bare server entry expands to every tool the probed
// server lists, a declared tool it lists passes, and one it does not list fails
// up front with the valid names.
func TestResolveCatalogTools(t *testing.T) {
	t.Parallel()
	cfg := &config.File{}
	cfg.Tools.Servers = []config.ToolServer{{Name: "browser", Capability: "computer_use"}}
	cat := &mcpproxy.Catalog{Init: json.RawMessage(`{}`), Tools: []json.RawMessage{
		json.RawMessage(`{"name":"browser_navigate"}`), json.RawMessage(`{"name":"browser_click"}`),
	}}
	cats := map[string]*mcpproxy.Catalog{"browser": cat}
	got, err := resolveCatalogTools(cfg, []string{"read", "browser"}, cats)
	if err != nil || strings.Join(got, ",") != "read,mcp__browser_navigate,mcp__browser_click" {
		t.Fatalf("bare expansion = %v, %v", got, err)
	}
	if _, err := resolveCatalogTools(cfg, []string{"browser.browser_navigate", "mcp__browser_click"}, cats); err != nil {
		t.Fatalf("listed tools must pass: %v", err)
	}
	_, err = resolveCatalogTools(cfg, []string{"browser.browser_goto"}, cats)
	if err == nil || !strings.Contains(err.Error(), "mcp__browser_navigate") {
		t.Fatalf("an unlisted tool must fail with the valid names, got %v", err)
	}
}

// TestToolServerUnderscoreName: a mounted tool name resolves to a configured
// server whose name contains "_", so it is still wrapped and grant-gated.
func TestToolServerUnderscoreName(t *testing.T) {
	t.Parallel()
	cfg := &config.File{}
	cfg.Tools.Servers = []config.ToolServer{{Name: "my_browser", Capability: "computer_use"}, {Name: "my"}}
	if got := toolServer(cfg, "mcp__my_browser_navigate"); got != "my_browser" {
		t.Fatalf("toolServer = %q, want my_browser", got)
	}
	if got := toolServer(cfg, "mcp__my_other"); got != "my" {
		t.Fatalf("toolServer = %q, want my", got)
	}
	if got := toolServer(cfg, "browser.navigate"); got != "browser" {
		t.Fatalf("dotted = %q", got)
	}
}

// TestWrapComputerUseServersConfirmDir: a routed confirm passes the hand-off dir
// and the configured timeout to the proxy, and the server's omp request timeout
// is raised past the operator's decision window.
func TestWrapComputerUseServersConfirmDir(t *testing.T) {
	t.Parallel()
	cfg := &config.File{WorkspaceDir: "/ws"}
	cfg.ComputerUse.ConfirmTimeoutMinutes = 5
	cfg.Tools.Servers = []config.ToolServer{{Name: "bb", Command: "mcp-bb", Capability: "computer_use"}}
	out := wrapComputerUseServers(cfg.Tools.Servers, []string{"mcp__bb_start"}, cfg, cuWrap{ConfirmDir: "/tmp/cd"})
	got := strings.Join(out[0].Args, " ")
	if !strings.Contains(got, "--confirm-dir /tmp/cd --confirm-timeout 5m0s") {
		t.Fatalf("confirm flags missing: %s", got)
	}
	path := filepath.Join(t.TempDir(), "mcp.json")
	if err := writeMCP(path, out, nil, map[string]int{"bb": 420000}); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(path); !strings.Contains(string(raw), `"timeout": 420000`) {
		t.Fatalf("server timeout not written:\n%s", raw)
	}
}

// TestHyphenatedServerMountsLikeOMP: a server configured as "browser-use" has
// its tools mounted by omp as mcp__browser_use_<tool>. The --tools list, the
// catalog check and the server lookup must all use that name, or omp refuses the
// run with "Unknown tools in --tools: mcp__browser-use_browser_navigate".
func TestHyphenatedServerMountsLikeOMP(t *testing.T) {
	t.Parallel()
	if got := ompTools([]string{"browser-use.browser_navigate"}); strings.Join(got, ",") != "mcp__browser_use_browser_navigate" {
		t.Fatalf("ompTools = %v", got)
	}
	cfg := &config.File{}
	cfg.Tools.Servers = []config.ToolServer{{Name: "browser-use", Capability: "computer_use"}}
	if got := toolServer(cfg, "mcp__browser_use_browser_navigate"); got != "browser-use" {
		t.Fatalf("toolServer = %q, want browser-use", got)
	}
	cat := &mcpproxy.Catalog{Init: json.RawMessage(`{}`), Tools: []json.RawMessage{json.RawMessage(`{"name":"browser_navigate"}`)}}
	cats := map[string]*mcpproxy.Catalog{"browser-use": cat}
	got, err := resolveCatalogTools(cfg, []string{"browser-use.browser_navigate"}, cats)
	if err != nil || strings.Join(got, ",") != "browser-use.browser_navigate" {
		t.Fatalf("a listed tool on a hyphenated server must pass, got %v, %v", got, err)
	}
	got, err = resolveCatalogTools(cfg, []string{"browser-use"}, cats)
	if err != nil || strings.Join(got, ",") != "mcp__browser_use_browser_navigate" {
		t.Fatalf("bare expansion = %v, %v", got, err)
	}
}

// TestComputerUseRunIsNotSandboxed: Chrome's own sandbox cannot start inside
// sandbox-exec, so a local computer-use run with [sandbox] mode = "macos" runs
// without the sandbox and its record says why, or is refused when the sandbox
// is required.
func TestComputerUseRunIsNotSandboxed(t *testing.T) {
	realSandboxExec(t)
	root, cfg := setupBrowseSkill(t)
	cfg.ComputerUse = config.ComputerUse{
		Enabled:      true,
		ProfileDir:   filepath.Join(root, ".profile"),
		AllowDomains: []string{"example.com"},
	}
	cfg.Sandbox.Mode = sandbox.ModeMacOS
	run := func() (*ledger.Record, *fakeOMP, error) {
		fake := &fakeOMP{writeOK: filepath.Join(root, "output", "browse", "out.md"), text: "DONE"}
		rec, err := Run(context.Background(), cfg, Options{Skill: "browse", NoGit: true, NoScore: true, NoNotify: true}, Deps{
			OMP: fake, Git: noopGit{}, Notify: skipNotify{},
			Now: func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
		})
		return rec, fake, err
	}
	rec, fake, err := run()
	if err != nil || fake.calls == 0 || fake.last.SandboxProfile != "" || !strings.HasPrefix(rec.Sandbox, "unsupported: ") {
		t.Fatalf("a local computer-use run goes unsandboxed: err=%v calls=%d profile=%q record=%q", err, fake.calls, fake.last.SandboxProfile, rec.Sandbox)
	}
	if runtime.GOOS == "darwin" && !strings.Contains(rec.Sandbox, "Chrome") {
		t.Fatalf("the record should say why: %q", rec.Sandbox)
	}
	cfg.Sandbox.Required = true
	if rec, fake, err = run(); err == nil || fake.calls != 0 || !strings.Contains(rec.Error, "sandbox is required") {
		t.Fatalf("a required sandbox refuses the run: err=%v calls=%d", err, fake.calls)
	}
}

// TestWrapComputerUseServersKeyFile (CU-2, CU-3): each interceptor is handed
// its key file, the only way it learns the key that checks confirm answers and
// seals the spool.
func TestWrapComputerUseServersKeyFile(t *testing.T) {
	t.Parallel()
	cfg := &config.File{WorkspaceDir: "/ws"}
	cfg.Tools.Servers = []config.ToolServer{{Name: "bb", Command: "mcp-bb", Capability: "computer_use"}}
	out := wrapComputerUseServers(cfg.Tools.Servers, []string{"mcp__bb_start"}, cfg, cuWrap{KeyFiles: map[string]string{"bb": "/tmp/k/key-6262"}})
	if got := strings.Join(out[0].Args, " "); !strings.Contains(got, "--key-file /tmp/k/key-6262") {
		t.Fatalf("key file flag missing: %s", got)
	}
}

// TestProfileDirIsReadDenied (CU-1): every sandboxed run is denied the
// computer-use browser profile, whose cookies Chrome encrypts with a fixed mock
// keychain key.
func TestProfileDirIsReadDenied(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	for _, c := range []struct{ dir, want string }{
		{"~/cu-profile", filepath.Join(home, "cu-profile")},
		{"/abs/profile", "/abs/profile"},
		{"rel/profile", filepath.Join("/ws", "rel/profile")},
	} {
		cfg := &config.File{WorkspaceDir: "/ws"}
		cfg.ComputerUse.ProfileDir = c.dir
		o := withProfileDeny(sandboxOptions(home, "/ws", nil), cfg, home)
		if !slices.Contains(o.ReadDeny, c.want) {
			t.Errorf("%s: ReadDeny lacks %s: %v", c.dir, c.want, o.ReadDeny)
		}
	}
}
