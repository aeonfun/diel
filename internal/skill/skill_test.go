package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
)

func TestValidName(t *testing.T) {
	ok := []string{"heartbeat", "github-monitor", "skill-health", "a", "x1"}
	for _, n := range ok {
		if !ValidName(n) {
			t.Fatalf("want valid %q", n)
		}
	}
	bad := []string{"", "-x", "x-", "Heartbeat", "foo;rm", "foo bar", "a/b", "$(id)", "x\nheartbeat"}
	for _, n := range bad {
		if ValidName(n) {
			t.Fatalf("want invalid %q", n)
		}
	}
}

// scope.Allowed grants every skill memory/<skill>, so a skill named for an
// engine-owned memory/ entry would be handed the ledger, outbox or proposal
// queue. Load refuses one; the builtins that own their memory dir still load.
func TestReservedNameRefused(t *testing.T) {
	ws := t.TempDir()
	for _, name := range []string{"events", "outbox", "skills", "proposals", "dedupe", "cron-state", "evidence", "campaigns"} {
		if !Reserved(name) {
			t.Fatalf("%q should be reserved", name)
		}
		dir := filepath.Join(ws, "skills", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "skill.toml"), []byte("name = \""+name+"\"\nentrypoint = \"SKILL.md\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(ws, name, config.SkillConfig{}); err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Fatalf("Load(%q) = %v, want a reserved-name error", name, err)
		}
	}
	for _, name := range []string{"monolith", "skill-health", "verify", "heartbeat"} {
		if Reserved(name) {
			t.Fatalf("builtin %q must keep its name", name)
		}
	}
}

func TestParseSecret(t *testing.T) {
	name, opt := ParseSecret("POSTHOG_API_KEY?")
	if name != "POSTHOG_API_KEY" || !opt {
		t.Fatalf("optional: %s %v", name, opt)
	}
	name, opt = ParseSecret("GH_GLOBAL")
	if name != "GH_GLOBAL" || opt {
		t.Fatalf("required: %s %v", name, opt)
	}
	if ValidSecretName("gh_global") || ValidSecretName("X") || !ValidSecretName("GH_GLOBAL") {
		t.Fatal("secret name rules")
	}
}

func TestSecretEnv(t *testing.T) {
	t.Setenv("POSTHOG_API_KEY", "phx")
	t.Setenv("TELEGRAM_BOT_TOKEN", "tg")
	_ = os.Unsetenv("GH_GLOBAL")
	_ = os.Unsetenv("TWITTER_API_KEY")
	extra, missing := SecretEnv([]string{
		"GH_GLOBAL",
		"POSTHOG_API_KEY?",
		"TWITTER_API_KEY?",
		"TELEGRAM_BOT_TOKEN?",
		"not-a-key",
	})
	if strings.Join(extra, ",") != "POSTHOG_API_KEY" {
		t.Fatalf("extra=%v", extra)
	}
	if strings.Join(missing, ",") != "GH_GLOBAL" {
		t.Fatalf("missing=%v", missing)
	}
}

