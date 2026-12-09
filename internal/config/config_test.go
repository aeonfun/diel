package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
)

func TestLoadAndValidate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aeon.toml")
	raw := `
version = 1

[omp]
provider = "auto"
model = "standard"
binary = "omp"

[scheduler]
timezone = "UTC"
catch_up_hours = 12

[models]
small = "unused-small"
standard = "unused-standard"

[channels.telegram]
enabled = false

[channels.slack]
enabled = false

[skills.heartbeat]
enabled = true
schedule = "0 8 * * *"
write_scope = "own-memory"
role = "verifier"
risk = "low"
`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if f.WorkspaceDir != dir {
		t.Fatalf("workspace %s", f.WorkspaceDir)
	}
	if f.ResolveModel("small") != "unused-small" {
		t.Fatalf("small model %s", f.ResolveModel("small"))
	}
	if !f.Skill("heartbeat").Enabled {
		t.Fatal("heartbeat should be enabled")
	}
}

func TestRejectsBadScope(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aeon.toml")
	raw := `
version = 1
[skills.bad]
enabled = true
write_scope = "everywhere"
`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("expected invalid write_scope")
	}
}

// TestRunLimits: the mid-flight limits load from [scheduler] and per skill, and
// a negative value is rejected rather than silently read as "off".
func TestRunLimits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aeon.toml")
	write := func(raw string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(`
version = 1
[scheduler]
max_tool_calls = 150
max_turns = 100
max_run_cost_usd = 3.0
[models]
max_output_tokens = 16000
[skills.feature]
enabled = true
max_tool_calls = 300
max_output_tokens = 8000
`)
	f, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if f.Scheduler.MaxToolCalls != 150 || f.Scheduler.MaxTurns != 100 || f.Scheduler.MaxRunCostUSD != 3 {
		t.Errorf("scheduler limits = %+v", f.Scheduler)
	}
	if got := f.Skill("feature").MaxToolCalls; got != 300 {
		t.Errorf("skill max_tool_calls = %d, want 300", got)
	}
	if f.Models.MaxOutputTokens != 16000 || f.Skill("feature").MaxOutputTokens != 8000 {
		t.Errorf("max_output_tokens = %d / %d, want 16000 / 8000", f.Models.MaxOutputTokens, f.Skill("feature").MaxOutputTokens)
	}
	for _, raw := range []string{
		"version = 1\n[scheduler]\nmax_tool_calls = -1\n",
		"version = 1\n[scheduler]\nmax_turns = -5\n",
		"version = 1\n[scheduler]\nmax_run_cost_usd = -0.5\n",
		"version = 1\n[scheduler]\ndaily_cost_cap_usd = -1\n",
		"version = 1\n[heartbeat]\ndaily_cost_cap_usd = -1\n",
		"version = 1\n[skills.feature]\nenabled = true\nmax_turns = -1\n",
		"version = 1\n[models]\nmax_output_tokens = -1\n",
		"version = 1\n[skills.feature]\nenabled = true\nmax_output_tokens = -1\n",
	} {
		write(raw)
		if _, err := Load(path); err == nil {
			t.Errorf("accepted a negative limit:\n%s", raw)
		}
	}
}

// TestAcceptsComputerUseScope: computer-use is a documented write scope that the
// scope enforcer already handles, so config validation must accept it rather
// than reject the skill at load.
func TestAcceptsComputerUseScope(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aeon.toml")
	raw := `
version = 1
[skills.browse]
enabled = true
runtime = "local"
write_scope = "computer-use"
`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatalf("computer-use is a valid write scope: %v", err)
	}
}

