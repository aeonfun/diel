package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/scope"
	"github.com/aeonfun/aeon-next/internal/skill"
)

func TestStructuralFlags(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A skill that loads, and one whose entrypoint doubles its own directory.
	write("skills/good/skill.toml", "name = \"good\"\n")
	write("skills/good/SKILL.md", "# good\n")
	write("skills/bad/skill.toml", "name = \"bad\"\nentrypoint = \"bad/SKILL.md\"\n")
	write("skills/bad/SKILL.md", "# bad\n")

	cfg := &config.File{}
	cfg.WorkspaceDir = ws
	base := &skill.Skill{}

	ch := func(path, kind string) []scope.Change {
		return []scope.Change{{Path: path, Kind: kind, Allowed: true}}
	}

	if f := structuralFlags(cfg, base, ch("skills/good/skill.toml", "added"), nil); len(f) != 0 {
		t.Fatalf("good skill flagged: %v", f)
	}
	if f := structuralFlags(cfg, base, ch("skills/bad/skill.toml", "added"), nil); len(f) != 1 || !strings.Contains(f[0], "broken_skill_manifest") {
		t.Fatalf("bad skill: want broken_skill_manifest, got %v", f)
	}

	write("aeon.toml", "version = 1\n[skills.x.vars]\nq = \"z\"\n")
	if f := structuralFlags(cfg, base, ch("aeon.toml", "modified"), nil); len(f) != 1 || !strings.Contains(f[0], "invalid_config") {
		t.Fatalf("invalid config: want invalid_config, got %v", f)
	}
	write("aeon.toml", "version = 1\n[skills.digest]\nvar = \"x\"\n")
	if f := structuralFlags(cfg, base, ch("aeon.toml", "modified"), nil); len(f) != 0 {
		t.Fatalf("valid config flagged: %v", f)
	}

	// A computer-use skill that made no mcp tool call fabricated its work.
	cu := &skill.Skill{Capabilities: []string{"computer_use"}}
	bashOnly := []byte(`{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"echo hi"}}` + "\n")
	if f := structuralFlags(cfg, cu, nil, bashOnly); len(f) != 1 || !strings.Contains(f[0], "required_tool_never_called") {
		t.Fatalf("cu no-mcp: want required_tool_never_called, got %v", f)
	}
	mcp := []byte(`{"type":"tool_execution_start","toolCallId":"c1","toolName":"mcp__browser_navigate","args":{"url":"x"}}` + "\n")
	if f := structuralFlags(cfg, cu, nil, mcp); len(f) != 0 {
		t.Fatalf("cu with mcp flagged: %v", f)
	}
	// A non computer-use skill with no tool calls is not flagged for tools.
	if f := structuralFlags(cfg, base, nil, bashOnly); len(f) != 0 {
		t.Fatalf("non-cu skill flagged for tools: %v", f)
	}
}