func TestReviewModeDefaultAndOverride(t *testing.T) {
	dir := t.TempDir()
	skillDir := filepath.Join(dir, "skills", "brief")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "skill.toml"), []byte("name = \"brief\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# brief\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// No config and no manifest key: default is blind.
	s, err := Load(dir, "brief", config.SkillConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if s.ReviewMode != "blind" {
		t.Fatalf("default review mode = %q, want blind", s.ReviewMode)
	}
	// Instance config overrides to informed.
	s, err = Load(dir, "brief", config.SkillConfig{Review: config.SkillReview{Mode: "informed"}})
	if err != nil {
		t.Fatal(err)
	}
	if s.ReviewMode != "informed" {
		t.Fatalf("instance review mode = %q, want informed", s.ReviewMode)
	}
}

func TestReviewModeComputerUseDefault(t *testing.T) {
	dir := t.TempDir()
	skillDir := filepath.Join(dir, "skills", "browse")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "skill.toml"), []byte("name = \"browse\"\ncapabilities = [\"computer_use\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# browse\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A computer_use skill with no explicit review_mode defaults to informed so the
	// scorer sees the tool trace (#210), not blind.
	s, err := Load(dir, "browse", config.SkillConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if s.ReviewMode != "informed" {
		t.Fatalf("computer_use default review mode = %q, want informed", s.ReviewMode)
	}
	// An explicit instance opt-out is still honored.
	s, err = Load(dir, "browse", config.SkillConfig{Review: config.SkillReview{Mode: "blind"}})
	if err != nil {
		t.Fatal(err)
	}
	if s.ReviewMode != "blind" {
		t.Fatalf("computer_use explicit override = %q, want blind", s.ReviewMode)
	}
}

func TestLoadSecretsAndTimeout(t *testing.T) {
	dir := t.TempDir()
	skillDir := filepath.Join(dir, "skills", "kpi-daily")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	man := "name = \"kpi-daily\"\nsecrets = [\"GH_GLOBAL\", \"POSTHOG_API_KEY?\"]\ntimeout_minutes = 40\ntools = [\"bash\"]\n"
	if err := os.WriteFile(filepath.Join(skillDir, "skill.toml"), []byte(man), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# kpi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Load(dir, "kpi-daily", config.SkillConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if s.TimeoutMinutes != 40 {
		t.Fatalf("timeout %d", s.TimeoutMinutes)
	}
	if len(s.Secrets) != 2 || s.Secrets[0] != "GH_GLOBAL" {
		t.Fatalf("secrets %v", s.Secrets)
	}
}

func TestLoadToolchain(t *testing.T) {
	dir := t.TempDir()
	skillDir := filepath.Join(dir, "skills", "sc-audit")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	man := "name = \"sc-audit\"\ntoolchain = [\"foundry\", \"slither\", \"echidna\", \"medusa\"]\ntools = [\"bash\"]\n"
	if err := os.WriteFile(filepath.Join(skillDir, "skill.toml"), []byte(man), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# sc-audit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Load(dir, "sc-audit", config.SkillConfig{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"foundry", "slither", "echidna", "medusa"}
	if len(s.Manifest.Toolchain) != len(want) {
		t.Fatalf("toolchain %v, want %v", s.Manifest.Toolchain, want)
	}
	for i, w := range want {
		if s.Manifest.Toolchain[i] != w {
			t.Fatalf("toolchain[%d] = %q, want %q", i, s.Manifest.Toolchain[i], w)
		}
	}
}

func TestLoadRejectsEmptyManifestName(t *testing.T) {
	dir := t.TempDir()
	skillDir := filepath.Join(dir, "skills", "nameless")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A skill.toml with no name must error, not silently default to the directory.
	if err := os.WriteFile(filepath.Join(skillDir, "skill.toml"), []byte("tools = [\"read\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, "nameless", config.SkillConfig{}); err == nil {
		t.Fatal("expected an error for a missing manifest name, got nil")
	}
}

func TestLoadRejectsNameDirMismatch(t *testing.T) {
	dir := t.TempDir()
	skillDir := filepath.Join(dir, "skills", "real-dir")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "skill.toml"), []byte("name = \"other-name\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, "real-dir", config.SkillConfig{}); err == nil {
		t.Fatal("expected an error for a name/directory mismatch, got nil")
	}
}

// required_tool_work is only meaningful for a tool the skill actually declares,
// and a minimum below 1 requires nothing. Both are manifest authoring errors, so
// they fail at load rather than silently doing nothing at runtime.
func TestRequiredToolCallsValidation(t *testing.T) {
	for name, tc := range map[string]struct {
		man  Manifest
		want string
	}{
		"tool not declared": {
			man:  Manifest{Name: "sample", Tools: []string{"read"}, RequiredToolWork: map[string]int{"task": 2}},
			want: `required tool "task" is not listed in tools`,
		},
		"empty tool name": {
			man:  Manifest{Name: "sample", Tools: []string{"read"}, RequiredToolWork: map[string]int{"": 1}},
			want: `is not listed in tools`,
		},
		"zero count": {
			man:  Manifest{Name: "sample", Tools: []string{"task"}, RequiredToolWork: map[string]int{"task": 0}},
			want: `count must be positive`,
		},
		"negative count": {
			man:  Manifest{Name: "sample", Tools: []string{"task"}, RequiredToolWork: map[string]int{"task": -1}},
			want: `count must be positive`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := tc.man.validate("sample")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validate() = %v, want an error containing %q", err, tc.want)
			}
		})
	}

	ok := Manifest{Name: "sample", Tools: []string{"read", "task"}, RequiredToolWork: map[string]int{"task": 2}}
	if err := ok.validate("sample"); err != nil {
		t.Fatalf("a declared tool with a positive count must validate: %v", err)
	}
	for _, bad := range []string{"", "/abs/x", "../x", "a/../b", ".", "a//b"} {
		m := Manifest{Name: "sample", ViolationKeep: []string{bad}}
		if err := m.validate("sample"); err == nil || !strings.Contains(err.Error(), "violation_keep") {
			t.Fatalf("violation_keep %q validated: %v", bad, err)
		}
	}
	keep := Manifest{Name: "sample", ViolationKeep: []string{"memory/x/skipped.json"}}
	if err := keep.validate("sample"); err != nil {
		t.Fatalf("a clean relative violation_keep path must validate: %v", err)
	}
	for _, bad := range []string{"", "/abs/x", "../x", "a/../b", ".", "a//b"} {
		m := Manifest{Name: "sample", RefusalKeep: []string{bad}}
		if err := m.validate("sample"); err == nil || !strings.Contains(err.Error(), "refusal_keep") {
			t.Fatalf("refusal_keep %q validated: %v", bad, err)
		}
	}
	if m := (Manifest{Name: "sample", RefusalKeep: []string{"memory/skills/x/attempts.json"}}); m.validate("sample") != nil {
		t.Fatal("a clean relative refusal_keep path must validate")
	}
	for _, bad := range []string{"", "/abs/x", "../x", "a/../b", ".", "a//b"} {
		m := Manifest{Name: "sample", SkipIfUnchanged: []string{bad}}
		if err := m.validate("sample"); err == nil || !strings.Contains(err.Error(), "skip_if_unchanged") {
			t.Fatalf("skip_if_unchanged %q validated: %v", bad, err)
		}
	}
	idle := Manifest{Name: "sample", SkipIfUnchanged: []string{"memory/logs", "memory/MEMORY.md"}}
	if err := idle.validate("sample"); err != nil {
		t.Fatalf("clean relative skip_if_unchanged paths must validate: %v", err)
	}
	// Absent is the backward-compatible default: no requirement, no error.
	none := Manifest{Name: "sample", Tools: []string{"read"}}
	if err := none.validate("sample"); err != nil {
		t.Fatalf("a manifest without required_tool_work must validate: %v", err)
	}
}