// TestMutationScopeCoversEveryWideScope: every scope that can write beyond a
// skill's own memory is a mutation scope, so a scheduled run needs maintenance
// enabled. computer-use writes the whole workspace (scope.Allowed returns ".")
// and was missing, so it skipped the maintenance gate.
func TestMutationScopeCoversEveryWideScope(t *testing.T) {
	for _, s := range []string{"skills", "config", "global-instructions", "workspace", "external", "computer-use"} {
		if !MutationScope(s) {
			t.Errorf("MutationScope(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"", "none", "own-memory", "shared-memory"} {
		if MutationScope(s) {
			t.Errorf("MutationScope(%q) = true, want false", s)
		}
	}
}

func TestRejectsUnknownCapability(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aeon.toml")
	// A misspelled capability in a grant must fail at load, not silently grant
	// nothing.
	bad := `
version = 1
[grants.deployer]
capabilities = ["deploi"]
`
	if err := os.WriteFile(path, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("an unknown grant capability must be rejected")
	}

	// A tool server declaring an unknown capability also fails.
	badTool := `
version = 1
[[tools.servers]]
name = "x"
command = "x"
capability = "trade"
`
	if err := os.WriteFile(path, []byte(badTool), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("an unknown tool-server capability must be rejected")
	}

	good := `
version = 1
[grants.deployer]
capabilities = ["deploy", "sign"]
[[tools.servers]]
name = "vercel"
command = "vercel"
capability = "deploy"
`
	if err := os.WriteFile(path, []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatalf("catalog capabilities must load: %v", err)
	}
}

func TestApprovalMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aeon.toml")
	good := `
version = 1
[skills.browse]
enabled = true
runtime = "local"
approval = "per_action"
[computer_use]
enabled = true
profile_dir = "/tmp/p"
allow_domains = ["example.com"]
`
	if err := os.WriteFile(path, []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatalf("per_action approval + computer_use section must load: %v", err)
	}

	bad := `
version = 1
[skills.browse]
enabled = true
approval = "whenever"
`
	if err := os.WriteFile(path, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("an unknown approval mode must be rejected")
	}
}

func TestReviewMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aeon.toml")
	good := `
version = 1
[skills.brief]
enabled = true
[skills.brief.review]
mode = "informed"
`
	if err := os.WriteFile(path, []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := Load(path)
	if err != nil {
		t.Fatalf("informed is a valid review mode: %v", err)
	}
	if f.Skills["brief"].Review.Mode != "informed" {
		t.Fatalf("review mode not loaded: %q", f.Skills["brief"].Review.Mode)
	}

	bad := `
version = 1
[skills.brief]
enabled = true
[skills.brief.review]
mode = "peeking"
`
	if err := os.WriteFile(path, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("an unknown review mode must be rejected at load")
	}
}

func TestVerifierCannotMutate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aeon.toml")
	raw := `
version = 1
[skills.bad]
enabled = true
role = "verifier"
write_scope = "skills"
`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("expected verifier write_scope reject")
	}
}

func TestHasGrant(t *testing.T) {
	f := &File{Grants: map[string]Grant{
		"github": {Capabilities: []string{"repository_read"}},
	}}
	now := time.Now()
	if !f.HasGrant("repository_read", now) || f.HasGrant("sends_notifications", now) {
		t.Fatal("HasGrant must report exactly the granted capabilities")
	}
}

func TestGrantTargets(t *testing.T) {
	f := &File{Grants: map[string]Grant{
		"github": {Capabilities: []string{"repository_read"}, Targets: []string{"aeonfun/aeon-next"}},
	}}
	now := time.Now()
	if f.FindGrant(GrantWant{Cap: "repository_read"}, now) != "" {
		t.Fatal("targeted grant must not match without a target")
	}
	if f.FindGrant(GrantWant{Cap: "repository_read", Target: "other/repo"}, now) != "" {
		t.Fatal("wrong target")
	}
	if f.FindGrant(GrantWant{Cap: "repository_read", Target: "aeonfun/aeon-next"}, now) == "" {
		t.Fatal("expected match")
	}

	bare := &File{Grants: map[string]Grant{
		"github": {Capabilities: []string{"repository_write"}, Targets: []string{"aeon"}},
	}}
	if got := bare.FindGrant(GrantWant{Cap: "repository_write", Target: "attacker/aeon"}, now); got != "" {
		t.Fatalf("bare repository target widened to another owner: %q", got)
	}
}

func TestRejectsBareRepositoryGrantTarget(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aeon.toml")
	raw := `
version = 1

[grants.github]
capabilities = ["repository_write"]
targets = ["aeon"]
`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "owner/repo") {
		t.Fatalf("Load error = %v, want owner/repo validation", err)
	}
}

