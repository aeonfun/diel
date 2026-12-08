package envelope

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/scaffold"
	"github.com/aeonfun/aeon-next/internal/skill"
)

func TestBuildUsesOriginForRepositoryGrant(t *testing.T) {
	cfg := loadWorkspace(t)
	for _, args := range [][]string{
		{"init"},
		{"remote", "add", "origin", "https://github.com/aeonfun/aeon-next.git"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = cfg.WorkspaceDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	cfg.OMP.Provider = "openrouter"
	cfg.Grants = map[string]config.Grant{
		"github": {
			Capabilities: []string{"repository_read"},
			Targets:      []string{"aeonfun/aeon-next"},
			Expires:      time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
		},
	}
	sk, err := skill.Load(cfg.WorkspaceDir, "github-monitor", cfg.Skill("github-monitor"))
	if err != nil {
		t.Fatalf("skill load: %v", err)
	}

	e := Build(cfg, sk, "run_target_grant", "local")
	if len(e.MissingGrants) != 0 {
		t.Fatalf("missing_grants = %v, want none", e.MissingGrants)
	}
	if len(e.Granted) != 1 || e.Granted[0] != "repository_read" {
		t.Fatalf("granted = %v, want repository_read", e.Granted)
	}
}

// TestBuildMissingWhenGrantTargetsOtherRepo locks the security direction at the
// envelope layer: a repository_read grant scoped to a DIFFERENT repo than the
// workspace origin must still report missing, never granted (issue #217).
func TestBuildMissingWhenGrantTargetsOtherRepo(t *testing.T) {
	cfg := loadWorkspace(t)
	for _, args := range [][]string{
		{"init"},
		{"remote", "add", "origin", "https://github.com/aeonfun/aeon-next.git"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = cfg.WorkspaceDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	cfg.OMP.Provider = "openrouter"
	cfg.Grants = map[string]config.Grant{
		"github": {
			Capabilities: []string{"repository_read"},
			Targets:      []string{"someone-else/other-repo"},
			Expires:      time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
		},
	}
	sk, err := skill.Load(cfg.WorkspaceDir, "github-monitor", cfg.Skill("github-monitor"))
	if err != nil {
		t.Fatalf("skill load: %v", err)
	}

	e := Build(cfg, sk, "run_wrong_target", "local")
	if len(e.Granted) != 0 {
		t.Fatalf("granted = %v, want none (grant is scoped to a different repo)", e.Granted)
	}
	if len(e.MissingGrants) != 1 || e.MissingGrants[0] != "repository_read" {
		t.Fatalf("missing_grants = %v, want repository_read", e.MissingGrants)
	}
}

// TestBuildUsesAllowDomainsForComputerUseGrant keeps the envelope aligned with
// the runtime tool gate: every configured browser domain is a concrete target.
func TestBuildUsesAllowDomainsForComputerUseGrant(t *testing.T) {
	cfg := loadWorkspace(t)
	cfg.OMP.Provider = "anthropic"
	cfg.ComputerUse.AllowDomains = []string{"immunefi.com", "bugs.immunefi.com"}
	cfg.Grants = map[string]config.Grant{
		"portal": {
			Capabilities: []string{"computer_use"},
			Targets:      []string{"immunefi.com", "bugs.immunefi.com"},
			Runtime:      "local",
		},
	}
	sk := &skill.Skill{Name: "browse", Capabilities: []string{"computer_use"}}

	e := Build(cfg, sk, "run_target_grant", "local")
	if len(e.MissingGrants) != 0 {
		t.Fatalf("missing_grants = %v, want none", e.MissingGrants)
	}
	if len(e.Granted) != 1 || e.Granted[0] != "computer_use" {
		t.Fatalf("granted = %v, want computer_use", e.Granted)
	}
}

// loadWorkspace scaffolds a real Aeon Next workspace in a temp dir and returns
// its loaded config. It exercises the same template files a user gets from
// `aeon init`, so the envelope test reflects shipped defaults.
func loadWorkspace(t *testing.T) *config.File {
	t.Helper()
	dir := t.TempDir()
	if err := scaffold.Init(dir, true); err != nil {
		t.Fatalf("scaffold: %v", err)
	}
	cfg, err := config.Load(dir + "/aeon.toml")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return cfg
}

// TestBuildHasEveryEnvelopeKey pins the §5 context-envelope contract: every key
// the spec says makes a skill portable must be present and populated.
func TestBuildHasEveryEnvelopeKey(t *testing.T) {
	cfg := loadWorkspace(t)
	// Scaffold ships channels disabled; enable both so the envelope surfaces them.
	cfg.Channels.Telegram.Enabled = true
	cfg.Channels.Slack.Enabled = true
	sk, err := skill.Load(cfg.WorkspaceDir, "heartbeat", cfg.Skill("heartbeat"))
	if err != nil {
		t.Fatalf("skill load: %v", err)
	}
	e := Build(cfg, sk, "run_test_1", "actions")

	// Round-trip through JSON so we assert on the wire shape the skill sees,
	// not just the Go struct.
	var m map[string]any
	if err := json.Unmarshal([]byte(e.JSON()), &m); err != nil {
		t.Fatalf("envelope json: %v", err)
	}
	for _, k := range []string{
		"runtime", "workspace_root", "skill_root", "memory_root", "output_root",
		"strategy_file", "agents_file", "soul_files", "write_scope",
		"available_tools", "channels", "run_id",
	} {
		v, ok := m[k]
		if !ok {
			t.Errorf("envelope missing key %q", k)
			continue
		}
		if s, isStr := v.(string); isStr && s == "" {
			t.Errorf("envelope key %q is empty", k)
		}
	}
	if m["runtime"] != "aeon" {
		t.Errorf("runtime = %v, want aeon", m["runtime"])
	}
	if e.RunID != "run_test_1" {
		t.Errorf("run_id = %q", e.RunID)
	}
	// Scaffold enables both channels by default.
	if got := e.Channels; len(got) != 2 {
		t.Errorf("channels = %v, want telegram+slack", got)
	}
	// soul/SOUL.md and soul/STYLE.md ship in the scaffold, so both are stat-visible.
	if len(e.SoulFiles) != 2 {
		t.Errorf("soul_files = %v, want SOUL.md+STYLE.md", e.SoulFiles)
	}
}

// TestAppendSystemVerifier proves the verifier-cannot-approve-own-work guard
// (§5) reaches the model as prompt text and that the envelope JSON is appended.
func TestAppendSystemVerifier(t *testing.T) {
	cfg := loadWorkspace(t)
	sk, err := skill.Load(cfg.WorkspaceDir, "heartbeat", cfg.Skill("heartbeat"))
	if err != nil {
		t.Fatalf("skill load: %v", err)
	}
	if sk.Role != "verifier" {
		t.Fatalf("fixture assumption broke: heartbeat role = %q", sk.Role)
	}
	e := Build(cfg, sk, "run_v", "local")
	sys := AppendSystem(e, []string{"memory/skills/heartbeat"})
	if !strings.Contains(sys, "cannot approve your own work") {
		t.Error("verifier guard missing from system prompt")
	}
	if !strings.Contains(sys, "Context envelope:") || !strings.Contains(sys, `"runtime": "aeon"`) {
		t.Error("envelope JSON not appended to system prompt")
	}
	if !strings.Contains(sys, "Do not call Telegram or Slack") {
		t.Error("outbound-only channel rule missing")
	}
}

// TestAppendSystemDegrade proves a missing grant produces the degrade
// instruction (§6) rather than silently dropping the capability.
func TestAppendSystemDegrade(t *testing.T) {
	e := Envelope{Runtime: "aeon", MissingGrants: []string{"deploy"}}
	sys := AppendSystem(e, nil)
	if !strings.Contains(sys, "Missing capability grants: deploy") {
		t.Error("missing-grant list not surfaced")
	}
	if !strings.Contains(sys, "Degrade:") {
		t.Error("degrade instruction missing")
	}
}

// The checkpoint instruction names a shell command. A run with no shell tool
// cannot call it, so it must not be told it can - that includes --no-tools runs
// and skills like heartbeat that declare only read and write.
func TestAppendSystemOffersCheckpointOnlyWithShell(t *testing.T) {
	cfg := loadWorkspace(t)
	sk, err := skill.Load(cfg.WorkspaceDir, "heartbeat", cfg.Skill("heartbeat"))
	if err != nil {
		t.Fatalf("skill load: %v", err)
	}
	const offer = "aeon tool checkpoint"
	for name, tc := range map[string]struct {
		tools []string
		want  bool
	}{
		"no tools":       {nil, false},
		"read and write": {[]string{"read", "write"}, false},
		"with a shell":   {[]string{"read", "write", "bash"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			e := Build(cfg, sk, "run_c", "local")
			e.AvailableTools = tc.tools
			if got := strings.Contains(AppendSystem(e, nil), offer); got != tc.want {
				t.Fatalf("checkpoint offered = %v, want %v for tools %v", got, tc.want, tc.tools)
			}
		})
	}
}

// TestAppendSystemLeavesOutRunID keeps the system prompt cacheable: envelopes
// for two runs of one skill render the same bytes, with RunRef where the id
// was. A run with a shell is told to read the id rather than write RunRef.
func TestAppendSystemLeavesOutRunID(t *testing.T) {
	cfg := loadWorkspace(t)
	sk, err := skill.Load(cfg.WorkspaceDir, "heartbeat", cfg.Skill("heartbeat"))
	if err != nil {
		t.Fatalf("skill load: %v", err)
	}
	render := func(runID string, tools []string) string {
		e := Build(cfg, sk, runID, "local")
		e.DelegateSkills = []string{"digest"}
		e.AvailableTools = tools
		return AppendSystem(e, []string{"memory/events/" + RunRef + ".json"})
	}
	shell := []string{"read", "bash"}
	a, b := render("run_a_111", shell), render("run_b_222", shell)
	if a != b {
		t.Fatalf("system prompt differs by run id:\n%s\n---\n%s", a, b)
	}
	if strings.Contains(a, "run_a_111") || !strings.Contains(a, `"run_id": "`+RunRef+`"`) {
		t.Fatalf("run id not replaced by %s:\n%s", RunRef, a)
	}
	if strings.Contains(a, "--parent") {
		t.Fatalf("delegate hint still names a parent run:\n%s", a)
	}
	const readID = "read it with `echo " + RunRef + "`"
	if !strings.Contains(a, readID) {
		t.Fatalf("a shell run is not told how to read its id:\n%s", a)
	}
	if strings.Contains(render("run_a_111", []string{"read"}), readID) {
		t.Fatal("a run with no shell is told to echo its id")
	}
}
