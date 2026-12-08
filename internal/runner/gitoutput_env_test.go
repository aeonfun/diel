package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestGitOutputGetsHelperEnvOnly: gitOutput is a helper git the engine starts
// (shadow-run excludes) while a skill may be running, so like the other
// helpers since #779 it gets the base env only, never the engine's
// credentials. A fake git on PATH records the env it was given.
func TestGitOutputGetsHelperEnvOnly(t *testing.T) {
	dir := t.TempDir()
	dump := filepath.Join(dir, "env.txt")
	script := "#!/bin/sh\nenv > '" + dump + "'\necho ok\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	secrets := map[string]string{
		"TELEGRAM_BOT_TOKEN":    "123456:telegram-secret-value",
		"ANTHROPIC_OAUTH_TOKEN": "sk-ant-oat-secret-value",
		"GH_TOKEN":              "gho_operator_login_secret",
		"GH_GLOBAL":             "ghp_fleet_pat_secret",
	}
	for k, v := range secrets {
		t.Setenv(k, v)
	}
	out, err := gitOutput(dir, "rev-parse", "--show-prefix")
	if err != nil || out != "ok" {
		t.Fatalf("gitOutput = %q, %v", out, err)
	}
	raw, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range secrets {
		if strings.Contains(string(raw), v) {
			t.Errorf("git helper got %s", k)
		}
	}
}
