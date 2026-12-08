package pack

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// contractSteps is the fixed transition sequence every pack must survive (§14).
var contractSteps = []string{"add", "connect", "use", "disable", "re-enable", "remove"}

// TestVerifyPassesFullContract: a well-formed local pack survives every
// lifecycle transition, so VerifyWith reports Passed with all six steps ok.
func TestVerifyPassesFullContract(t *testing.T) {
	t.Parallel()
	src := filepath.Join("testdata", "hello")
	if _, err := os.Stat(src); err != nil {
		t.Skip("hello fixture not found")
	}
	rep, err := VerifyWith(src, "", InstallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Passed {
		t.Fatalf("expected pass, failed at %q: %+v", rep.Failed, rep.Steps)
	}
	if len(rep.Steps) != len(contractSteps) {
		t.Fatalf("want %d steps, got %d", len(contractSteps), len(rep.Steps))
	}
	for i, s := range rep.Steps {
		if s.Step != contractSteps[i] || !s.OK {
			t.Fatalf("step %d = %+v, want %q ok", i, s, contractSteps[i])
		}
	}
}

// TestVerifyFailsOnMissingEntrypoint: a pack whose skill has no entrypoint file
// fails the "use" transition and never earns available.
func TestVerifyFailsOnMissingEntrypoint(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "pack.toml"),
		[]byte("name = \"broken\"\nversion = \"0.1.0\"\nskills = [\"broke-skill\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	skillDir := filepath.Join(src, "skills", "broke-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// skill.toml present, but the SKILL.md entrypoint is missing on purpose.
	if err := os.WriteFile(filepath.Join(skillDir, "skill.toml"),
		[]byte("name = \"broke-skill\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := VerifyWith(src, "", InstallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Passed {
		t.Fatal("a pack with no entrypoint must not pass the contract")
	}
	if rep.Failed != "use" {
		t.Fatalf("expected failure at 'use', got %q", rep.Failed)
	}
}

// TestVerifyInstalledMarksVerified: verifying an installed pack flips its lock
// entry to verified so the registry can promote it to available; a re-install
// resets that flag.
func TestVerifyInstalledMarksVerified(t *testing.T) {
	t.Parallel()
	src := filepath.Join("testdata", "hello")
	if _, err := os.Stat(src); err != nil {
		t.Skip("hello fixture not found")
	}
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallWith(ws, src, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	lock, _ := LoadLock(ws)
	if lock.Packs[0].Verified {
		t.Fatal("a freshly installed pack must not be verified")
	}

	now := time.Date(2026, 8, 31, 0, 0, 0, 0, time.UTC)
	rep, err := VerifyInstalled(ws, "hello", now)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Passed {
		t.Fatalf("verify failed at %q: %+v", rep.Failed, rep.Steps)
	}
	lock, _ = LoadLock(ws)
	if !lock.Packs[0].Verified || lock.Packs[0].VerifiedAt == "" {
		t.Fatalf("lock entry not marked verified: %+v", lock.Packs[0])
	}

	// Re-installing the pack invalidates the prior verification.
	if _, err := InstallWith(ws, src, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	lock, _ = LoadLock(ws)
	if lock.Packs[0].Verified {
		t.Fatal("re-install must reset the verified flag")
	}
}

// writeOneSkillPack writes a local pack source with one skill whose skill.toml
// is manifest and whose SKILL.md entrypoint is present, and returns its root.
func writeOneSkillPack(t *testing.T, packName, skillName, manifest string) string {
	t.Helper()
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "pack.toml"),
		[]byte("name = \""+packName+"\"\nversion = \"0.1.0\"\nskills = [\""+skillName+"\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	skillDir := filepath.Join(src, "skills", skillName)
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "skill.toml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# "+skillName+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return src
}

// TestVerifyUseRunsSkillLoad: the "use" step loads each skill the way a run
// does (skill.Load), so a skill the loader rejects fails "use" with the
// loader's own message instead of passing and marking the pack available (#545).
func TestVerifyUseRunsSkillLoad(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, skill, manifest, want string
	}{
		{"unknown capability", "cap-skill",
			"name = \"cap-skill\"\ncapabilities = [\"bogus\"]\n",
			`skill cap-skill: "bogus" is not a known capability`},
		{"name does not match dir", "dir-skill",
			"name = \"other-name\"\n",
			`skill dir-skill: skill.toml name "other-name" does not match its directory`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := writeOneSkillPack(t, "badpack", tc.skill, tc.manifest)
			rep, err := VerifyWith(src, "", InstallOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if rep.Passed {
				t.Fatalf("a skill skill.Load rejects must not pass the contract: %+v", rep.Steps)
			}
			if rep.Failed != "use" {
				t.Fatalf("expected failure at 'use', got %q: %+v", rep.Failed, rep.Steps)
			}
			if got := rep.Steps[len(rep.Steps)-1].Detail; got != tc.want {
				t.Fatalf("use detail = %q, want %q", got, tc.want)
			}
		})
	}
}