// TestModelCredentialGrantTargets: a model_credentials grant's targets are
// provider ids. A targeted grant matches only the providers it names, an
// untargeted one every provider, and a target that is no provider id fails
// config load.
func TestModelCredentialGrantTargets(t *testing.T) {
	f := &File{Grants: map[string]Grant{
		"models": {Capabilities: []string{"model_credentials"}, Targets: []string{"OpenRouter"}},
	}}
	now := time.Now()
	if f.FindGrant(GrantWant{Cap: "model_credentials", Target: "openrouter"}, now) == "" {
		t.Fatal("expected the openrouter target to match")
	}
	for _, other := range []string{"anthropic", ""} {
		if f.FindGrant(GrantWant{Cap: "model_credentials", Target: other}, now) != "" {
			t.Fatalf("an openrouter grant matched %q", other)
		}
	}
	f.Grants["models"] = Grant{Capabilities: []string{"model_credentials"}}
	if f.FindGrant(GrantWant{Cap: "model_credentials", Target: "anthropic"}, now) == "" {
		t.Fatal("an untargeted grant should match every provider")
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "aeon.toml")
	for raw, want := range map[string]string{
		"version = 1\n[grants.models]\ncapabilities = [\"model_credentials\"]\ntargets = [\"anthropic\", \"openrouter\"]\n": "",
		"version = 1\n[grants.models]\ncapabilities = [\"model_credentials\"]\ntargets = [\"claude\"]\n":                    "not a provider id",
	} {
		if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		if want == "" && err != nil {
			t.Fatalf("Load(%q) = %v", raw, err)
		}
		if want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Fatalf("Load(%q) = %v, want %q", raw, err, want)
		}
	}
}

// TestGrantStatus: the shared helper behind both the envelope report and the
// scheduling gate must resolve a target-scoped repo grant against origin and a
// runtime/provider-pinned grant against the run's executor - both directions.
func TestGrantStatus(t *testing.T) {
	now := time.Now()
	f := &File{Grants: map[string]Grant{
		"github": {Capabilities: []string{"repository_read"}, Targets: []string{"aeonfun/aeon-next"}},
	}}
	caps := []string{"repository_read"}

	// Origin matches the grant target -> granted, not missing.
	if g, m := f.GrantStatus(caps, "local", "openrouter", "aeonfun/aeon-next", now); len(m) != 0 || len(g) != 1 {
		t.Fatalf("matching origin: granted=%v missing=%v, want granted=[repository_read]", g, m)
	}
	// Different origin -> missing (fixes the twin of #217 at the schedule gate).
	if _, m := f.GrantStatus(caps, "local", "openrouter", "someone/other", now); len(m) != 1 || m[0] != "repository_read" {
		t.Fatalf("wrong origin: missing=%v, want [repository_read]", m)
	}
	// Empty origin fails closed: a targeted grant cannot be verified -> missing.
	if _, m := f.GrantStatus(caps, "local", "openrouter", "", now); len(m) != 1 {
		t.Fatalf("empty origin must fail closed: missing=%v", m)
	}

	// A runtime-pinned grant only authorizes on that runtime.
	rf := &File{Grants: map[string]Grant{
		"notify": {Capabilities: []string{"sends_notifications"}, Runtime: "actions"},
	}}
	nc := []string{"sends_notifications"}
	if g, _ := rf.GrantStatus(nc, "actions", "openrouter", "", now); len(g) != 1 {
		t.Fatalf("runtime match should grant: granted=%v", g)
	}
	if _, m := rf.GrantStatus(nc, "local", "openrouter", "", now); len(m) != 1 {
		t.Fatalf("runtime mismatch should be missing: missing=%v", m)
	}

	cf := &File{
		ComputerUse: ComputerUse{AllowDomains: []string{"immunefi.com", "bugs.immunefi.com"}},
		Grants: map[string]Grant{
			"portal": {Capabilities: []string{"computer_use"}, Targets: []string{"immunefi.com", "bugs.immunefi.com"}},
		},
	}
	if g, m := cf.GrantStatus([]string{"computer_use"}, "local", "anthropic", "", now); len(m) != 0 || len(g) != 1 {
		t.Fatalf("matching browser domains: granted=%v missing=%v, want computer_use granted", g, m)
	}
	cf.ComputerUse.AllowDomains = append(cf.ComputerUse.AllowDomains, "other.example")
	if _, m := cf.GrantStatus([]string{"computer_use"}, "local", "anthropic", "", now); len(m) != 1 {
		t.Fatalf("ungranted browser domain: missing=%v, want [computer_use]", m)
	}
}

