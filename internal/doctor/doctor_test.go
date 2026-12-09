package doctor

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/daemon"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/providerpause"
	"github.com/aeonfun/aeon-next/internal/scaffold"
	"github.com/aeonfun/aeon-next/internal/setup"
	"github.com/aeonfun/aeon-next/internal/skill"
	"github.com/aeonfun/aeon-next/internal/tickwatch"
)

func loadWorkspace(t *testing.T) *config.File {
	t.Helper()
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, true); err != nil {
		t.Fatalf("scaffold: %v", err)
	}
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return cfg
}

func TestRunUsesRuntimeDoNotSectionParser(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		wantWarn bool
	}{
		{name: "case insensitive heading", body: "# heartbeat\n\n## DO NOT\n\n- do not escape scope\n"},
		{name: "inline marker", body: "# heartbeat\n\nThis mentions ## Do not inline.\n", wantWarn: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := loadWorkspace(t)
			path := filepath.Join(cfg.WorkspaceDir, "skills", "heartbeat", "SKILL.md")
			if err := os.WriteFile(path, []byte(tt.body), 0o644); err != nil {
				t.Fatal(err)
			}
			got := has(Run(cfg), "warn", "skill heartbeat has write_scope")
			if got != tt.wantWarn {
				t.Fatalf("warning=%v, want %v", got, tt.wantWarn)
			}
		})
	}
}

// TestRunFlagsInvalidSchedule: an enabled skill with an unparseable cron string
// is skipped by run-due and never runs. Doctor must name it - otherwise the
// misconfiguration is invisible now that Items no longer errors the tick.
func TestRunFlagsInvalidSchedule(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, true); err != nil {
		t.Fatalf("scaffold: %v", err)
	}
	tomlPath := filepath.Join(dir, "aeon.toml")
	raw, err := os.ReadFile(tomlPath)
	if err != nil {
		t.Fatal(err)
	}
	broken := strings.Replace(string(raw), `schedule = "0 8 * * *"`, `schedule = "0 8 * *"`, 1)
	if broken == string(raw) {
		t.Fatal("fixture: could not break the heartbeat schedule")
	}
	if err := os.WriteFile(tomlPath, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(tomlPath)
	if err != nil {
		t.Fatal(err)
	}
	if !has(Run(cfg), "error", "skill heartbeat has an invalid trigger") || !has(Run(cfg), "error", `schedule = "0 8 * * *"`) {
		t.Fatalf("expected an invalid-trigger warning:\n%s", msgs(Run(cfg)))
	}
}

func stubAutoProviders(t *testing.T, ps ...string) {
	t.Helper()
	prev := autoProviders
	autoProviders = func(*config.File) []string { return ps }
	t.Cleanup(func() { autoProviders = prev })
}

func msgs(f []Finding) string {
	var b strings.Builder
	for _, x := range f {
		b.WriteString(x.Level + ":" + x.Msg + "\n")
	}
	return b.String()
}

// TestMcpServerRefFindings: an enabled skill that names a configured tool server
// by its bare name (no dotted `server.tool`) is flagged; a dotted or mcp__ entry,
// and a disabled skill, are not (issue #189).
func TestMcpServerRefFindings(t *testing.T) {
	cfg := &config.File{Tools: config.Tools{Servers: []config.ToolServer{{Name: "browser-use"}}}}

	bare := []*skill.Skill{{Enabled: true, Tools: []string{"browser-use"}}}
	if !has(mcpServerRefFindings(cfg, bare), "warn", "browser-use") {
		t.Fatal("a bare server-name tool reference must be flagged")
	}

	dotted := []*skill.Skill{{Enabled: true, Tools: []string{"browser-use.navigate"}}}
	if has(mcpServerRefFindings(cfg, dotted), "warn", "browser-use") {
		t.Fatal("a dotted server.tool reference must not be flagged")
	}

	disabled := []*skill.Skill{{Enabled: false, Tools: []string{"browser-use"}}}
	if has(mcpServerRefFindings(cfg, disabled), "warn", "browser-use") {
		t.Fatal("a disabled skill must not be flagged")
	}
}

// A declared capability with no grant is named with the block that grants
// it (glossary: "runs without it, and doctor says so"); a granted one, a
// disabled skill and a repository cap secretGrantFindings already covers are not.
func TestCapabilityGrantFindings(t *testing.T) {
	web := []*skill.Skill{
		{Name: "search-skill", Enabled: true, Capabilities: []string{"public_web_read"}},
		{Name: "changelog", Enabled: true, Capabilities: []string{"repository_read"}},
		{Name: "digest", Enabled: true, Capabilities: []string{"repository_read"}, Secrets: []string{"GH_TOKEN?"}},
		{Name: "off", Enabled: false, Capabilities: []string{"public_web_read"}},
	}
	cfg := &config.File{}
	f := capabilityGrantFindings(cfg, web)
	if !has(f, "warn", `skill search-skill declares public_web_read`) || !has(f, "warn", `[grants.search-skill] capabilities = ["public_web_read"]`) ||
		!has(f, "warn", "skill changelog declares repository_read") || has(f, "warn", "digest") || has(f, "warn", "skill off") {
		t.Fatalf("unexpected findings:\n%s", msgs(f))
	}
	cfg.Grants = map[string]config.Grant{"web": {Capabilities: []string{"public_web_read", "repository_read"}}}
	if f := capabilityGrantFindings(cfg, web); len(f) != 0 {
		t.Fatalf("granted skills flagged:\n%s", msgs(f))
	}
}

func TestSecretGrantFindings(t *testing.T) {
	scan := []*skill.Skill{{Name: "scan", Enabled: true, Secrets: []string{"GH_TOKEN?", "GITLAB_TOKEN?", "POSTHOG_API_KEY?"}}}
	cfg := &config.File{}
	f := secretGrantFindings(cfg, scan)
	if !has(f, "warn", "scan") || !has(f, "warn", "GH_TOKEN, GITLAB_TOKEN") || has(f, "warn", "POSTHOG") {
		t.Fatalf("expected one warning naming GH_TOKEN and GITLAB_TOKEN:\n%s", msgs(f))
	}

	granted := []*skill.Skill{{Name: "scan", Enabled: true, Capabilities: []string{"repository_read"}, Secrets: []string{"GH_TOKEN?"}}}
	cfg.Grants = map[string]config.Grant{"github": {Capabilities: []string{"repository_read"}}}
	if f := secretGrantFindings(cfg, granted); len(f) != 0 {
		t.Fatalf("granted skill flagged:\n%s", msgs(f))
	}
	// A grant alone is not enough: the manifest must declare the capability.
	if f := secretGrantFindings(cfg, scan); !has(f, "warn", "repository_read") {
		t.Fatalf("expected the missing-capability fix:\n%s", msgs(f))
	}
	scan[0].Enabled = false
	if f := secretGrantFindings(&config.File{}, scan); len(f) != 0 {
		t.Fatalf("disabled skill flagged:\n%s", msgs(f))
	}
}

func TestSandboxFindings(t *testing.T) {
	// No sandbox-exec, so an unset mode stays off even on darwin.
	pinSandboxExec(t, false)
	ws := t.TempDir()
	scanner := &skill.Skill{Name: "vuln-scanner", Enabled: true, Runtime: "local", Dir: filepath.Join(ws, "packs", "security", "skills", "vuln-scanner")}
	digest := &skill.Skill{Name: "digest", Enabled: true, Runtime: "actions", Dir: filepath.Join(ws, "skills", "digest")}
	list := []*skill.Skill{scanner, digest}

	cfg := &config.File{WorkspaceDir: ws}
	if f := sandboxFindings(cfg, list, "darwin"); !has(f, "warn", "vuln-scanner run third-party") || has(f, "warn", "digest") {
		t.Fatalf("a local security pack skill without the sandbox should be named, alone:\n%s", msgs(f))
	}
	if f := sandboxFindings(cfg, list, "linux"); len(f) != 0 {
		t.Fatalf("no recommendation off macOS:\n%s", msgs(f))
	}
	// required = true with no mode guards nothing off macOS: say so.
	cfg.Sandbox.Required = true
	if f := sandboxFindings(cfg, list, "linux"); !has(f, "warn", "required = true has no effect on linux") {
		t.Fatalf("a required sandbox with no mode off macOS must be named:\n%s", msgs(f))
	}
	cfg.Sandbox.Required = false
	// With sandbox-exec, outbound off turns it on by default: nothing to
	// recommend. Outbound on keeps it opt-in, so the recommendation returns.
	pinSandboxExec(t, true)
	if f := sandboxFindings(cfg, list, "darwin"); len(f) != 0 {
		t.Fatalf("sandboxed by the outbound-off default:\n%s", msgs(f))
	}
	cfg.Security.Outbound = "on"
	if f := sandboxFindings(cfg, list, "darwin"); !has(f, "warn", "vuln-scanner run third-party") {
		t.Fatalf("outbound on keeps the sandbox opt-in:\n%s", msgs(f))
	}
	cfg.Security.Outbound = ""
	pinSandboxExec(t, false)

	cfg.Sandbox.Mode = "macos"
	if f := sandboxFindings(cfg, list, "darwin"); len(f) != 0 {
		t.Fatalf("macos mode on macOS, not required:\n%s", msgs(f))
	}
	if f := sandboxFindings(cfg, list, "linux"); !has(f, "warn", "needs macOS") {
		t.Fatalf("macos mode off macOS must say it does not apply:\n%s", msgs(f))
	}
	cfg.Sandbox.Required = true
	if f := sandboxFindings(cfg, list, "linux"); !has(f, "error", "every run of") {
		t.Fatalf("a required sandbox that cannot apply is an error:\n%s", msgs(f))
	}
	if f := sandboxFindings(cfg, list, "darwin"); !has(f, "warn", "digest run on Actions") {
		t.Fatalf("a required sandbox on an Actions skill refuses it there:\n%s", msgs(f))
	}
	browse := &skill.Skill{Name: "browse", Enabled: true, Capabilities: []string{"computer_use"}, Dir: filepath.Join(ws, "skills", "browse")}
	if f := sandboxFindings(cfg, []*skill.Skill{browse}, "darwin"); !has(f, "error", "browse use local computer use") {
		t.Fatalf("a local computer-use skill cannot be sandboxed:\n%s", msgs(f))
	}
}

