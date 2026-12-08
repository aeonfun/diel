package cli

import (
	"strings"
	"testing"
)

// TestMCPProxyRejectsCatalogWithoutFile: a --catalog with no file is an error,
// not a silent run without the catalog.
func TestMCPProxyRejectsCatalogWithoutFile(t *testing.T) {
	for _, args := range [][]string{
		{"proxy", "--catalog"},
		{"proxy", "--catalog", "--", "server"},
	} {
		code, stderr := captureStderr(t, func() int { return cmdMCP(args) })
		if code != 2 {
			t.Fatalf("mcp %v: exit = %d, want 2", args, code)
		}
		if !strings.Contains(stderr, "--catalog needs a value") {
			t.Fatalf("mcp %v: stderr = %q", args, stderr)
		}
	}
}
