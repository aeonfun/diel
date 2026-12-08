package cli

import (
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/runner"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// TestDelegateParentDefaultsToCallingRun: the system prompt names `aeon
// delegate <skill>` without a run id so it stays cacheable, so inside a run the
// parent comes from RunIDEnv and then goes through the same parent checks as a
// named one. Outside a run it is still required.
func TestDelegateParentDefaultsToCallingRun(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.Init(dir, true); err != nil {
		t.Fatal(err)
	}
	chdir(t, dir)

	t.Setenv(runner.RunIDEnv, "")
	code, stderr := captureStderr(t, func() int { return cmdDelegate([]string{"heartbeat"}) })
	if code != 2 || !strings.Contains(stderr, "needs --parent") {
		t.Fatalf("outside a run: exit %d, stderr %q, want the --parent usage error", code, stderr)
	}

	t.Setenv(runner.RunIDEnv, "run_20261007T000000Z_monolith_abc123")
	code, stderr = captureStderr(t, func() int { return cmdDelegate([]string{"heartbeat"}) })
	if code != 1 || !strings.Contains(stderr, "parent run run_20261007T000000Z_monolith_abc123") {
		t.Fatalf("inside a run: exit %d, stderr %q, want the env run checked as parent", code, stderr)
	}
}
