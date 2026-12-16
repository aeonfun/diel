package cli

import (
	"strings"
	"testing"
)

// TestRunRejectsBadTimeout: --timeout takes a positive Go duration and is
// rejected before config load when missing, unparseable, or non-positive.
func TestRunRejectsBadTimeout(t *testing.T) {
	for _, args := range [][]string{
		{"x", "--timeout"},
		{"x", "--timeout", "ten"},
		{"x", "--timeout", "0s"},
		{"x", "--timeout", "-5m"},
		// omp's --max-time counts whole seconds: these reached it as "0s".
		{"x", "--timeout", "900ms"},
		{"x", "--timeout", "1ns"},
	} {
		code, stderr := captureStderr(t, func() int { return cmdRun(args) })
		if code != 2 {
			t.Fatalf("run %v: exit = %d, want 2", args, code)
		}
		if !strings.Contains(stderr, "--timeout") {
			t.Fatalf("run %v: stderr = %q, want it to name --timeout", args, stderr)
		}
	}
}

// TestRunAcceptsTimeoutBeforeConfigLoad: a valid --timeout (including one past
// the 120-minute default cap, which an explicit flag bypasses) parses and the
// run proceeds to the missing-config failure, not a flag rejection.
func TestRunAcceptsTimeoutBeforeConfigLoad(t *testing.T) {
	chdir(t, t.TempDir())
	code, stderr := captureStderr(t, func() int { return cmdRun([]string{"x", "--timeout", "10h"}) })
	if code != 1 {
		t.Fatalf("exit = %d, want 1 (missing config, not a flag rejection)", code)
	}
	if strings.Contains(stderr, "--timeout") || strings.Contains(stderr, "unknown flag") {
		t.Fatalf("--timeout 10h must not be rejected: %q", stderr)
	}
}

// A stray positional is an unexpected argument, not an "unknown flag";
// update --pr --here conflict instead of the last one winning.
func TestStrayArgAndUpdateModeConflict(t *testing.T) {
	for _, c := range []struct {
		run  func() int
		want string
	}{
		{func() int { return cmdRun([]string{"heartbeat", "extra"}) }, "unexpected argument extra"},
		{func() int { return cmdResume([]string{"run_x", "extra"}) }, "unexpected argument extra"},
		{func() int { return cmdUpdate([]string{"--pr", "--here"}) }, "--pr and --here conflict"},
	} {
		code, stderr := captureStderr(t, c.run)
		if code != 2 || !strings.Contains(stderr, c.want) || strings.Contains(stderr, "unknown flag") {
			t.Fatalf("exit %d, stderr %q, want %q", code, stderr, c.want)
		}
	}
}
