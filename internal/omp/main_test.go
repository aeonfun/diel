package omp

import (
	"fmt"
	"os"
	"testing"
)

// TestMain points HOME and TMPDIR at throwaway directories for the whole package so no
// test reaches the operator's real ~/.omp. Vault discovery (realOmpDir via
// os.UserHomeDir) reads every profile's agent.db with sqlite3, so an
// unisolated `go test` on a dev machine would query real credentials. Tests
// that need a specific HOME still override it with t.Setenv.
func TestMain(m *testing.M) {
	os.Exit(runIsolated(m))
}

func runIsolated(m *testing.M) int {
	home, err := os.MkdirTemp("", "diel-omp-test-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "omp tests: create isolated HOME:", err)
		return 1
	}
	defer os.RemoveAll(home)
	if err := os.Setenv("HOME", home); err != nil {
		fmt.Fprintln(os.Stderr, "omp tests: set HOME:", err)
		return 1
	}
	// The isolated omp $HOME lives under os.TempDir(). Left at the real
	// TMPDIR, a test's fake HOME would re-point the operator's shared view
	// (diel-omp-home/<profile>) at a dir deleted when the test ends.
	tmp, err := os.MkdirTemp("", "diel-omp-test-tmp-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "omp tests: create TMPDIR:", err)
		return 1
	}
	defer os.RemoveAll(tmp)
	if err := os.Setenv("TMPDIR", tmp); err != nil {
		fmt.Fprintln(os.Stderr, "omp tests: set TMPDIR:", err)
		return 1
	}
	return m.Run()
}
