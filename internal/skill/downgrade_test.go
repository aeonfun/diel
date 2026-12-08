package skill

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
)

func loadWithManifest(t *testing.T, manifest string, inst config.SkillConfig) *Skill {
	t.Helper()
	dir := t.TempDir()
	skillDir := filepath.Join(dir, "skills", "x")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "skill.toml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Load(dir, "x", inst)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAllowDowngradeDefaultsFalse(t *testing.T) {
	// No allow_downgrade anywhere: the spec default is no automatic downgrade.
	if s := loadWithManifest(t, "name = \"x\"\n", config.SkillConfig{}); s.AllowDowngrade {
		t.Fatal("allow_downgrade should default to false")
	}
	// Manifest opt-in.
	if s := loadWithManifest(t, "name = \"x\"\nallow_downgrade = true\n", config.SkillConfig{}); !s.AllowDowngrade {
		t.Fatal("manifest allow_downgrade = true should win")
	}
	// Instance config overrides the manifest.
	no := false
	if s := loadWithManifest(t, "name = \"x\"\nallow_downgrade = true\n", config.SkillConfig{AllowDowngrade: &no}); s.AllowDowngrade {
		t.Fatal("instance allow_downgrade = false should override manifest true")
	}
}
