package pack

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// The default openai-codex top and standard models lack codex's daybreak_blue
// cyber access, so codex refuses security work on them (code=cyber_policy).
// Every security and crypto skill on those tiers carries an openai-codex model
// hint, and each hint is a model the pinned omp lists.
func TestSecurityPacksHintACodexCyberModel(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "config", "testdata", "omp-models.txt"))
	if err != nil {
		t.Fatal(err)
	}
	catalog := strings.Split(string(raw), "\n")
	for _, p := range []string{"security", "crypto"} {
		root := filepath.Join("..", "..", "examples", p)
		ents, err := os.ReadDir(filepath.Join(root, "skills"))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			sk, err := skill.Load(root, e.Name(), config.SkillConfig{})
			if err != nil {
				t.Fatal(err)
			}
			hint := sk.ModelHints["openai-codex"]
			if hint != "" && !slices.Contains(catalog, hint) {
				t.Errorf("%s/%s: model hint %q is not in the pinned omp catalog", p, sk.Name, hint)
			}
			if sk.Model != "small" && hint == "" {
				t.Errorf("%s/%s runs on the %s tier with no openai-codex model hint", p, sk.Name, sk.Model)
			}
		}
	}
}