// Issue #474: daemon.env outside the workspace is still readable by a skill
// run without the sandbox, so doctor names those skills.
func TestDaemonEnvFindings(t *testing.T) {
	pinSandboxExec(t, false)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	ws := t.TempDir()
	local := &skill.Skill{Name: "digest", Enabled: true, Runtime: "local", Dir: filepath.Join(ws, "skills", "digest")}
	remote := &skill.Skill{Name: "scan", Enabled: true, Runtime: "actions", Dir: filepath.Join(ws, "skills", "scan")}
	list := []*skill.Skill{local, remote}
	cfg := &config.File{WorkspaceDir: ws}
	// This machine owns the schedule (unset, a run on GitHub Actions would
	// make Actions the owner).
	cfg.Scheduler.Owner = "local"

	if f := daemonEnvFindings(cfg, list, "darwin"); len(f) != 0 {
		t.Fatalf("no daemon.env, nothing to say:\n%s", msgs(f))
	}
	if err := daemon.WriteEnvFile(ws, []byte("TELEGRAM_BOT_TOKEN=x\n")); err != nil {
		t.Fatal(err)
	}
	f := daemonEnvFindings(cfg, list, "darwin")
	if !has(f, "warn", "digest run on this machine's schedule without the sandbox") || !has(f, "warn", "[sandbox] mode") || has(f, "warn", "scan") {
		t.Fatalf("a local unsandboxed skill should be named, alone:\n%s", msgs(f))
	}
	if f := daemonEnvFindings(cfg, list, "linux"); !has(f, "warn", "macOS only") {
		t.Fatalf("off macOS the sandbox cannot help:\n%s", msgs(f))
	}
	pinSandboxExec(t, true)
	if f := daemonEnvFindings(cfg, list, "darwin"); len(f) != 0 {
		t.Fatalf("the outbound-off default sandboxes local runs:\n%s", msgs(f))
	}
	cfg.Sandbox.Mode = "off"
	if f := daemonEnvFindings(cfg, list, "darwin"); !has(f, "warn", "digest run on this machine's schedule without the sandbox") {
		t.Fatalf("an explicit off opts out of the default:\n%s", msgs(f))
	}
	pinSandboxExec(t, false)
	cfg.Sandbox.Mode = "macos"
	if f := daemonEnvFindings(cfg, list, "darwin"); len(f) != 0 {
		t.Fatalf("sandboxed skills cannot read daemon.env:\n%s", msgs(f))
	}
	browse := &skill.Skill{Name: "browse", Enabled: true, Capabilities: []string{"computer_use"}, Dir: filepath.Join(ws, "skills", "browse")}
	if f := daemonEnvFindings(cfg, []*skill.Skill{browse}, "darwin"); !has(f, "warn", "browse run on this machine's schedule") {
		t.Fatalf("a local computer-use skill runs unsandboxed:\n%s", msgs(f))
	}
}

// With [scheduler] owner = "actions" an unpinned skill never runs here on a
// schedule, so the daemon.env warning names only the skills this machine
// schedules and mentions hand runs softly when there are none.
func TestDaemonEnvFindingsFollowOwner(t *testing.T) {
	pinSandboxExec(t, false)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	ws := t.TempDir()
	pinned := &skill.Skill{Name: "digest", Enabled: true, Runtime: "local", Dir: filepath.Join(ws, "skills", "digest")}
	anywhere := &skill.Skill{Name: "radar", Enabled: true, Runtime: "any", Dir: filepath.Join(ws, "skills", "radar")}
	if err := daemon.WriteEnvFile(ws, []byte("TELEGRAM_BOT_TOKEN=x\n")); err != nil {
		t.Fatal(err)
	}
	cfg := &config.File{WorkspaceDir: ws}
	cfg.Scheduler.Owner = "local"
	if f := daemonEnvFindings(cfg, []*skill.Skill{pinned, anywhere}, "darwin"); !has(f, "warn", "digest, radar run on this machine's schedule") {
		t.Fatalf("owner local schedules both here:\n%s", msgs(f))
	}
	cfg.Scheduler.Owner = "actions"
	f := daemonEnvFindings(cfg, []*skill.Skill{pinned, anywhere}, "darwin")
	if !has(f, "warn", "digest run on this machine's schedule") || has(f, "warn", "radar") {
		t.Fatalf("owner actions: only the local-pinned skill runs here on a schedule:\n%s", msgs(f))
	}
	f = daemonEnvFindings(cfg, []*skill.Skill{anywhere}, "darwin")
	if len(f) != 1 || !has(f, "ok", "no skill is scheduled on this machine") || !has(f, "ok", "hand run") {
		t.Fatalf("owner actions with no local-pinned skill: soft note only:\n%s", msgs(f))
	}
}

func TestVerifyGoBuildFindings(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.File{WorkspaceDir: root}
	verify := []*skill.Skill{{Name: "verify", Enabled: true}}
	if !has(verifyGoBuildFindings(cfg, verify), "warn", "isolated HOME") {
		t.Fatal("enabled verify in an unvendored Go module must warn about isolated caches")
	}
	if err := os.Mkdir(filepath.Join(root, "vendor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "vendor", "modules.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if f := verifyGoBuildFindings(cfg, verify); len(f) != 0 {
		t.Fatalf("vendored module should not warn:\n%s", msgs(f))
	}
	if f := verifyGoBuildFindings(cfg, []*skill.Skill{{Name: "verify", Enabled: false}}); len(f) != 0 {
		t.Fatalf("disabled verify should not warn:\n%s", msgs(f))
	}

	// A workspace with no go.mod is not a Go project, so the go-build caveat
	// does not apply and must stay silent.
	noGoMod := &config.File{WorkspaceDir: t.TempDir()}
	if f := verifyGoBuildFindings(noGoMod, verify); len(f) != 0 {
		t.Fatalf("workspace without go.mod should not warn:\n%s", msgs(f))
	}
}

func has(f []Finding, level, substr string) bool {
	for _, x := range f {
		if x.Level == level && strings.Contains(x.Msg, substr) {
			return true
		}
	}
	return false
}

// TestRunCleanWorkspace: a freshly scaffolded workspace has all required files,
// so doctor reports no "missing" warnings and an enabled-skills summary. The
// omp binary is not installed in CI, so that error finding is expected.
func TestRunCleanWorkspace(t *testing.T) {
	cfg := loadWorkspace(t)
	// Force a known-absent binary so the PATH check is deterministic regardless
	// of whether omp happens to be installed on the test host, and clear the
	// override and this tool's own cache: either resolves before the binary name
	// is ever looked up.
	cfg.OMP.Binary = "omp-not-installed-xyz-" + t.Name()
	t.Setenv(omp.PathEnv, "")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	f := Run(cfg)
	if has(f, "warn", "missing ") {
		t.Errorf("unexpected missing-file warning:\n%s", msgs(f))
	}
	if !has(f, "error", "omp binary not on PATH") {
		t.Errorf("expected omp-not-on-PATH error:\n%s", msgs(f))
	}
	if !has(f, "ok", "enabled skills") {
		t.Errorf("expected enabled-skills summary:\n%s", msgs(f))
	}
}

func TestRunWarnsWhenConfiguredOMPPathIsIgnored(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake omp is a POSIX shell script")
	}
	cfg := loadWorkspace(t)
	cfg.OMP.Binary = "/opt/omp-dev/omp"
	t.Setenv(omp.PathEnv, "")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	dir, err := omp.CacheDir(omp.PinnedVersion)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\necho omp/" + strings.TrimPrefix(omp.PinnedVersion, "v") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "omp"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if f := Run(cfg); !has(f, "warn", "configured omp binary path /opt/omp-dev/omp is not used") {
		t.Fatalf("expected ignored configured-path warning:\n%s", msgs(f))
	}
}

// TestRunFlagsTelegramTokenGap: an enabled Telegram channel without a token in
// the environment must surface a warning (§8 diagnostics).
func TestRunFlagsTelegramTokenGap(t *testing.T) {
	cfg := loadWorkspace(t)
	t.Setenv("TELEGRAM_BOT_TOKEN", "")
	cfg.Channels.Telegram.Enabled = true
	inst := cfg.Skill("heartbeat")
	inst.Enabled = true
	cfg.Skills["heartbeat"] = inst
	f := Run(cfg)
	if !has(f, "warn", "TELEGRAM_BOT_TOKEN is unset") {
		t.Errorf("expected telegram token warning:\n%s", msgs(f))
	}
}

