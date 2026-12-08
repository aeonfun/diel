package doctor

import (
	"path/filepath"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/sandbox"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// pinSandboxExec makes sandbox-exec count as present (or missing) for one
// test, so a darwin finding does not depend on the machine running it.
func pinSandboxExec(t *testing.T, ok bool) {
	t.Helper()
	was := sandbox.ExecAvailable
	t.Cleanup(func() { sandbox.ExecAvailable = was })
	sandbox.ExecAvailable = func() bool { return ok }
}

// pinNested makes the shell count as already inside sandbox-exec (or not) for
// one test, so a finding does not depend on how the test was launched.
func pinNested(t *testing.T, nested bool) {
	t.Helper()
	was := sandbox.Nested
	t.Cleanup(func() { sandbox.Nested = was })
	sandbox.Nested = func() bool { return nested }
}

// doctor names the sandbox state each local skill gets and why: on by the
// outbound-off default, set on or off by config, off because outbound is on,
// and the open deliberate-access gap where the sandbox cannot apply.
func TestSandboxStateFindings(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	pinNested(t, false)
	ws := t.TempDir()
	digest := &skill.Skill{Name: "digest", Enabled: true, Runtime: "any", Dir: filepath.Join(ws, "skills", "digest")}
	remote := &skill.Skill{Name: "scan", Enabled: true, Runtime: "actions", Dir: filepath.Join(ws, "skills", "scan")}
	list := []*skill.Skill{digest, remote}

	pinSandboxExec(t, true)
	cfg := &config.File{WorkspaceDir: ws}
	f := sandboxStateFindings(cfg, list, "darwin")
	if !has(f, "ok", "macOS sandbox on by default for digest: [security] outbound is not on") || !has(f, "ok", `Opt out with [sandbox] mode = "off"`) || has(f, "ok", "scan") || hasLevel(f, "warn") {
		t.Fatalf("outbound off, mode unset, sandbox-exec present: on by default, Actions skill not named:\n%s", msgs(f))
	}

	cfg.Sandbox.Mode = "off"
	if f := sandboxStateFindings(cfg, list, "darwin"); !has(f, "ok", `macOS sandbox off for digest: set to "off"`) || !has(f, "ok", "gh auth token") {
		t.Fatalf("explicit off wins and names the open gap:\n%s", msgs(f))
	}
	cfg.Sandbox.Mode = "macos"
	if f := sandboxStateFindings(cfg, list, "darwin"); !has(f, "ok", "macOS sandbox on for digest: set by [sandbox] mode") {
		t.Fatalf("explicit macos:\n%s", msgs(f))
	}
	cfg.Sandbox.Mode = ""
	cfg.Skills = map[string]config.SkillConfig{"digest": {Sandbox: "off"}}
	if f := sandboxStateFindings(cfg, list, "darwin"); !has(f, "ok", "macOS sandbox off for digest") {
		t.Fatalf("a skill's own off wins over the default:\n%s", msgs(f))
	}
	cfg.Skills = nil

	cfg.Security.Outbound = "on"
	if f := sandboxStateFindings(cfg, list, "darwin"); !has(f, "ok", `outbound = "on" keeps it opt-in`) || hasLevel(f, "warn") {
		t.Fatalf("outbound on keeps the old default (off):\n%s", msgs(f))
	}
	if f := sandboxStateFindings(cfg, list, "linux"); len(f) != 0 {
		t.Fatalf("outbound on off macOS: nothing new to say:\n%s", msgs(f))
	}
	cfg.Security.Outbound = "approve"
	if f := sandboxStateFindings(cfg, list, "darwin"); !has(f, "ok", "on by default for digest") {
		t.Fatalf("approve keeps runs as off, so the default applies:\n%s", msgs(f))
	}
	cfg.Security.Outbound = ""

	// A skill with no tool that runs code (the default heartbeat) cannot reach
	// a login on purpose, so off macOS it gets a note, not a warning.
	if f := sandboxStateFindings(cfg, list, "linux"); !has(f, "ok", "digest run here without a sandbox (Aeon Next has no local sandbox on linux yet") || hasLevel(f, "warn") {
		t.Fatalf("a skill without a shell tool is not warned about:\n%s", msgs(f))
	}
	digest.Tools = []string{"read", "bash"}
	f = sandboxStateFindings(cfg, list, "linux")
	if !has(f, "warn", "digest run here without a sandbox: Aeon Next has no local sandbox on linux yet") || !has(f, "warn", "secret-tool lookup") || !has(f, "warn", "a container, a VM") {
		t.Fatalf("off macOS the deliberate-access gap is open:\n%s", msgs(f))
	}
	if has(f, "warn", "osxkeychain") || has(f, "warn", "on a Mac") {
		t.Fatalf("a Linux warning names macOS tools:\n%s", msgs(f))
	}
	pinSandboxExec(t, false)
	if f := sandboxStateFindings(cfg, list, "darwin"); !has(f, "warn", sandbox.ExecPath+" is missing") {
		t.Fatalf("macOS without sandbox-exec: the gap is open:\n%s", msgs(f))
	}

	t.Setenv("GITHUB_ACTIONS", "true")
	if f := sandboxStateFindings(cfg, list, "linux"); len(f) != 0 {
		t.Fatalf("on an Actions runner no skill runs on a laptop:\n%s", msgs(f))
	}
}

// A shell already inside sandbox-exec cannot nest the sandbox a run would add,
// so doctor names the sandboxed skills that will run without it from there.
func TestSandboxStateNestedShell(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	pinSandboxExec(t, true)
	ws := t.TempDir()
	digest := &skill.Skill{Name: "digest", Enabled: true, Runtime: "any", Dir: filepath.Join(ws, "skills", "digest")}
	cfg := &config.File{WorkspaceDir: ws}

	pinNested(t, true)
	if f := sandboxStateFindings(cfg, []*skill.Skill{digest}, "darwin"); !has(f, "warn", "already inside a sandbox-exec profile") || !has(f, "warn", "digest run without their own sandbox") {
		t.Fatalf("a nested shell must name the sandboxed skills:\n%s", msgs(f))
	}
	if f := sandboxStateFindings(cfg, []*skill.Skill{digest}, "linux"); has(f, "warn", "sandbox-exec profile") {
		t.Fatalf("a nested note is macOS only:\n%s", msgs(f))
	}
	cfg.Sandbox.Mode = "off"
	if f := sandboxStateFindings(cfg, []*skill.Skill{digest}, "darwin"); has(f, "warn", "sandbox-exec profile") {
		t.Fatalf("a skill with the sandbox off is not run without one by nesting:\n%s", msgs(f))
	}
	pinNested(t, false)
	cfg.Sandbox.Mode = ""
	if f := sandboxStateFindings(cfg, []*skill.Skill{digest}, "darwin"); has(f, "warn", "sandbox-exec profile") {
		t.Fatalf("a shell outside a sandbox gets no note:\n%s", msgs(f))
	}
}
