package pack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sc-audit installs npm-managed Solidity dependencies on the disposable Actions
// runner only, and never runs their lifecycle scripts.
func TestScAuditNodeDepsInstallIgnoresScripts(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "examples", "crypto", "skills", "sc-audit", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, want := range []string{
		"`timeout 300 npm ci --ignore-scripts`",
		"`node-deps-missing`",
		"Never install anywhere else, and never without `--ignore-scripts`.",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("sc-audit SKILL.md lacks %q", want)
		}
	}
	for _, line := range strings.Split(body, "`") {
		if strings.Contains(line, "install") && strings.HasPrefix(line, "timeout 300 ") && !strings.Contains(line, "--ignore-scripts") {
			t.Fatalf("install command without --ignore-scripts: %q", line)
		}
	}
}
