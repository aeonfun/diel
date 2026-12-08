package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
)

// TestInitRejectsUnknownProvider: `init --provider bogusprov` scaffolded a
// workspace whose first heartbeat failed with "no model for requested tier".
// It now fails before writing anything and lists the providers it knows.
func TestInitRejectsUnknownProvider(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ws")
	code, stderr := captureStderr(t, func() int {
		return cmdInit([]string{"--no-interactive", "--provider", "bogusprov", dir})
	})
	if code != 2 || !strings.Contains(stderr, `unknown provider "bogusprov"`) || !strings.Contains(stderr, "anthropic") || !strings.Contains(stderr, "aeon auth providers") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("a rejected init wrote %s: %v", dir, err)
	}
	// An alias still resolves.
	code, stderr = captureStderr(t, func() int {
		return cmdInit([]string{"--no-interactive", "--provider", "claude", dir})
	})
	if code != 0 {
		t.Fatalf("init --provider claude: exit %d, %s", code, stderr)
	}
}

// A second init without --force keeps every file; it used to print the
// "initialized" banner of a fresh workspace.
func TestInitExistingSaysKept(t *testing.T) {
	isolateHome(t)
	noTerminal(t)
	dir := filepath.Join(t.TempDir(), "ws")
	if code, out := captureStdout(t, func() int { return cmdInit([]string{"--no-interactive", dir}) }); code != 0 || !strings.Contains(out, "initialized Aeon Next") {
		t.Fatalf("first init: exit %d\n%s", code, out)
	}
	code, out := captureStdout(t, func() int { return cmdInit([]string{"--no-interactive", dir}) })
	if code != 0 || strings.Contains(out, "initialized Aeon Next") || !strings.Contains(out, "already in "+dir+": kept your files") {
		t.Fatalf("second init: exit %d\n%s", code, out)
	}
}

// init --provider claude used to write provider = "claude" into aeon.toml, a
// name the rest of the config does not use; it writes the id now.
func TestInitProviderAliasWritesID(t *testing.T) {
	isolateHome(t)
	noTerminal(t)
	dir := filepath.Join(t.TempDir(), "ws")
	if code, out := captureStdout(t, func() int { return cmdInit([]string{"--provider", "claude", dir}) }); code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OMP.Provider != "anthropic" {
		t.Fatalf("[omp] provider = %q, want anthropic", cfg.OMP.Provider)
	}
}
