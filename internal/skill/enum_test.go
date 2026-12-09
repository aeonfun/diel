package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
)

func writeSkill(t *testing.T, ws, name, manifest string) {
	t.Helper()
	dir := filepath.Join(ws, "skills", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "skill.toml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The gates compare manifest enums by exact string, so a value outside the
// closed set (including a case variant like "Critical") must fail to load
// rather than silently skip the gate it was meant to trigger.
func TestLoadRejectsInvalidManifestEnums(t *testing.T) {
	for _, line := range []string{
		`risk = "Critical"`,
		`risk = "severe"`,
		`write_scope = "Skills"`,
		`write_scope = "everywhere"`,
		`role = "admin"`,
		`runtime = "mars"`,
		`on_missed_run = "later"`,
		`review_mode = "peek"`,
		`approval = "never"`,
		`merge_method = "cherrypick"`,
		`feedback_mode = "Choose-Best"`,
	} {
		ws := t.TempDir()
		writeSkill(t, ws, "s", "name = \"s\"\n"+line+"\n")
		_, err := Load(ws, "s", config.SkillConfig{})
		key := strings.TrimSpace(strings.SplitN(line, "=", 2)[0])
		if err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%s: Load error = %v, want it rejected naming %s", line, err, key)
		}
		raw := []byte("name = \"s\"\n" + line + "\n")
		if err := CheckProposal(raw, "s", func(string) bool { return true }); err == nil {
			t.Errorf("%s: CheckProposal accepted it", line)
		}
	}
}

func TestLoadAcceptsValidManifestEnums(t *testing.T) {
	ws := t.TempDir()
	writeSkill(t, ws, "s", `name = "s"
risk = "critical"
write_scope = "shared-memory"
role = "thinker"
runtime = "local"
on_missed_run = "run_latest_only"
review_mode = "informed"
approval = "per_action"
merge_method = "rebase"
feedback_mode = "choose-best"
`)
	s, err := Load(ws, "s", config.SkillConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if s.Risk != "critical" || s.FeedbackMode != "choose-best" {
		t.Fatalf("loaded %+v", s)
	}
}

// Every skill this repository ships (the instance skills, the scaffold
// templates, the example packs, and pack test data) must still load under the
// manifest checks.
func TestShippedManifestsValidate(t *testing.T) {
	var files []string
	for _, pat := range []string{
		filepath.Join("..", "..", "skills", "*", "skill.toml"),
		filepath.Join("..", "..", "examples", "*", "skills", "*", "skill.toml"),
		filepath.Join("..", "..", "packs", "*", "skills", "*", "skill.toml"),
		filepath.Join("..", "scaffold", "templates", "skills", "*", "skill.toml"),
		filepath.Join("..", "pack", "testdata", "*", "skills", "*", "skill.toml"),
	} {
		m, err := filepath.Glob(pat)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	if len(files) < 20 {
		t.Fatalf("found only %d shipped manifests; the globs are stale", len(files))
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Dir(f)
		exists := func(rel string) bool {
			_, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
			return err == nil
		}
		if err := CheckProposal(raw, filepath.Base(dir), exists); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
}

// TestLoadRejectsCodeToolsInComputerUse (CU-1): a computer-use run cannot be
// sandboxed, so a shell or other code tool in it reaches the browser profile,
// its CDP port and the interceptor's files with no check. Such a manifest fails
// to load; the same tools stay fine for any other skill.
func TestLoadRejectsCodeToolsInComputerUse(t *testing.T) {
	for _, tool := range []string{"bash", "python", "task", "Bash"} {
		ws := t.TempDir()
		writeSkill(t, ws, "s", "name = \"s\"\ncapabilities = [\"computer_use\"]\ntools = [\"read\", \""+tool+"\", \"browser.browser_navigate\"]\n")
		if _, err := Load(ws, "s", config.SkillConfig{}); err == nil || !strings.Contains(err.Error(), "run code") {
			t.Errorf("%s: Load error = %v, want the computer_use skill refused", tool, err)
		}
	}
	ws := t.TempDir()
	writeSkill(t, ws, "s", "name = \"s\"\ncapabilities = [\"computer_use\"]\ntools = [\"read\", \"write\", \"browser.browser_navigate\"]\n")
	if _, err := Load(ws, "s", config.SkillConfig{}); err != nil {
		t.Fatalf("a computer_use skill without code tools must load: %v", err)
	}
	writeSkill(t, ws, "b", "name = \"b\"\ntools = [\"bash\"]\n")
	if _, err := Load(ws, "b", config.SkillConfig{}); err != nil {
		t.Fatalf("bash stays allowed outside computer use: %v", err)
	}
}

// aeon.toml can raise a skill's risk, never lower it below skill.toml's: a
// pack update that makes a skill critical reaches workspaces whose aeon.toml
// still carries the old value.
func TestRiskIsTheStricterOfConfigAndManifest(t *testing.T) {
	ws := t.TempDir()
	writeSkill(t, ws, "s", "name = \"s\"\nrisk = \"critical\"\n")
	writeSkill(t, ws, "m", "name = \"m\"\nrisk = \"medium\"\n")
	for _, c := range []struct{ name, cfg, want string }{
		{"s", "high", "critical"},
		{"s", "", "critical"},
		{"m", "low", "medium"},
		{"m", "high", "high"},
	} {
		s, err := Load(ws, c.name, config.SkillConfig{Risk: c.cfg})
		if err != nil {
			t.Fatal(err)
		}
		if s.Risk != c.want {
			t.Errorf("%s with aeon.toml risk %q: %q, want %q", c.name, c.cfg, s.Risk, c.want)
		}
	}
}
