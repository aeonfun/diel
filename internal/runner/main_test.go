//go:build !live

package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/aeonfun/aeon-next/internal/nested"
	"github.com/aeonfun/aeon-next/internal/sandbox"
)

// TestMain points HOME and TMPDIR at throwaway directories for the whole package so no
// unit test reaches the operator's real ~/.omp. Run redaction discovers OMP
// profile vaults under HOME (omp.RedactionValues) and reads them with sqlite3,
// so an unisolated `go test` on a dev machine would query real credentials.
// Tests that need a specific HOME still override it with t.Setenv. The live
// suite (build tag live) is excluded: it runs against the real aeon
// profile on purpose.
func TestMain(m *testing.M) {
	os.Exit(runIsolated(m))
}

func runIsolated(m *testing.M) int {
	home, err := os.MkdirTemp("", "aeon-runner-test-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "runner tests: create isolated HOME:", err)
		return 1
	}
	defer os.RemoveAll(home)
	if err := os.Setenv("HOME", home); err != nil {
		fmt.Fprintln(os.Stderr, "runner tests: set HOME:", err)
		return 1
	}
	// The isolated omp $HOME lives under os.TempDir(). Left at the real
	// TMPDIR, a test's fake HOME would re-point the operator's shared view
	// (aeon-omp-home/<profile>) at a dir deleted when the test ends.
	tmp, err := os.MkdirTemp("", "aeon-runner-test-tmp-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "runner tests: create TMPDIR:", err)
		return 1
	}
	defer os.RemoveAll(tmp)
	// A test run from inside a skill's shell (a scanner running this repo's
	// tests) must not report its fake runs to that skill's run.
	_ = os.Unsetenv(nested.EnvFile)
	_ = os.Unsetenv(nested.EnvMaxCost)
	if err := os.Setenv("TMPDIR", tmp); err != nil {
		fmt.Fprintln(os.Stderr, "runner tests: set TMPDIR:", err)
		return 1
	}
	// A push into a test's bare origin runs receive-pack there, and git drops
	// `-c` settings when it crosses into another repo, so its auto gc can
	// still be writing objects/ when t.TempDir cleanup runs ("directory not
	// empty"). Global config does reach it, and survives a test's own HOME.
	gitcfg := filepath.Join(home, "gitconfig")
	if err := os.WriteFile(gitcfg, []byte("[gc]\n\tauto = 0\n[maintenance]\n\tauto = false\n[receive]\n\tautogc = false\n"), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "runner tests: write git config:", err)
		return 1
	}
	if err := os.Setenv("GIT_CONFIG_GLOBAL", gitcfg); err != nil {
		fmt.Fprintln(os.Stderr, "runner tests: set GIT_CONFIG_GLOBAL:", err)
		return 1
	}
	// The same runs on every OS: the outbound-off default sandbox
	// (config.SandboxDefaultApplies) stays off unless a test pins
	// sandbox-exec present, as the sandbox tests do.
	sandbox.ExecAvailable = func() bool { return false }
	return m.Run()
}