func TestGrantDailyCap(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	f := &File{WorkspaceDir: dir, Grants: map[string]Grant{
		"notify": {Capabilities: []string{"sends_notifications"}, MaxDailyActions: 1},
	}}
	if f.FindGrant(GrantWant{Cap: "sends_notifications"}, now) == "" {
		t.Fatal("first action should be allowed")
	}
	if err := IncrDaily(dir, "notify", now); err != nil {
		t.Fatal(err)
	}
	if f.FindGrant(GrantWant{Cap: "sends_notifications"}, now) != "" {
		t.Fatal("daily cap should block")
	}
}

func TestFindWalksUp(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Find(nested)
	if err != nil {
		t.Fatal(err)
	}
	if got != filepath.Join(root, "aeon.toml") {
		t.Fatalf("got %s", got)
	}
}

func TestServersForMatchesPrefixAndScope(t *testing.T) {
	f := &File{Tools: Tools{Servers: []ToolServer{
		{Name: "github", Command: "github-mcp", Scope: "actions"},
		{Name: "browser", Command: "browser-mcp", Scope: "local"},
	}}}
	got := f.ServersFor([]string{"github.diff"}, "actions")
	if len(got) != 1 || got[0].Name != "github" {
		t.Fatalf("%+v", got)
	}
	if n := f.ServersFor([]string{"github.diff"}, "local"); len(n) != 0 {
		t.Fatalf("local should not get actions-scoped server %+v", n)
	}
	if n := f.ServersFor(nil, "actions"); len(n) != 0 {
		t.Fatal("empty tools must not expose MCP")
	}
}

// TestSkillVarParses pins the per-skill standing operator var (issue #166): a
// `var = "..."` under [skills.<name>] must decode into SkillConfig.Var so the
// runner can use it as the default when no explicit --var is supplied.
func TestSkillVarParses(t *testing.T) {
	raw := []byte("version = 1\n[skills.digest]\nenabled = true\nvar = \"autonomous agent frameworks\"\n")
	f, err := ParseBytes(raw, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Skill("digest").Var; got != "autonomous agent frameworks" {
		t.Fatalf("skill var = %q, want the configured topic", got)
	}
	if got := f.Skill("heartbeat").Var; got != "" {
		t.Fatalf("unconfigured skill var = %q, want empty", got)
	}
}

func TestMergeMethodValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aeon.toml")
	good := `
version = 1
[skills.evolve]
enabled = true
merge_method = "rebase"
`
	if err := os.WriteFile(path, []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatalf("valid merge_method must load: %v", err)
	}
	bad := `
version = 1
[skills.evolve]
enabled = true
merge_method = "cherrypick"
`
	if err := os.WriteFile(path, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("an unknown merge_method must be rejected")
	}
}

func TestComputerUseConfirmChannelValidated(t *testing.T) {
	f := &File{Version: Version}
	f.ComputerUse.ConfirmChannel = "slack"
	if err := f.Validate(); err == nil || !strings.Contains(err.Error(), "confirm_channel") {
		t.Fatalf("an unsupported confirm channel must fail validation, got %v", err)
	}
	f.ComputerUse.ConfirmChannel = "telegram"
	if err := f.Validate(); err != nil {
		t.Fatalf("telegram must validate: %v", err)
	}
	if got := f.ComputerUse.ConfirmTimeout(); got != 10*time.Minute {
		t.Fatalf("default confirm timeout = %s, want 10m", got)
	}
	f.ComputerUse.ConfirmTimeoutMinutes = 3
	if got := f.ComputerUse.ConfirmTimeout(); got != 3*time.Minute {
		t.Fatalf("confirm timeout = %s, want 3m", got)
	}
}

