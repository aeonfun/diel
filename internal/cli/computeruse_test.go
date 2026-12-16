package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestComputerUseProxySkipsGitHubCredentialDiscovery(t *testing.T) {
	binDir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "gh-called")
	gh := filepath.Join(binDir, "gh")
	script := "#!/bin/sh\nprintf called > \"$DIEL_GH_MARKER\"\nexit 1\n"
	if err := os.WriteFile(gh, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("DIEL_GH_MARKER", marker)
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GH_GLOBAL", "")

	if got := Main([]string{"computer-use", "proxy"}); got != 2 {
		t.Fatalf("Main(computer-use proxy) = %d, want 2 for missing proxy arguments", got)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("computer-use proxy invoked gh credential discovery before proxy dispatch")
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