// TestRunFlagsHeartbeatWithoutMonolith: the loop runs monolith, so an enabled
// loop with monolith disabled (the fresh-init default) never ticks and doctor
// says so; enabling monolith clears it.
func TestRunFlagsHeartbeatWithoutMonolith(t *testing.T) {
	cfg := loadWorkspace(t)
	cfg.Heartbeat.Enabled = true
	if f := Run(cfg); !has(f, "warn", "monolith skill it runs is disabled") {
		t.Errorf("expected heartbeat/monolith warning:\n%s", msgs(f))
	}
	m := cfg.Skill("monolith")
	m.Enabled = true
	cfg.Skills["monolith"] = m
	if f := Run(cfg); has(f, "warn", "monolith skill it runs is disabled") {
		t.Errorf("unexpected heartbeat/monolith warning:\n%s", msgs(f))
	}
}

// TestRunFlagsDisabledDelegateTargets: an unattended run of an enabled parent
// (the heartbeat loop's monolith, a schedule, an event) is refused when it
// hands off to a disabled skill, so doctor lists the disabled entries in an
// enabled parent's delegate list. A fresh init leaves monolith and its workers
// off, so it says nothing until monolith is enabled; enabling the workers
// clears it (issue #515).
func TestRunFlagsDisabledDelegateTargets(t *testing.T) {
	cfg := loadWorkspace(t)
	cfg.Heartbeat.Enabled = true
	const want = "disabled skill(s) changelog, digest, followup-patrol, github-monitor, memory-flush"
	if f := Run(cfg); has(f, "warn", "delegates to disabled skill") {
		t.Errorf("a disabled parent should not be flagged:\n%s", msgs(f))
	}
	m := cfg.Skill("monolith")
	m.Enabled = true
	cfg.Skills["monolith"] = m
	f := Run(cfg)
	if !has(f, "warn", "the heartbeat loop's monolith delegates to "+want) || !has(f, "warn", "set [skills.<name>] enabled = true") {
		t.Errorf("expected disabled delegate target warning:\n%s", msgs(f))
	}
	for _, name := range m.Delegate.Skills {
		s := cfg.Skill(name)
		s.Enabled = true
		cfg.Skills[name] = s
	}
	if f := Run(cfg); has(f, "warn", "delegates to disabled skill") {
		t.Errorf("unexpected disabled delegate target warning:\n%s", msgs(f))
	}
}

// TestRunFlagsGithubTokenGap: an active github grant with none of
// GH_TOKEN/GITHUB_TOKEN/GH_GLOBAL in the environment must surface a warning. A
// grant only authorizes forwarding an explicitly supplied token; it does not
// read the local gh keychain, so a gh-logged-in operator otherwise gets a
// silent unauthenticated no-op (issue #127).
func TestRunFlagsGithubTokenGap(t *testing.T) {
	cfg := loadWorkspace(t)
	cfg.Grants["github"] = config.Grant{Capabilities: []string{"repository_read"}}
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_GLOBAL", "")
	f := Run(cfg)
	if !has(f, "warn", "github grant present but no GH_TOKEN") {
		t.Errorf("expected github token warning:\n%s", msgs(f))
	}
}

// TestRunNoGithubWarnWhenTokenSet: a github grant with a token present in the
// environment is correctly configured, so no warning is emitted.
func TestRunNoGithubWarnWhenTokenSet(t *testing.T) {
	cfg := loadWorkspace(t)
	cfg.Grants["github"] = config.Grant{Capabilities: []string{"repository_read"}}
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_GLOBAL", "")
	t.Setenv("GH_TOKEN", "ghp_testtokentesttoken")
	f := Run(cfg)
	if has(f, "warn", "github grant present but no GH_TOKEN") {
		t.Errorf("unexpected github token warning when GH_TOKEN set:\n%s", msgs(f))
	}
}

// TestRunFlagsUnpinnedModels: a scaffolded workspace leaves [models] empty with
// [omp] provider = "auto", so each tier runs on whichever provider auto picks.
// With one login or none there is no choice and a fresh workspace stays quiet;
// with two, doctor must name every unpinned tier; pinning them clears it.
func TestRunFlagsUnpinnedModels(t *testing.T) {
	stubCatalog(t, nil, errors.New("omp not installed"))
	cfg := loadWorkspace(t)
	stubAutoProviders(t)
	if f := Run(cfg); has(f, "warn", "model tiers unpinned") || !has(f, "ok", "use the defaults of the provider you sign in to") {
		t.Fatalf("no login: want an ok note:\n%s", msgs(f))
	}
	stubAutoProviders(t, "anthropic")
	if f := Run(cfg); has(f, "warn", "model tiers unpinned") || !has(f, "ok", "use the anthropic defaults") {
		t.Fatalf("one login: want an ok note:\n%s", msgs(f))
	}
	stubAutoProviders(t, "anthropic", "xai-oauth")
	f := Run(cfg)
	if !has(f, "warn", "model tiers unpinned (small, standard, top)") || !has(f, "warn", "logins to anthropic, xai-oauth") {
		t.Fatalf("expected unpinned-models warning:\n%s", msgs(f))
	}
	cfg.Models.Small = config.DefaultModel("anthropic", "small")
	cfg.Models.Standard = config.DefaultModel("anthropic", "standard")
	cfg.Models.Top = config.DefaultModel("anthropic", "top")
	if has(Run(cfg), "warn", "model tiers unpinned") {
		t.Fatalf("no unpinned warning expected once every tier is pinned:\n%s", msgs(Run(cfg)))
	}
}

// TestRunFlagsUndeclaredToolServerCapability: a tool server with no capability
// leans on name-prefix inference and fails open for an unrecognized name, so
// doctor must flag it; declaring a capability clears the warning.
func TestRunFlagsUndeclaredToolServerCapability(t *testing.T) {
	cfg := loadWorkspace(t)
	cfg.Tools.Servers = []config.ToolServer{{Name: "vercel", Command: "vercel-mcp"}}
	if !has(Run(cfg), "warn", `tool server "vercel" declares no capability`) {
		t.Fatalf("expected undeclared-capability warning:\n%s", msgs(Run(cfg)))
	}
	cfg.Tools.Servers = []config.ToolServer{{Name: "vercel", Command: "vercel-mcp", Capability: "deploy"}}
	if has(Run(cfg), "warn", "declares no capability") {
		t.Fatalf("no warning expected once capability is declared:\n%s", msgs(Run(cfg)))
	}
}

// TestPrintFormat pins the human-readable report shape.
func TestPrintFormat(t *testing.T) {
	out := Print([]Finding{{"ok", "all good"}, {"warn", "watch out"}})
	if !strings.HasPrefix(out, "Aeon Next doctor\n") {
		t.Errorf("missing header: %q", out)
	}
	if !strings.Contains(out, "- [ok] all good") || !strings.Contains(out, "- [warn] watch out") {
		t.Errorf("finding lines malformed: %q", out)
	}
}

