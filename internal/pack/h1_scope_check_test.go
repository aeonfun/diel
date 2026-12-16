package pack

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	toml "github.com/pelletier/go-toml/v2"
)

// h1-scope-check reads one public CSV export with plain curl. It gets no
// browser and no repository grant, so its capability must stay the read-only
// one and its tools must be a subset of the omp built-ins. Parse the manifest
// instead of string-matching, so a web_fetch or MCP tool cannot slip past.
func TestH1ScopeCheckIsPublicReadOnly(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "examples", "security", "skills", "h1-scope-check", "skill.toml"))
	if err != nil {
		t.Fatal(err)
	}
	var man struct {
		Capabilities []string `toml:"capabilities"`
		Tools        []string `toml:"tools"`
	}
	if err := toml.Unmarshal(raw, &man); err != nil {
		t.Fatalf("skill.toml does not parse: %v", err)
	}
	if !slices.Equal(man.Capabilities, []string{"public_web_read"}) {
		t.Errorf("capabilities = %v, want [public_web_read]", man.Capabilities)
	}
	allowed := []string{"bash", "read", "write"}
	for _, tool := range man.Tools {
		if !slices.Contains(allowed, tool) {
			t.Errorf("tool %q is not one of the read-only built-ins %v", tool, allowed)
		}
	}
}
