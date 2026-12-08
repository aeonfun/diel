package cli

import (
	"strings"
	"testing"
)

// TestReactRejectsBadVerdictFirst: `react <id> sideways` printed the run's
// whole record to stdout and only then failed. A bad verdict or pick is now a
// usage error before any lookup, with nothing on stdout.
func TestReactRejectsBadVerdictFirst(t *testing.T) {
	chdir(t, t.TempDir()) // no workspace: the check must not even need one
	for _, args := range [][]string{
		{"run_20261008T000000Z_heartbeat_abcdef", "sideways"},
		{"run_20261008T000000Z_heartbeat_abcdef", "up", "--pick", "c"},
	} {
		var stderr string
		code, stdout := captureStdout(t, func() int {
			c, e := captureStderr(t, func() int { return cmdReact(args) })
			stderr = e
			return c
		})
		if code != 2 || stdout != "" || !strings.Contains(stderr, "want") {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", args, code, stdout, stderr)
		}
	}
}