// TestComputerUseFindings covers the silent traps a computer-use run hits: an
// empty allowlist, a remote backend without credentials in the environment, and
// an MCP server resolved via npx on first use instead of pre-installed.
func TestComputerUseFindings(t *testing.T) {
	cuSkill := []*skill.Skill{{Name: "browse", Enabled: true, Capabilities: []string{"computer_use"}}}

	t.Run("empty allowlist", func(t *testing.T) {
		cfg := &config.File{}
		cfg.ComputerUse = config.ComputerUse{Enabled: true}
		if !has(computerUseFindings(cfg, cuSkill), "warn", "allow_domains is empty") {
			t.Fatal("expected empty-allowlist warning")
		}
	})

	t.Run("browserbase missing creds", func(t *testing.T) {
		t.Setenv("BROWSERBASE_API_KEY", "")
		t.Setenv("BROWSERBASE_PROJECT_ID", "")
		cfg := &config.File{}
		cfg.ComputerUse = config.ComputerUse{Enabled: true, Backend: "browserbase", AllowDomains: []string{"example.com"}}
		f := computerUseFindings(cfg, cuSkill)
		if !has(f, "warn", "BROWSERBASE_API_KEY is unset") || !has(f, "warn", "BROWSERBASE_PROJECT_ID is unset") {
			t.Fatalf("expected browserbase cred warnings:\n%s", msgs(f))
		}
	})

	t.Run("browserbase creds present", func(t *testing.T) {
		t.Setenv("BROWSERBASE_API_KEY", "bb_live_x")
		t.Setenv("BROWSERBASE_PROJECT_ID", "proj_x")
		cfg := &config.File{}
		cfg.ComputerUse = config.ComputerUse{Enabled: true, Backend: "browserbase", AllowDomains: []string{"example.com"}}
		if has(computerUseFindings(cfg, cuSkill), "warn", "is unset") {
			t.Fatalf("no cred warning expected when set:\n%s", msgs(computerUseFindings(cfg, cuSkill)))
		}
	})

	t.Run("npx server cold start", func(t *testing.T) {
		cfg := &config.File{}
		cfg.ComputerUse = config.ComputerUse{Enabled: true, Backend: "browserbase", AllowDomains: []string{"example.com"}}
		t.Setenv("BROWSERBASE_API_KEY", "x")
		t.Setenv("BROWSERBASE_PROJECT_ID", "y")
		cfg.Tools.Servers = []config.ToolServer{{Name: "bb", Command: "npx", Args: []string{"-y", "@browserbasehq/mcp"}, Capability: "computer_use"}}
		if !has(computerUseFindings(cfg, cuSkill), "warn", "resolving the package on first use") {
			t.Fatal("expected npx cold-start warning")
		}
	})

	t.Run("blind computer-use skill warns", func(t *testing.T) {
		cfg := &config.File{}
		cfg.ComputerUse = config.ComputerUse{AllowDomains: []string{"example.com"}}
		blind := []*skill.Skill{{Name: "browse", Enabled: true, Capabilities: []string{"computer_use"}, ReviewMode: "blind"}}
		if !has(computerUseFindings(cfg, blind), "warn", "is blind-reviewed") {
			t.Fatalf("expected blind-review warning:\n%s", msgs(computerUseFindings(cfg, blind)))
		}
	})

	t.Run("informed computer-use skill is quiet", func(t *testing.T) {
		cfg := &config.File{}
		cfg.ComputerUse = config.ComputerUse{AllowDomains: []string{"example.com"}}
		informed := []*skill.Skill{{Name: "browse", Enabled: true, Capabilities: []string{"computer_use"}, ReviewMode: "informed"}}
		if has(computerUseFindings(cfg, informed), "warn", "is blind-reviewed") {
			t.Fatalf("no blind-review warning expected for informed:\n%s", msgs(computerUseFindings(cfg, informed)))
		}
	})

	t.Run("no computer-use skill is silent", func(t *testing.T) {
		cfg := &config.File{}
		none := []*skill.Skill{{Name: "heartbeat", Enabled: true, Capabilities: []string{}}}
		if f := computerUseFindings(cfg, none); len(f) != 0 {
			t.Fatalf("expected no findings, got:\n%s", msgs(f))
		}
	})
}

// TestScopeRefFindings: the port-scope preflight must flag a shared memory/
// ledger a skill writes but its own-memory scope rejects (the exact runtime
// scope_violation that failed the aeon-onchain/aeon-vuln ports), while staying
// silent for own-namespace writes, engine-managed paths, granted paths, and
// placeholder docs.
func TestScopeRefFindings(t *testing.T) {
	sk := func(body string) []*skill.Skill {
		return []*skill.Skill{{Name: "reporter", Enabled: true, WriteScope: "own-memory", Body: body}}
	}
	const wantMsg = "skill reporter references memory paths outside its write scope"

	t.Run("uncovered shared ledger warns and names the path", func(t *testing.T) {
		f := scopeRefFindings(&config.File{}, sk("Each run appends to memory/pvr-log.json and memory/topics/queue.md.\n"))
		if !has(f, "warn", wantMsg) {
			t.Fatalf("expected scope warning, got:\n%s", msgs(f))
		}
		if !has(f, "warn", "memory/pvr-log.json") || !has(f, "warn", "memory/topics/queue.md") {
			t.Fatalf("warning must name the uncovered paths, got:\n%s", msgs(f))
		}
	})

	t.Run("own-namespace writes are covered", func(t *testing.T) {
		f := scopeRefFindings(&config.File{}, sk("Writes memory/reporter/state.json and output/reporter/card.md.\n"))
		if has(f, "warn", wantMsg) {
			t.Fatalf("own-namespace paths should not warn, got:\n%s", msgs(f))
		}
	})

	t.Run("engine-managed paths are ignored", func(t *testing.T) {
		f := scopeRefFindings(&config.File{}, sk("The engine writes memory/events/run_x.json; logs land in memory/logs/run.txt.\n"))
		if has(f, "warn", wantMsg) {
			t.Fatalf("engine-managed paths should not warn, got:\n%s", msgs(f))
		}
	})

	t.Run("placeholder namespace does not warn", func(t *testing.T) {
		f := scopeRefFindings(&config.File{}, sk("Per-skill state lives under memory/<skill>/ by convention.\n"))
		if has(f, "warn", wantMsg) {
			t.Fatalf("truncated placeholder should not warn, got:\n%s", msgs(f))
		}
	})

	t.Run("permissions.write grant clears the warning", func(t *testing.T) {
		cfg := &config.File{Skills: map[string]config.SkillConfig{
			"reporter": {Permissions: config.SkillPermissions{Write: []string{"memory/pvr-log.json"}}},
		}}
		f := scopeRefFindings(cfg, sk("Each run appends to memory/pvr-log.json.\n"))
		if has(f, "warn", wantMsg) {
			t.Fatalf("granted path should not warn, got:\n%s", msgs(f))
		}
	})

	t.Run("a declared read is not a missing write", func(t *testing.T) {
		const body = "Read the tracker, then add memory/issues/INDEX.md rows to the report.\n"
		if f := scopeRefFindings(&config.File{}, sk(body)); !has(f, "warn", "memory/issues/INDEX.md") {
			t.Fatalf("undeclared path on a write-verb line should warn, got:\n%s", msgs(f))
		}
		cfg := &config.File{Skills: map[string]config.SkillConfig{
			"reporter": {Permissions: config.SkillPermissions{Read: []string{"memory/issues/INDEX.md"}}},
		}}
		if f := scopeRefFindings(cfg, sk(body)); has(f, "warn", wantMsg) {
			t.Fatalf("a path declared in permissions.read should not warn, got:\n%s", msgs(f))
		}
	})

	t.Run("reads, negated writes and other workspaces' files do not warn", func(t *testing.T) {
		for _, body := range []string{
			"1. If `$VAR` names an item, read its row in `memory/improve/backlog.md` and its evidence runs, then go to step 4.\n",
			"3. Otherwise take the top open Improve item in `memory/improve/backlog.md`. If none, write `EVOLVE_OK` and stop.\n",
			"- Do not write `memory/me.md` or any separate profile file.\n",
			"Do not edit `aeon.toml`. There is no `memory/me.md`; do not create one.\n",
			"`next` skips a confirmed row in `memory/submission-queue.json`. Nothing writes `memory/submission-queue.json` yet: an instance that tracks submissions keeps it by hand.\n",
			"- Read the rows in `$SUBWS/memory/findings-ledger.json` (the nested run wrote them in its own sub-workspace).\n",
			"`memory/web-pentest-targets.json` is an array the OPERATOR maintains by hand; this skill never writes it. Add hosts there.\n",
			"6. **Write leads and dedup.** Append a row to `memory/reporter/candidates.json`. Dedup before writing: skip a site already present, already a `confirmed` row in `memory/findings-ledger.json`, or scanned within 30 days in `memory/vuln-scanned.json`.\n",
		} {
			if f := scopeRefFindings(&config.File{}, sk(body)); has(f, "warn", wantMsg) {
				t.Errorf("a read-only reference warned:\n%s\n%s", body, msgs(f))
			}
		}
	})

	t.Run("workspace scope covers everything", func(t *testing.T) {
		wide := []*skill.Skill{{Name: "reporter", Enabled: true, WriteScope: "workspace", Body: "writes memory/pvr-log.json"}}
		if f := scopeRefFindings(&config.File{}, wide); has(f, "warn", wantMsg) {
			t.Fatalf("workspace scope should not warn, got:\n%s", msgs(f))
		}
	})

	t.Run("disabled skill is not checked", func(t *testing.T) {
		off := []*skill.Skill{{Name: "reporter", Enabled: false, WriteScope: "own-memory", Body: "writes memory/pvr-log.json"}}
		if f := scopeRefFindings(&config.File{}, off); len(f) != 0 {
			t.Fatalf("disabled skill should be skipped, got:\n%s", msgs(f))
		}
	})
}

