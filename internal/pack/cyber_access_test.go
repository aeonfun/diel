package pack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

// Every pack skill that does security work on codex asks for Daybreak Blue
// (cyber_access_program) and runs on a model that takes it. The program is a
// request field, and the default codex top and standard models reject it
// (403 "Daybreak isn't available for this model"), so a skill may only ask
// for it while its codex hint moves it to gpt-6-sol.
func TestSecuritySkillsAskCodexForDaybreak(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob(filepath.Join("..", "..", "examples", "*", "skills", "*", "skill.toml"))
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var m struct {
			Program string            `toml:"cyber_access_program"`
			Hints   map[string]string `toml:"model_hints"`
		}
		if err := toml.Unmarshal(raw, &m); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		hint := m.Hints["openai-codex"]
		switch {
		case hint == "openai-codex/gpt-6-sol" && m.Program != "daybreak_blue":
			t.Errorf("%s runs security work on codex gpt-6-sol but sets cyber_access_program = %q, want \"daybreak_blue\"", p, m.Program)
		case strings.HasPrefix(m.Program, "daybreak") && hint == "":
			t.Errorf("%s asks codex for %s on its tier's default codex model, which rejects it; add a model_hints openai-codex entry", p, m.Program)
		}
		if m.Program != "" {
			asked++
		}
	}
	if asked == 0 {
		t.Fatal("no pack skill asks codex for a cyber access program")
	}
}
