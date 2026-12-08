package runner

import (
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
)

// TestUnbackedMCPTools covers the path to omp's opaque "Unknown tools" where a
// declared MCP tool names a server not started for the run (out of executor
// scope or not configured): it must be reported up front, not handed to omp.
// Built-in tools and tools on a started server are left alone.
func TestUnbackedMCPTools(t *testing.T) {
	t.Parallel()
	cfg := &config.File{}
	cfg.Tools.Servers = []config.ToolServer{{Name: "browser_use", Command: "x", Capability: "computer_use"}}
	started := cfg.Tools.Servers
	var none []config.ToolServer

	// Started server: built-ins and its own tools pass; nothing is flagged.
	if bad := unbackedMCPTools(cfg, []string{"read", "write", "browser_use.browser_navigate", "mcp__browser_use_browser_navigate"}, started); len(bad) != 0 {
		t.Fatalf("started-server tools must not be flagged, got %v", bad)
	}

	// Configured server, not started (out of executor scope): flagged, in each
	// of the three forms the tool can take.
	for _, tool := range []string{"browser_use.browser_navigate", "mcp__browser_use_browser_navigate", "browser_use"} {
		if bad := unbackedMCPTools(cfg, []string{"read", tool}, none); strings.Join(bad, ",") != tool {
			t.Fatalf("unbacked %q must be flagged alone, got %v", tool, bad)
		}
	}

	// A dotted or mcp__ tool whose server is not configured at all is also unbacked.
	for _, tool := range []string{"ghost.do", "mcp__ghost_do"} {
		if bad := unbackedMCPTools(cfg, []string{tool}, started); strings.Join(bad, ",") != tool {
			t.Fatalf("unconfigured-server tool %q must be flagged, got %v", tool, bad)
		}
	}

	// Pure built-ins with no servers configured are never flagged.
	if bad := unbackedMCPTools(&config.File{}, []string{"read", "bash", "web_search"}, none); len(bad) != 0 {
		t.Fatalf("built-ins must never be flagged, got %v", bad)
	}

	// A built-in whose first word matches a configured server that is not
	// started (a "web" server, the built-in web_search) is still a built-in.
	web := &config.File{}
	web.Tools.Servers = []config.ToolServer{{Name: "web", Command: "x"}}
	if bad := unbackedMCPTools(web, []string{"read", "web_search"}, web.ServersFor([]string{"read", "web_search"}, "")); len(bad) != 0 {
		t.Fatalf("built-in web_search must not be flagged by a configured web server, got %v", bad)
	}
}
