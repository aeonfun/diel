package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aeonfun/aeon-next/internal/daemon"
)

func chdir(t *testing.T, dir string) {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })
}

// TestDaemonHelpHasNoSideEffects pins that a help flag prints usage and returns
// 0 without reaching the install path. The check runs from a directory with no
// aeon.toml: if --help did not short-circuit, cmdDaemon would fall through to
// loadCfg and exit non-zero, so a clean exit here proves nothing was installed.
func TestDaemonHelpHasNoSideEffects(t *testing.T) {
	dir := t.TempDir()
	chdir(t, dir)

	for _, args := range [][]string{
		{"--help"},
		{"-h"},
		{"help"},
		{"install", "--help"},
		{"install", "--no-load", "--help"},
	} {
		if code := cmdDaemon(args); code != 0 {
			t.Fatalf("daemon %v: exit %d, want 0", args, code)
		}
	}

	if _, err := os.Stat(daemon.EnvPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("daemon env file exists after --help: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".aeon", "checkout")); !os.IsNotExist(err) {
		t.Fatalf("daemon checkout exists after --help: %v", err)
	}
}

// TestDaemonInstallWithoutHelpProceeds is the negative control: the same
// config-less directory, without --help, must not exit 0 - otherwise the test
// above would pass even if the help scan did nothing.
func TestDaemonInstallWithoutHelpProceeds(t *testing.T) {
	chdir(t, t.TempDir())
	if code := cmdDaemon([]string{"install"}); code == 0 {
		t.Fatal("daemon install with no config exited 0, want non-zero")
	}
}
