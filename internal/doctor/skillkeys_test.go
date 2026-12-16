package doctor

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSkillManifestKeyFindings(t *testing.T) {
	ws := t.TempDir()
	write := func(name, body string) {
		dir := filepath.Join(ws, "skills", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "skill.toml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("t3", "name = \"t3\"\ntool = [\"read\"]\nsecret = [\"FOO\"]\ncapabilites = [\"repository_read\"]\nmcp = [\"brew\"]\n")
	write("fine", "name = \"fine\"\ntools = [\"read\"]\n[required_tool_work]\ntask = 1\n")
	if err := os.MkdirAll(filepath.Join(ws, "skills", "nomanifest"), 0o755); err != nil {
		t.Fatal(err)
	}

	f := skillManifestKeyFindings(ws)
	if len(f) != 1 || !has(f, "warn", "skills/t3/skill.toml: unknown key(s) tool, secret, capabilites, mcp (did you mean tools, secrets, capabilities?); they are ignored") {
		t.Fatalf("expected one warning naming t3's keys and hints:\n%s", msgs(f))
	}
}