// TestGrantTargetsDoNotWithholdAgnosticCaps: a grant's `targets` list narrows
// the capabilities that resolve to a concrete target - repo slugs for
// repository_read/write, allow_domains for computer_use. It must not withhold a
// target-agnostic capability sharing the same grant: public_web_read has no
// target to match against, so the list has nothing to say about it. Before
// this, one `targets = [...]` line silently stripped every non-repo capability
// in the grant. Write caps stay fail closed; see
// TestGrantTargetsStillWithholdWriteCaps.
func TestGrantTargetsDoNotWithholdAgnosticCaps(t *testing.T) {
	now := time.Now()
	f := &File{Grants: map[string]Grant{
		"audit": {Capabilities: []string{"public_web_read", "repository_read"}, Targets: []string{"owner/repo"}},
	}}

	if g, m := f.GrantStatus([]string{"public_web_read"}, "local", "openrouter", "", now); len(g) != 1 || len(m) != 0 {
		t.Fatalf("target-agnostic cap in a targeted grant: granted=%v missing=%v, want granted", g, m)
	}

	// The repo cap in the same grant keeps every target check it had.
	repo := []string{"repository_read"}
	if g, _ := f.GrantStatus(repo, "local", "openrouter", "owner/repo", now); len(g) != 1 {
		t.Fatalf("matching origin should still grant: granted=%v", g)
	}
	if _, m := f.GrantStatus(repo, "local", "openrouter", "other/repo", now); len(m) != 1 {
		t.Fatalf("wrong origin must still be missing: missing=%v", m)
	}
	if _, m := f.GrantStatus(repo, "local", "openrouter", "", now); len(m) != 1 {
		t.Fatalf("empty origin must still fail closed: missing=%v", m)
	}

	// computer_use resolves to a domain, so its targets stay enforced too.
	cu := &File{Grants: map[string]Grant{
		"browse": {Capabilities: []string{"computer_use"}, Targets: []string{"example.com"}},
	}}
	if name := cu.FindGrant(GrantWant{Cap: "computer_use", Target: "example.com"}, now); name == "" {
		t.Fatal("allowed domain should match the grant")
	}
	if name := cu.FindGrant(GrantWant{Cap: "computer_use", Target: "evil.com"}, now); name != "" {
		t.Fatalf("domain outside the grant must not match, got %q", name)
	}
}

// TestGrantTargetsStillWithholdWriteCaps: the target-agnostic exemption covers
// only the read-only caps. A write cap with no resolvable target (deploy, sign,
// payment, ...) must NOT be authorized by a grant that declares targets, with or
// without an origin: otherwise a grant scoped to one repo would authorize a
// deploy anywhere, and UnscopedCaps would still report it as narrowly scoped so
// the high-risk gate lets it run unattended (issues #191/#192).
func TestGrantTargetsStillWithholdWriteCaps(t *testing.T) {
	now := time.Now()
	f := &File{Grants: map[string]Grant{
		"audit": {
			Capabilities: []string{"public_web_read", "external_api", "sends_notifications", "repository_read", "deploy", "sign", "payment"},
			Targets:      []string{"owner/repo"},
		},
	}}

	for _, cap := range []string{"deploy", "sign", "payment"} {
		// The runner asks FindGrant with no target for these caps (CapTargets
		// resolves none), so that is the path that must fail closed.
		if name := f.FindGrant(GrantWant{Cap: cap, Runtime: "local"}, now); name != "" {
			t.Fatalf("FindGrant(%s, no target) = %q, want no grant", cap, name)
		}
		if name := f.FindGrant(GrantWant{Cap: cap, Runtime: "local", Target: "other/repo"}, now); name != "" {
			t.Fatalf("FindGrant(%s, target outside the grant) = %q, want no grant", cap, name)
		}
		for _, origin := range []string{"", "owner/repo", "other/repo"} {
			if g, m := f.GrantStatus([]string{cap}, "local", "openrouter", origin, now); len(g) != 0 || len(m) != 1 {
				t.Fatalf("GrantStatus(%s, origin=%q): granted=%v missing=%v, want missing", cap, origin, g, m)
			}
		}
	}

	// The read-only, target-agnostic caps in the same grant stay authorized, and
	// the repo cap keeps its origin match.
	caps := []string{"public_web_read", "external_api", "sends_notifications", "repository_read"}
	if g, m := f.GrantStatus(caps, "local", "openrouter", "owner/repo", now); len(g) != len(caps) || len(m) != 0 {
		t.Fatalf("read-only caps in a targeted grant: granted=%v missing=%v, want all granted", g, m)
	}
	if g, m := f.GrantStatus(caps, "local", "openrouter", "", now); len(g) != 3 || len(m) != 1 || m[0] != "repository_read" {
		t.Fatalf("no origin: granted=%v missing=%v, want only repository_read missing", g, m)
	}

	// An untargeted ("anywhere") grant still authorizes the write cap.
	open := &File{Grants: map[string]Grant{"ship": {Capabilities: []string{"deploy"}}}}
	if name := open.FindGrant(GrantWant{Cap: "deploy", Runtime: "local"}, now); name != "ship" {
		t.Fatalf("untargeted grant should authorize deploy, got %q", name)
	}
}

