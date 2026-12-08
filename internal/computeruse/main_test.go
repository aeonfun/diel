package computeruse

import (
	"fmt"
	"os"
	"testing"
)

// TestMain points HOME at a throwaway dir for the whole package: the
// computer-use emergency stop lives under the per-user config dir
// (daemon.EnvDir), so a test that engages it must never reach the operator's.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "aeon-computeruse-test-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "computeruse tests: create isolated HOME:", err)
		os.Exit(1)
	}
	_ = os.Setenv("HOME", home)
	_ = os.Unsetenv("XDG_CONFIG_HOME")
	code := m.Run()
	_ = os.RemoveAll(home)
	os.Exit(code)
}
