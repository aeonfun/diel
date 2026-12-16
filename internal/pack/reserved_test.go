package pack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A pack skill that lists reserved env names in secrets (#516) installs with
// a finding naming the skill and the names, and verify says the same on its
// "use" step. Neither fails: the engine never maps those names.
func TestReservedSecretsAreFlagged(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "pack.toml"),
		[]byte("name = \"envy\"\nversion = \"0.1.0\"\nskills = [\"envy-skill\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(src, "skills", "envy-skill")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "skill.toml"),
		[]byte("name = \"envy-skill\"\nsecrets = [\"FAKE_API_KEY\", \"PATH\", \"LD_PRELOAD?\", \"GH_TOKEN?\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# envy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "diel.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ent, err := InstallWith(ws, src, "", InstallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := "skill envy-skill lists reserved env names PATH, LD_PRELOAD in secrets"
	found := false
	for _, s := range ent.Scan {
		found = found || strings.Contains(s, want)
		if strings.Contains(s, "FAKE_API_KEY") || strings.Contains(s, "GH_TOKEN") {
			t.Fatalf("flagged a plain or granted secret: %q", s)
		}
	}
	if !found {
		t.Fatalf("install findings lack %q: %q", want, ent.Scan)
	}

	rep, err := VerifyWith(src, "", InstallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Passed {
		t.Fatalf("reserved names must warn, not fail: %+v", rep.Steps)
	}
	for _, s := range rep.Steps {
		if s.Step == "use" && !strings.Contains(s.Detail, want) {
			t.Fatalf("use step detail %q lacks %q", s.Detail, want)
		}
	}
}