// TestTelegramLinkPreviews: link_previews is a known [channels.telegram] key,
// off unless set, so doctor does not flag it and messages stay compact.
func TestTelegramLinkPreviews(t *testing.T) {
	raw := []byte("[channels.telegram]\nenabled = true\nlink_previews = true\n")
	if keys, err := UnknownKeys(raw); err != nil || len(keys) > 0 {
		t.Fatalf("link_previews must be a known key: %v %v", keys, err)
	}
	var f File
	if err := toml.Unmarshal(raw, &f); err != nil || !f.Channels.Telegram.LinkPreviews {
		t.Fatalf("link_previews not read: %v %+v", err, f.Channels.Telegram)
	}
	if keys, _ := UnknownKeys([]byte("[channels.slack]\nlink_previews = true\n")); len(keys) != 1 {
		t.Fatalf("link_previews is Telegram only, slack should flag it: %v", keys)
	}
}

// [models.thinking] sets a thinking level per tier and [skills.x] thinking
// overrides it; unset leaves omp's default. A value omp does not accept, or
// one that would silently override a model's ":level" suffix, is rejected.
func TestThinkingLevels(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aeon.toml")
	write := func(raw string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(`
version = 1
[models]
small = "anthropic/claude-haiku-5-5"
[models.thinking]
small = "low"
top = "xhigh"
[skills.digest]
enabled = true
thinking = "medium"
`)
	f, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ skill, tier, want string }{
		{"heartbeat", "small", "low"},
		{"heartbeat", "top", "xhigh"},
		{"heartbeat", "standard", ""},
		{"heartbeat", "scorer", "low"},
		{"heartbeat", "anthropic/claude-sonnet-5", ""},
		{"digest", "small", "medium"},
		{"", "scorer", "low"},
	} {
		if got := f.ThinkingFor(c.skill, c.tier); got != c.want {
			t.Errorf("ThinkingFor(%q, %q) = %q, want %q", c.skill, c.tier, got, c.want)
		}
	}
	if keys, err := UnknownKeys([]byte("version = 1\n[models.thinking]\nscorer = \"off\"\n[skills.x]\nthinking = \"auto\"\n")); err != nil || len(keys) != 0 {
		t.Fatalf("thinking keys reported unknown: %v %v", keys, err)
	}
	for _, raw := range []string{
		"version = 1\n[models.thinking]\nsmall = \"extreme\"\n",
		"version = 1\n[skills.digest]\nenabled = true\nthinking = \"High\"\n",
		"version = 1\n[models]\nsmall = \"anthropic/claude-haiku-5-5:low\"\n[models.thinking]\nsmall = \"high\"\n",
		"version = 1\n[skills.digest]\nenabled = true\nmodel = \"anthropic/claude-sonnet-5:max\"\nthinking = \"low\"\n",
	} {
		write(raw)
		if _, err := Load(path); err == nil {
			t.Errorf("accepted:\n%s", raw)
		}
	}
}

// An unset tier runs on its provider's default model. A default carrying a
// ":level" suffix would be silently overridden by [models.thinking], which
// validation only catches for pinned tiers.
func TestDefaultModelsCarryNoThinkingSuffix(t *testing.T) {
	for provider, m := range DefaultModels {
		for _, sel := range []string{m.Top, m.Standard, m.Small, m.Scorer} {
			if thinkingSuffix(sel) != "" {
				t.Errorf("%s default %q sets a thinking level", provider, sel)
			}
		}
	}
}

// [telemetry.langfuse] content and a skill's telemetry_content pick how much
// text a trace carries; anything but full, output or metadata is refused.
func TestTelemetryContent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aeon.toml")
	write := func(raw string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("version = 1\n[telemetry.langfuse]\ncontent = \"output\"\nhost = \"https://h\"\n[skills.vuln-scanner]\nenabled = true\ntelemetry_content = \"metadata\"\n")
	f, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if f.TelemetryContentFor("vuln-scanner") != "metadata" || f.TelemetryContentFor("digest") != "output" || f.Telemetry.Langfuse.Host != "https://h" {
		t.Fatalf("content = %q / %q", f.TelemetryContentFor("vuln-scanner"), f.TelemetryContentFor("digest"))
	}
	if (&File{}).TelemetryContentFor("x") != "full" {
		t.Fatal("default is not full")
	}
	if keys, err := UnknownKeys([]byte("version = 1\n[telemetry.langfuse]\nenabled = false\ncontent = \"full\"\n[skills.x]\ntelemetry_content = \"full\"\n")); err != nil || len(keys) != 0 {
		t.Fatalf("telemetry keys reported unknown: %v %v", keys, err)
	}
	for _, raw := range []string{
		"version = 1\n[telemetry.langfuse]\ncontent = \"everything\"\n",
		"version = 1\n[skills.digest]\nenabled = true\ntelemetry_content = \"none\"\n",
	} {
		write(raw)
		if _, err := Load(path); err == nil {
			t.Errorf("accepted:\n%s", raw)
		}
	}
}

