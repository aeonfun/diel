package pack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// repo-radar ships without an MCP server. A dotted web.fetch declaration is
// therefore converted to mcp__web_fetch and rejected before the agent starts.
func TestRepoRadarUsesBuiltinWebSearch(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "examples", "security", "skills", "repo-radar", "skill.toml"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	if !strings.Contains(body, `"web_search"`) {
		t.Error("repo-radar does not declare the built-in web_search tool")
	}
	if strings.Contains(body, `"web.fetch"`) {
		t.Error("repo-radar still declares an unconfigured web MCP tool")
	}
}