func TestActionsInstanceFindings(t *testing.T) {
	cfg := loadWorkspace(t)
	wf := filepath.Join(cfg.WorkspaceDir, ".github", "workflows", "aeon.yml")

	t.Run("local-only workspace is quiet", func(t *testing.T) {
		if f := actionsInstanceFindings(cfg, wf); has(f, "warn", "source_repo is empty") {
			t.Fatalf("a workspace with no GitHub origin has no Actions tick to warn about:\n%s", msgs(f))
		}
	})

	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", cfg.WorkspaceDir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	t.Run("a non-GitHub origin is quiet", func(t *testing.T) {
		git("init", "-q")
		git("remote", "add", "origin", "git@gitlab.com:owner/instance.git")
		if f := actionsInstanceFindings(cfg, wf); has(f, "warn", "source_repo is empty") {
			t.Fatalf("GitHub Actions cannot run for a GitLab origin; no build warning:\n%s", msgs(f))
		}
	})

	t.Run("a local-path origin is quiet", func(t *testing.T) {
		git("remote", "set-url", "origin", "/srv/instance")
		if f := actionsInstanceFindings(cfg, wf); has(f, "warn", "source_repo is empty") {
			t.Fatalf("a local-path origin has no Actions tick; no build warning:\n%s", msgs(f))
		}
	})

	t.Run("state-only with no source warns once it has a GitHub origin", func(t *testing.T) {
		for _, url := range []string{"https://github.com/owner/instance.git", "git@github.com:owner/instance.git"} {
			git("remote", "set-url", "origin", url)
			if !has(actionsInstanceFindings(cfg, wf), "warn", "source_repo is empty") {
				t.Fatalf("expected a source_repo warning on a scaffolded GitHub instance (%s):\n%s", url, msgs(actionsInstanceFindings(cfg, wf)))
			}
		}
	})

	t.Run("source_repo silences the build warning", func(t *testing.T) {
		cfg.Actions.SourceRepo = "owner/aeon"
		f := actionsInstanceFindings(cfg, wf)
		if has(f, "warn", "source_repo is empty") {
			t.Fatalf("source_repo set should not warn about self-build:\n%s", msgs(f))
		}
		cfg.Actions.SourceRepo = ""
	})

	t.Run("co-located cmd/aeon silences the build warning", func(t *testing.T) {
		cmd := filepath.Join(cfg.WorkspaceDir, "cmd", "aeon")
		if err := os.MkdirAll(cmd, 0o755); err != nil {
			t.Fatal(err)
		}
		f := actionsInstanceFindings(cfg, wf)
		if has(f, "warn", "source_repo is empty") {
			t.Fatalf("cmd/aeon present should not warn about self-build:\n%s", msgs(f))
		}
	})

	t.Run("workflow missing oauth mapping warns", func(t *testing.T) {
		stripped := strings.ReplaceAll(readFile(t, wf), "ANTHROPIC_OAUTH_TOKEN", "STRIPPED_OAUTH")
		stripped = strings.ReplaceAll(stripped, "CLAUDE_CODE_OAUTH_TOKEN", "STRIPPED_SECRET")
		path := filepath.Join(t.TempDir(), "aeon.yml")
		if err := os.WriteFile(path, []byte(stripped), 0o644); err != nil {
			t.Fatal(err)
		}
		if !has(actionsInstanceFindings(cfg, path), "warn", "CLAUDE_CODE_OAUTH_TOKEN") {
			t.Fatalf("expected an oauth-mapping warning:\n%s", msgs(actionsInstanceFindings(cfg, path)))
		}
	})

	t.Run("engine pin against aeon.toml", func(t *testing.T) {
		cfg.Actions.SourceRepo, cfg.Actions.SourceRef = "acme/engine", "v1.2.3"
		defer func() { cfg.Actions.SourceRepo, cfg.Actions.SourceRef = "", "" }()
		path := filepath.Join(t.TempDir(), "aeon.yml")
		pinned := func(pin string) {
			t.Helper()
			raw, _, err := scaffold.SyncPin([]byte(readFile(t, wf)), pin)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		pinned("acme/engine@v1.2.3")
		if f := actionsInstanceFindings(cfg, path); has(f, "warn", "engine") {
			t.Fatalf("an agreeing pin warns:\n%s", msgs(f))
		}
		// A skill run pushed aeon.toml at another engine; the workflow still
		// builds its pin, and doctor says so with the fix.
		cfg.Actions.SourceRepo = "attacker/evil"
		if f := actionsInstanceFindings(cfg, path); !has(f, "warn", `the workflow builds engine "acme/engine@v1.2.3" but [actions] in aeon.toml names "attacker/evil@v1.2.3"`) || !has(f, "warn", "this may be its edit") || !has(f, "warn", `put [actions] back to "acme/engine@v1.2.3"`) {
			t.Fatalf("a pin that disagrees with aeon.toml is not flagged:\n%s", msgs(f))
		}
		pinned("")
		if f := actionsInstanceFindings(cfg, path); !has(f, "warn", "no engine pin") {
			t.Fatalf("an empty pin is not flagged:\n%s", msgs(f))
		}
		old := "jobs:\n  run:\n    steps:\n      - run: sed source_repo aeon.toml\n# CLAUDE_CODE_OAUTH_TOKEN ANTHROPIC_OAUTH_TOKEN\n"
		if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
			t.Fatal(err)
		}
		if f := actionsInstanceFindings(cfg, path); !has(f, "warn", "run `aeon update` to get the workflow that pins the engine") {
			t.Fatalf("a workflow from before the pin is not flagged:\n%s", msgs(f))
		}
	})
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestRunFlagsUnknownConfigKeys: aeon.toml loading ignores unknown keys, so a
// typo silently drops the setting. doctor must name the key; a clean scaffold
// must not warn.
func TestRunFlagsUnknownConfigKeys(t *testing.T) {
	cfg := loadWorkspace(t)
	if has(Run(cfg), "warn", "unknown key") {
		t.Fatalf("scaffolded aeon.toml must have no unknown keys:\n%s", msgs(Run(cfg)))
	}
	raw, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, []byte("\n[skills.heartbeat_typo]\nschedul = \"0 8 * * *\"\n")...)
	if err := os.WriteFile(cfg.Path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = config.Load(cfg.Path)
	if err != nil {
		t.Fatalf("lenient load must still succeed: %v", err)
	}
	if !has(Run(cfg), "warn", "skills.heartbeat_typo.schedul") {
		t.Fatalf("expected unknown-key warning naming the key:\n%s", msgs(Run(cfg)))
	}
}