// TestServersForMatchesNormalizedMountName: a skill tool written as the name omp
// actually mounts (mcp__browser_use_<tool>) still launches a server configured
// as "browser-use".
func TestServersForMatchesNormalizedMountName(t *testing.T) {
	f := &File{Tools: Tools{Servers: []ToolServer{{Name: "browser-use", Command: "browser-use"}}}}
	if got := f.ServersFor([]string{"mcp__browser_use_browser_navigate"}, "local"); len(got) != 1 {
		t.Fatalf("a mounted name must select its hyphenated server, got %+v", got)
	}
}

// [sandbox] mode and a skill's sandbox pick the OS sandbox a run uses (off by
// default); linux is reserved and anything else is refused.
func TestSandboxConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aeon.toml")
	write := func(raw string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("version = 1\n[sandbox]\nmode = \"macos\"\nrequired = true\n[skills.digest]\nenabled = true\nsandbox = \"off\"\n")
	f, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if f.SandboxFor("vuln-scanner") != "macos" || f.SandboxFor("digest") != "off" || !f.Sandbox.Required {
		t.Fatalf("sandbox = %q / %q required=%v", f.SandboxFor("vuln-scanner"), f.SandboxFor("digest"), f.Sandbox.Required)
	}
	if (&File{}).SandboxFor("x") != "off" {
		t.Fatal("default is not off")
	}
	if keys, err := UnknownKeys([]byte("version = 1\n[sandbox]\nmode = \"off\"\nrequired = false\n[skills.x]\nsandbox = \"macos\"\n")); err != nil || len(keys) != 0 {
		t.Fatalf("sandbox keys reported unknown: %v %v", keys, err)
	}
	for _, raw := range []string{
		"version = 1\n[sandbox]\nmode = \"linux\"\n",
		"version = 1\n[sandbox]\nmode = \"docker\"\n",
		"version = 1\n[skills.digest]\nenabled = true\nsandbox = \"on\"\n",
	} {
		write(raw)
		if _, err := Load(path); err == nil {
			t.Errorf("accepted:\n%s", raw)
		}
	}
}

func TestTelegramRichAndApprovalFlags(t *testing.T) {
	raw := []byte("[channels.telegram]\nenabled = true\nrich_messages = true\nephemeral_refusals = true\noutcome_buttons = true\n")
	if keys, err := UnknownKeys(raw); err != nil || len(keys) > 0 {
		t.Fatalf("the new keys must be known: %v %v", keys, err)
	}
	var f File
	if err := toml.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if tg := f.Channels.Telegram; !tg.RichMessagesOn() || !tg.EphemeralRefusals || !tg.OutcomeButtonsOn() {
		t.Fatalf("not read: %+v", tg)
	}
	var off File
	if err := toml.Unmarshal([]byte("[channels.telegram]\nenabled = true\n"), &off); err != nil || !off.Channels.Telegram.RichMessagesOn() || off.Channels.Telegram.EphemeralRefusals || !off.Channels.Telegram.OutcomeButtonsOn() {
		t.Fatalf("rich and outcome buttons default on, ephemeral default off: %v %+v", err, off.Channels.Telegram)
	}
	var richOff File
	if err := toml.Unmarshal([]byte("[channels.telegram]\nrich_messages = false\n"), &richOff); err != nil || richOff.Channels.Telegram.RichMessagesOn() {
		t.Fatalf("explicit false must turn rich messages off: %v %+v", err, richOff.Channels.Telegram)
	}
	var disabled File
	if err := toml.Unmarshal([]byte("[channels.telegram]\noutcome_buttons = false\n"), &disabled); err != nil || disabled.Channels.Telegram.OutcomeButtonsOn() {
		t.Fatalf("explicit false must turn outcome buttons off: %v %+v", err, disabled.Channels.Telegram)
	}
}