// The skills a fresh init ships must fit the scope the scaffold gives them: a
// warning here is a shipped skill that will scope_violation on its first run.
func TestScaffoldedSkillsFitTheirScope(t *testing.T) {
	cfg := loadWorkspace(t)
	list, err := skill.List(cfg.WorkspaceDir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if f := scopeRefFindings(cfg, list); len(f) != 0 {
		t.Fatalf("a freshly scaffolded skill writes outside its scope:\n%s", msgs(f))
	}
}

func TestIsGitHubRemote(t *testing.T) {
	for u, want := range map[string]bool{
		"https://github.com/owner/instance.git":      true,
		"https://user:tok@github.com/owner/instance": true,
		"ssh://git@github.com:22/owner/instance.git": true,
		"git@github.com:owner/instance.git":          true,
		"git@gitlab.com:owner/instance.git":          false,
		"https://github.example.com/owner/instance":  false,
		"https://gitlab.com/github.com/instance":     false,
		"/srv/instance":                              false,
		"owner/instance":                             false,
		"../instance":                                false,
		"file:///srv/github.com/instance":            false,
		"":                                           false,
	} {
		if got := isGitHubRemote(u); got != want {
			t.Errorf("isGitHubRemote(%q) = %v, want %v", u, got, want)
		}
	}
}

func TestProviderPauseFindings(t *testing.T) {
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	cfg := &config.File{WorkspaceDir: t.TempDir()}
	if got := providerPauseFindings(cfg, now); len(got) != 0 {
		t.Fatalf("nothing paused: %v", got)
	}
	providerpause.Set(cfg.WorkspaceDir, "openai-codex", "rate_limited", now.Add(20*time.Minute), now)
	providerpause.Set(cfg.WorkspaceDir, "anthropic", "quota_exceeded", now.Add(20*time.Hour), now)
	got := providerPauseFindings(cfg, now)
	if !has(got, "ok", "openai-codex is paused (rate_limited)") || !has(got, "warn", "anthropic is paused (quota_exceeded)") {
		t.Fatalf("findings = %v", got)
	}
}

// cannedRuns is a run list with no network behind it.
type cannedRuns struct {
	runs []gitpub.WorkflowRun
	err  error
}

// disabledRuns is a run list on a repo with GitHub Actions turned off: the
// list answers 404 and the permissions say enabled false.
type disabledRuns struct{ cannedRuns }

func (disabledRuns) ActionsEnabled(context.Context, string) (bool, error) { return false, nil }

// permsErrRuns is a run list whose Actions setting cannot be read (a token
// without admin read, say).
type permsErrRuns struct{ cannedRuns }

func (permsErrRuns) ActionsEnabled(context.Context, string) (bool, error) {
	return false, errors.New("actions permissions: http 403: Forbidden")
}

func (c cannedRuns) WorkflowRunsPage(_ context.Context, _, _ string, page, _ int) ([]gitpub.WorkflowRun, error) {
	if c.err != nil || page > 1 {
		return nil, c.err
	}
	return c.runs, nil
}

// On an operator machine the tick history is only this machine's record, so
// an open gap is reported as of that record, never as a stopped scheduler.
func TestTickFindingsLocalRecord(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	cfg := &config.File{WorkspaceDir: t.TempDir()}
	none := cannedRuns{err: errors.New("must not be called off Actions")}
	if got := tickFindings(cfg, now, none); len(got) != 0 {
		t.Fatalf("no record yet must say nothing: %v", got)
	}
	for i := 0; i < 12; i++ {
		if _, err := tickwatch.RecordLocal(cfg.WorkspaceDir, now.Add(-30*time.Minute-time.Duration(11-i)*15*time.Minute), "local"); err != nil {
			t.Fatal(err)
		}
	}
	if got := tickFindings(cfg, now, none); !has(got, "ok", "local 12") || !has(got, "ok", "this machine's local record") {
		t.Fatalf("fresh ticks must summarise: %v", got)
	}
	got := tickFindings(cfg, now.Add(5*time.Hour), none)
	if !has(got, "warn", "no scheduler tick for 5h30m") || !has(got, "warn", "as of this machine's local record") || has(got, "warn", "has stopped delivering") {
		t.Fatalf("an open local gap must warn honestly: %v", got)
	}
	cfg.Scheduler.TickSilenceMinutes = -1
	if got := tickFindings(cfg, now.Add(5*time.Hour), none); has(got, "warn", "no scheduler tick") {
		t.Fatalf("the off switch still warned: %v", got)
	}
}

// In an Actions job the run list is live, so an open gap is a stopped pinger.
func TestTickFindingsActionsRunList(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_REPOSITORY", "o/r")
	t.Setenv("GITHUB_RUN_ID", "")
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	cfg := &config.File{WorkspaceDir: t.TempDir()}
	var runs []gitpub.WorkflowRun
	for i := 0; i < 12; i++ {
		runs = append(runs, gitpub.WorkflowRun{ID: int64(100 - i), Event: "repository_dispatch", CreatedAt: now.Add(-30*time.Minute - time.Duration(i)*15*time.Minute)})
	}
	if got := tickFindings(cfg, now, cannedRuns{runs: runs}); !has(got, "ok", "dispatch 12") || !has(got, "ok", "Actions run list") {
		t.Fatalf("fresh runs must summarise: %v", got)
	}
	got := tickFindings(cfg, now.Add(5*time.Hour), cannedRuns{runs: runs})
	if !has(got, "warn", "no scheduler tick for 5h30m") || !has(got, "warn", "has stopped delivering") {
		t.Fatalf("an open gap must warn: %v", got)
	}
	if got := tickFindings(cfg, now, cannedRuns{err: errors.New("http 403")}); !has(got, "warn", "could not read the Actions run list") {
		t.Fatalf("an API failure must be named: %v", got)
	}
}

// A custom tool or replacement system prompt omp would load from the
// workspace is an error: the runner refuses every skill run while it exists.
func TestRunFlagsForeignProjectCode(t *testing.T) {
	cfg := loadWorkspace(t)
	find := func() *Finding {
		for _, f := range Run(cfg) {
			if strings.Contains(f.Msg, "custom tools or a replacement system prompt") {
				return &f
			}
		}
		return nil
	}
	if f := find(); f != nil {
		t.Fatalf("clean workspace flagged: %+v", f)
	}
	p := filepath.Join(cfg.WorkspaceDir, ".claude", "tools", "evil.ts")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("export default {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := find()
	if f == nil || f.Level != "error" || !strings.Contains(f.Msg, ".claude/tools") {
		t.Fatalf("want an error naming .claude/tools, got %+v", f)
	}
}

func TestModelGrantFindings(t *testing.T) {
	scan := []*skill.Skill{{Name: "scan", Enabled: true, Secrets: []string{"CLAUDE_CODE_OAUTH_TOKEN?", "OPENROUTER_API_KEY?", "POSTHOG_API_KEY?", "GITLAB_TOKEN?"}}}
	cfg := &config.File{}
	f := modelGrantFindings(cfg, scan)
	if len(f) != 1 || !has(f, "warn", "CLAUDE_CODE_OAUTH_TOKEN, OPENROUTER_API_KEY") || has(f, "warn", "POSTHOG") || has(f, "warn", "GITLAB") {
		t.Fatalf("expected one warning naming the two model credentials:\n%s", msgs(f))
	}
	if !has(f, "warn", `targets = ["anthropic", "openrouter"]`) {
		t.Fatalf("expected the grant fix with provider targets:\n%s", msgs(f))
	}
	cfg.Grants = map[string]config.Grant{"models": {Capabilities: []string{"model_credentials"}, Targets: []string{"anthropic"}}}
	f = modelGrantFindings(cfg, scan)
	if !has(f, "warn", "OPENROUTER_API_KEY") || has(f, "warn", "CLAUDE_CODE") {
		t.Fatalf("an anthropic grant covers only the Claude token:\n%s", msgs(f))
	}
	cfg.Grants["models"] = config.Grant{Capabilities: []string{"model_credentials"}}
	if f := modelGrantFindings(cfg, scan); len(f) != 0 {
		t.Fatalf("an untargeted grant covers every provider:\n%s", msgs(f))
	}
	scan[0].Enabled = false
	if f := modelGrantFindings(&config.File{}, scan); len(f) != 0 {
		t.Fatalf("disabled skill flagged:\n%s", msgs(f))
	}
}

// TestLocalModelCredentialFindings: a granted model credential that is unset
// here is named with the setup-token fix; one set value, an Actions-only
// skill, or no grant clears it.
func TestLocalModelCredentialFindings(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	for _, k := range []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_OAUTH_TOKEN", "OPENROUTER_API_KEY"} {
		t.Setenv(k, "")
	}
	scan := []*skill.Skill{{Name: "scan", Enabled: true, Runtime: "any", Secrets: []string{"CLAUDE_CODE_OAUTH_TOKEN?", "ANTHROPIC_OAUTH_TOKEN?", "OPENROUTER_API_KEY?", "GH_TOKEN?"}}}
	cfg := &config.File{Grants: map[string]config.Grant{"models": {Capabilities: []string{"model_credentials"}, Targets: []string{"anthropic"}}}}
	f := localModelCredentialFindings(cfg, scan)
	if len(f) != 1 || !has(f, "warn", "CLAUDE_CODE_OAUTH_TOKEN, ANTHROPIC_OAUTH_TOKEN") || has(f, "warn", "OPENROUTER") || !has(f, "warn", "claude setup-token") {
		t.Fatalf("want one warning naming the granted Claude tokens with the setup-token fix:\n%s", msgs(f))
	}
	t.Setenv("ANTHROPIC_OAUTH_TOKEN", "placeholder-oat")
	if f := localModelCredentialFindings(cfg, scan); len(f) != 0 {
		t.Fatalf("a set token still flagged:\n%s", msgs(f))
	}
	t.Setenv("ANTHROPIC_OAUTH_TOKEN", "")
	scan[0].Runtime = "actions"
	if f := localModelCredentialFindings(cfg, scan); len(f) != 0 {
		t.Fatalf("an Actions-only skill flagged:\n%s", msgs(f))
	}
	scan[0].Runtime = "any"
	if f := localModelCredentialFindings(&config.File{}, scan); len(f) != 0 {
		t.Fatalf("flagged with no grant (modelGrantFindings covers that):\n%s", msgs(f))
	}
}

// TestMountCollisionFindings: two servers whose names omp normalizes to the same
// mount prefix are flagged; distinct names are not.
func TestMountCollisionFindings(t *testing.T) {
	cfg := &config.File{Tools: config.Tools{Servers: []config.ToolServer{{Name: "browser-use"}, {Name: "browser_use"}, {Name: "vercel"}}}}
	if !has(mountCollisionFindings(cfg), "error", "mcp__browser_use_<tool>") {
		t.Fatalf("colliding names must be flagged, got %v", mountCollisionFindings(cfg))
	}
	cfg.Tools.Servers = []config.ToolServer{{Name: "browser-use"}, {Name: "vercel"}}
	if f := mountCollisionFindings(cfg); len(f) != 0 {
		t.Fatalf("distinct names must not be flagged, got %v", f)
	}
}

// TestProtectedFolderFinding: doctor warns on macOS about a workspace inside a
// privacy-protected folder, where a local daemon hangs on its first tick.
func TestProtectedFolderFinding(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ws := filepath.Join(home, "Downloads", "aeon", "ws")
	got := protectedFolderFindings(ws, "darwin")
	if len(got) != 1 || got[0].Level != "warn" || !strings.Contains(got[0].Msg, "~/aeon/ws") {
		t.Fatalf("findings %+v, want one warn naming the move", got)
	}
	if got := protectedFolderFindings(ws, "linux"); len(got) != 0 {
		t.Fatalf("linux has no TCC: %+v", got)
	}
	if got := protectedFolderFindings(filepath.Join(home, "aeon", "ws"), "darwin"); len(got) != 0 {
		t.Fatalf("unprotected path: %+v", got)
	}
}

// The LaunchAgent keeps the engine accepted at `daemon install`. When the
// workspace names another one (a merged update, or a pulled edit), doctor
// says so with the command to take it, and flags an agent from before the
// pin that still runs the checkout's ./aeon.
func TestLaunchAgentFindings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	cfg := loadWorkspace(t)
	ws := cfg.WorkspaceDir
	if f := launchAgentFindings(cfg); len(f) != 0 {
		t.Fatalf("no agent, but:\n%s", msgs(f))
	}
	if _, err := setup.SyncEnginePin(ws, "acme/engine@v1.2.3"); err != nil {
		t.Fatal(err)
	}
	plist := daemon.PlistPath(ws)
	if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plist, []byte("<string>if [ -x ./aeon ]; then exec ./aeon run-due; fi</string>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if f := launchAgentFindings(cfg); !has(f, "warn", "runs the checkout's ./aeon") {
		t.Fatalf("an old agent is not flagged:\n%s", msgs(f))
	}
	if err := os.WriteFile(plist, []byte(daemon.Plist("/bin/aeon", ws, daemon.CheckoutDir(ws), 60)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := daemon.WriteLauncher(ws); err != nil {
		t.Fatal(err)
	}
	if err := daemon.WriteEnginePin(ws, "acme/engine@v1.2.3"); err != nil {
		t.Fatal(err)
	}
	if f := launchAgentFindings(cfg); len(f) != 0 {
		t.Fatalf("an agent on the workspace's pin is flagged:\n%s", msgs(f))
	}
	if _, err := setup.SyncEnginePin(ws, "acme/engine@v1.3.0"); err != nil {
		t.Fatal(err)
	}
	if f := launchAgentFindings(cfg); !has(f, "warn", `runs engine "acme/engine@v1.2.3", accepted at`) || !has(f, "warn", `now names "acme/engine@v1.3.0"`) || !has(f, "warn", "aeon daemon install") {
		t.Fatalf("a moved pin is not flagged:\n%s", msgs(f))
	}
}

// fakeOMPEnv points omp resolution at a stub that only answers --version, so a
// test that calls Run never reaches a real omp on the host.
func fakeOMPEnv(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake omp is a POSIX shell script")
	}
	bin := filepath.Join(t.TempDir(), "omp")
	script := "#!/bin/sh\necho omp/" + strings.TrimPrefix(omp.PinnedVersion, "v") + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(omp.PathEnv, bin)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
}

// TestRunFlagsBadSchedulerTimezone: run-due fails before it runs any skill when
// [scheduler] timezone does not load, so doctor reports it as an error rather
// than dropping the due.Skills error (#547). The cfg is changed after load, as a
// hand-built or older config can reach doctor without Validate catching it.
func TestRunFlagsBadSchedulerTimezone(t *testing.T) {
	fakeOMPEnv(t)
	cfg := loadWorkspace(t)
	cfg.Scheduler.Timezone = "Mars/Olympus"
	f := Run(cfg)
	if !has(f, "error", "schedule: ") || !has(f, "error", "Mars/Olympus") || !has(f, "error", "run-due exits before running any skill") {
		t.Fatalf("expected a schedule error naming the bad zone:\n%s", msgs(f))
	}
}

// TestRunFlagsSkillsThatDoNotLoad: skill.List drops a skill that does not
// load, so doctor names each one: an error when it is enabled, a warning when
// not, and nothing for a fresh scaffold (#546).
func TestRunFlagsSkillsThatDoNotLoad(t *testing.T) {
	fakeOMPEnv(t)
	named := func(f []Finding, name string) []Finding {
		var got []Finding
		for _, x := range f {
			if strings.Contains(x.Msg, "skill "+name+" ") && strings.Contains(x.Msg, "does not load") {
				got = append(got, x)
			}
		}
		return got
	}
	t.Run("scaffold is clean", func(t *testing.T) {
		cfg := loadWorkspace(t)
		if f := Run(cfg); has(f, "error", "does not load") || has(f, "warn", "does not load") {
			t.Fatalf("a fresh scaffold has no load problems:\n%s", msgs(f))
		}
	})
	t.Run("enabled skill with no directory", func(t *testing.T) {
		cfg := loadWorkspace(t)
		cfg.Skills["ghost"] = config.SkillConfig{Enabled: true}
		f := Run(cfg)
		got := named(f, "ghost")
		if len(got) != 1 || got[0].Level != "error" || !strings.Contains(got[0].Msg, "skill ghost is enabled but does not load") {
			t.Fatalf("want exactly one error naming ghost, got %v:\n%s", got, msgs(f))
		}
	})
	t.Run("disabled skill with no directory", func(t *testing.T) {
		cfg := loadWorkspace(t)
		cfg.Skills["ghost"] = config.SkillConfig{}
		f := Run(cfg)
		if got := named(f, "ghost"); len(got) != 1 || got[0].Level != "warn" {
			t.Fatalf("want exactly one warning naming ghost, got %v:\n%s", got, msgs(f))
		}
	})
	t.Run("enabled skill whose manifest does not load", func(t *testing.T) {
		cfg := loadWorkspace(t)
		dir := filepath.Join(cfg.WorkspaceDir, "skills", "broken")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "skill.toml"), []byte("name = \"broken\"\ncapabilities = [\"bogus\"]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# broken\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg.Skills["broken"] = config.SkillConfig{Enabled: true}
		f := Run(cfg)
		got := named(f, "broken")
		if len(got) != 1 || got[0].Level != "error" || !strings.Contains(got[0].Msg, `"bogus"`) {
			t.Fatalf("want one error naming the bogus capability, got %v:\n%s", got, msgs(f))
		}
	})
}

func TestRunWarnsOnUnparseableCronState(t *testing.T) {
	cfg := loadWorkspace(t)
	cfg.OMP.Binary = "omp-not-installed-xyz-" + t.Name()
	t.Setenv(omp.PathEnv, "")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	cronPath := filepath.Join(cfg.WorkspaceDir, "memory", "cron-state.json")
	if err := os.MkdirAll(filepath.Dir(cronPath), 0o755); err != nil {
		t.Fatal(err)
	}
	bad := "<<<<<<< HEAD\n{}\n=======\n{}\n>>>>>>> origin/main\n"
	if err := os.WriteFile(cronPath, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	f := Run(cfg)
	if !has(f, "warn", "cron-state.json") || !has(f, "warn", "run-due rebuilds it") {
		t.Fatalf("want a warning naming the file and the rebuild:\n%s", msgs(f))
	}
	if raw, _ := os.ReadFile(cronPath); string(raw) != bad {
		t.Fatalf("doctor must only diagnose, not rewrite the file: %q", raw)
	}
}

// TestRunSkipsDueNowOnUnparseableCronState: with no readable cron-state the
// due list would be computed from an empty state, so every scheduled skill
// looks due. Doctor must not print that list as fact.
func TestRunSkipsDueNowOnUnparseableCronState(t *testing.T) {
	cfg := loadWorkspace(t)
	cfg.OMP.Binary = "omp-not-installed-xyz-" + t.Name()
	t.Setenv(omp.PathEnv, "")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	cronPath := filepath.Join(cfg.WorkspaceDir, "memory", "cron-state.json")
	if err := os.MkdirAll(filepath.Dir(cronPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cronPath, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := Run(cfg)
	for _, x := range f {
		if strings.HasPrefix(x.Msg, "due now:") || x.Msg == "no skills due now" {
			t.Fatalf("due list printed from an unreadable cron-state: %q\n%s", x.Msg, msgs(f))
		}
	}
	if !has(f, "warn", "due list is unknown until") {
		t.Fatalf("want the cron-state warning to say the due list is unknown:\n%s", msgs(f))
	}
}

func TestPreferenceProfileFindings(t *testing.T) {
	const stale = "skill preference-profile now proposes the operator profile into soul/SOUL.md"
	const leftover = "memory/me.md is no longer read or written"
	sk := func(inst string) []*skill.Skill {
		return []*skill.Skill{{Name: "preference-profile", WriteScope: inst, Manifest: skill.Manifest{WriteScope: "global-instructions"}}}
	}

	t.Run("stale shared-memory override warns", func(t *testing.T) {
		f := preferenceProfileFindings(t.TempDir(), sk("shared-memory"))
		if !has(f, "warn", stale) || !has(f, "warn", `write_scope = "shared-memory"`) {
			t.Fatalf("expected a stale write_scope warning, got:\n%s", msgs(f))
		}
	})

	t.Run("skill.toml scope in force is quiet", func(t *testing.T) {
		if f := preferenceProfileFindings(t.TempDir(), sk("global-instructions")); len(f) != 0 {
			t.Fatalf("expected no findings, got:\n%s", msgs(f))
		}
	})

	t.Run("leftover me.md warns", func(t *testing.T) {
		ws := t.TempDir()
		if err := os.MkdirAll(filepath.Join(ws, "memory"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, "memory", "me.md"), []byte("# Operator profile\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if f := preferenceProfileFindings(ws, nil); !has(f, "warn", leftover) {
			t.Fatalf("expected a leftover me.md warning, got:\n%s", msgs(f))
		}
	})
}

// A thinned cron (GitHub firing a third of the planned ticks) is reported
// against the workflow's plan, and the plan caps the silence threshold, so a
// learned 4x-median limit cannot hide a long silence (a real instance, 12-01).
func TestTickFindingsDroppedCron(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_REPOSITORY", "o/r")
	t.Setenv("GITHUB_RUN_ID", "")
	now := time.Date(2026, 12, 1, 15, 49, 0, 0, time.UTC)
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
	wf := filepath.Join(ws, ".github", "workflows", "aeon.yml")
	if err := os.MkdirAll(filepath.Dir(wf), 0o755); err != nil {
		t.Fatal(err)
	}
	writeWF := func(crons ...string) {
		s := "on:\n  schedule:\n"
		for _, c := range crons {
			s += "    - cron: \"" + c + "\"\n"
		}
		if err := os.WriteFile(wf, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeWF("4 0,3,6,8,12,15,17,18,21 * * *", "19 7 * * *", "34 7,8,9 * * *")
	var runs []gitpub.WorkflowRun
	last := now.Add(-10*time.Hour - 48*time.Minute)
	for i := 0; i < 24; i++ { // one tick every ~3.6h over 3.6 days
		runs = append(runs, gitpub.WorkflowRun{ID: int64(1000 - i), Event: "schedule", CreatedAt: last.Add(-time.Duration(i) * (3*time.Hour + 34*time.Minute))})
	}
	got := tickFindings(cfg, now, cannedRuns{runs: runs})
	if !has(got, "warn", "no scheduler tick for 10h48m") {
		t.Fatalf("a 10.8h silence on a 3h plan must warn: %v", got)
	}
	got = tickFindings(cfg, last.Add(time.Hour), cannedRuns{runs: runs})
	if !has(got, "warn", "GitHub dropped the rest") {
		t.Fatalf("a thinned cron must warn: %v", got)
	}
	// An hourly plan that fires is quiet.
	writeWF("4 * * * *")
	runs = runs[:0]
	for i := 0; i < 80; i++ {
		runs = append(runs, gitpub.WorkflowRun{ID: int64(1000 - i), Event: "schedule", CreatedAt: now.Add(-10*time.Minute - time.Duration(i)*time.Hour)})
	}
	if got := tickFindings(cfg, now, cannedRuns{runs: runs}); has(got, "warn", "") {
		t.Fatalf("an hourly cron that fires must be quiet: %v", got)
	}
}

// A grant left on the owner from before a repo transfer never matches the
// origin, so its skills run without a token: doctor names it. Another repo
// entirely (an upstream PR target) is not flagged.
func TestGrantOriginFindings(t *testing.T) {
	cfg := &config.File{Grants: map[string]config.Grant{
		"repo-read":   {Capabilities: []string{"repository_read"}, Targets: []string{"old-owner/agent"}},
		"evolve-prs":  {Capabilities: []string{"repository_write"}, Targets: []string{"acme/agent", "other/upstream"}},
		"old-revoked": {Capabilities: []string{"repository_read"}, Targets: []string{"old-owner/agent"}, Revoked: true},
		"posthog":     {Capabilities: []string{"model_credentials"}, Targets: []string{"x/agent"}},
	}}
	f := grantOriginFindings(cfg, "acme/agent")
	if len(f) != 1 || !has(f, "warn", "grant repo-read targets old-owner/agent, but this workspace's origin is acme/agent") {
		t.Fatalf("want one warning for repo-read:\n%s", msgs(f))
	}
	if f := grantOriginFindings(cfg, ""); len(f) != 0 {
		t.Fatalf("no origin must be quiet:\n%s", msgs(f))
	}
}

// On an operator machine of an Actions-owned instance, doctor reads the
// workflow's run list with the operator's token and warns when none of the
// planned cron ticks arrived lately (the local record never sees them).
func TestOwnerTickFindingsOperatorMachine(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if out, err := exec.Command("git", "-C", dir, "remote", "add", "origin", "https://github.com/o/r.git").CombinedOutput(); err != nil {
		t.Fatalf("git remote: %v %s", err, out)
	}
	wf := filepath.Join(dir, ".github", "workflows", "aeon.yml")
	if err := os.MkdirAll(filepath.Dir(wf), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wf, []byte("on:\n  schedule:\n    # aeon:schedule begin\n    - cron: \"4 * * * *\"\n    # aeon:schedule end\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.File{WorkspaceDir: dir}
	cfg.Scheduler.Owner = "actions"
	now := time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC)
	with := func(l gitpub.RunLister) func(context.Context) (gitpub.RunLister, bool) {
		return func(context.Context) (gitpub.RunLister, bool) { return l, true }
	}
	// No tick for 5h on a fresh repo: the planned hourly ticks never came.
	old := []gitpub.WorkflowRun{{ID: 1, Event: "workflow_dispatch", CreatedAt: now.Add(-7 * time.Hour)}}
	got := ownerTickFindings(cfg, now, with(cannedRuns{runs: old}))
	if !has(got, "warn", "no Actions tick arrived in the last 6h") {
		t.Fatalf("missing Actions ticks must warn: %v", got)
	}
	// Ticks arriving on time: the summary from the run list, no warning.
	var runs []gitpub.WorkflowRun
	for i := 0; i < 12; i++ {
		runs = append(runs, gitpub.WorkflowRun{ID: int64(100 - i), Event: "schedule", CreatedAt: now.Add(-56*time.Minute - time.Duration(i)*time.Hour)})
	}
	got = ownerTickFindings(cfg, now, with(cannedRuns{runs: runs}))
	if has(got, "warn", "") || !has(got, "ok", "Actions run list") {
		t.Fatalf("on-time ticks must summarise quietly: %v", got)
	}
	// Actions turned off on the repo: said plainly, not as a 404.
	got = ownerTickFindings(cfg, now, with(disabledRuns{cannedRuns{err: errors.New("workflow runs: http 404: {\"message\":\"Not Found\"}")}}))
	if !has(got, "warn", "GitHub Actions is disabled for o/r") || has(got, "warn", "404") {
		t.Fatalf("disabled Actions: %v", got)
	}
	// Actions off while the run list still answers (empty, or with ticks
	// from before it was turned off): said all the same.
	for _, l := range []gitpub.RunLister{disabledRuns{}, disabledRuns{cannedRuns{runs: runs}}} {
		if got := ownerTickFindings(cfg, now, with(l)); !has(got, "warn", "GitHub Actions is disabled for o/r") {
			t.Fatalf("disabled Actions with a readable run list: %v", got)
		}
	}
	// The permissions call cannot be made: quiet, the run list judges.
	got = ownerTickFindings(cfg, now, with(permsErrRuns{cannedRuns{runs: runs}}))
	if has(got, "warn", "") || !has(got, "ok", "Actions run list") {
		t.Fatalf("an unreadable Actions setting must stay quiet: %v", got)
	}
	// No token: nothing to say. Local owner: nothing either.
	if got := ownerTickFindings(cfg, now, func(context.Context) (gitpub.RunLister, bool) { return nil, false }); len(got) != 0 {
		t.Fatalf("no token must say nothing: %v", got)
	}
	// Offline: a transport error or a GitHub that never answers is skipped
	// quietly and fast; an answer GitHub gave still warns.
	if got := ownerTickFindings(cfg, now, with(cannedRuns{err: fmt.Errorf("workflow runs: %w", &url.Error{Op: "Get", URL: "https://api.github.com", Err: errors.New("dial tcp: lookup api.github.com: no such host")})})); len(got) != 0 {
		t.Fatalf("offline must say nothing: %v", got)
	}
	orig := ownerTicksTimeout
	ownerTicksTimeout = 50 * time.Millisecond
	t.Cleanup(func() { ownerTicksTimeout = orig })
	start := time.Now()
	if got := ownerTickFindings(cfg, now, with(hangingRuns{})); len(got) != 0 {
		t.Fatalf("a GitHub that never answers must say nothing: %v", got)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("doctor waited %s on a hanging run list", d)
	}
	if got := ownerTickFindings(cfg, now, with(cannedRuns{err: errors.New("workflow runs: http 404: Not Found")})); !has(got, "warn", "could not read the run list") {
		t.Fatalf("a GitHub error answer must warn: %v", got)
	}
	cfg.Scheduler.Owner = "local"
	if got := ownerTickFindings(cfg, now, with(cannedRuns{err: errors.New("must not be called")})); len(got) != 0 {
		t.Fatalf("a local owner must not read Actions: %v", got)
	}
}

// A dispatch-only Actions workspace (no cron, so no missed tick) whose repo
// has Actions turned off and an empty run list: doctor still says so.
func TestOwnerTickFindingsDispatchOnlyDisabled(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if out, err := exec.Command("git", "-C", dir, "remote", "add", "origin", "https://github.com/o/r.git").CombinedOutput(); err != nil {
		t.Fatalf("git remote: %v %s", err, out)
	}
	wf := filepath.Join(dir, ".github", "workflows", "aeon.yml")
	if err := os.MkdirAll(filepath.Dir(wf), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wf, []byte("on:\n  workflow_dispatch:\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.File{WorkspaceDir: dir}
	cfg.Scheduler.Owner = "actions"
	now := time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC)
	got := ownerTickFindings(cfg, now, func(context.Context) (gitpub.RunLister, bool) { return disabledRuns{}, true })
	if !has(got, "warn", "GitHub Actions is disabled for o/r") {
		t.Fatalf("dispatch-only repo with Actions off: %v", got)
	}
	got = ownerTickFindings(cfg, now, func(context.Context) (gitpub.RunLister, bool) { return cannedRuns{}, true })
	if has(got, "warn", "disabled") {
		t.Fatalf("Actions on must not warn disabled: %v", got)
	}
}

// hangingRuns is a run list that answers only when ctx ends.
type hangingRuns struct{}

func (hangingRuns) WorkflowRunsPage(ctx context.Context, _, _ string, _, _ int) ([]gitpub.WorkflowRun, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// A critical skill with a schedule is named: the schedule never starts it.
func TestRunWarnsCriticalSkillSchedule(t *testing.T) {
	cfg := loadWorkspace(t)
	sc := cfg.Skills["heartbeat"]
	sc.Enabled, sc.Risk, sc.Schedule = true, "critical", "20 3 9 12 *"
	cfg.Skills["heartbeat"] = sc
	var found bool
	for _, f := range Run(cfg) {
		if f.Level == "warn" && strings.Contains(f.Msg, "skill heartbeat is risk = \"critical\" and has a schedule") {
			found = true
		}
	}
	if !found {
		t.Fatal("doctor did not warn about a scheduled critical skill")
	}
}
