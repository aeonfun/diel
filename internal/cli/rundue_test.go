package cli

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"
)

// captureStderr redirects os.Stderr for the duration of fn so a test can
// assert on the actual message, not just the exit code - two different
// failures can share an exit code (2), and only the message proves which one
// fired.
func captureStderr(t *testing.T, fn func() int) (code int, stderr string) {
	t.Helper()
	orig := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	defer func() { os.Stderr = orig }()
	code = fn()
	_ = w.Close()
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	return code, buf.String()
}

// TestRunDueRejectsUnknownFlag pins #167: run-due used to silently accept and
// ignore any argument other than --no-git (a typo, --var, --no-score,
// --no-notify all passed through with no effect). It must now reject before
// touching config, the same way `run` already does.
func TestRunDueRejectsUnknownFlag(t *testing.T) {
	for _, bad := range []string{"--typo", "--no-score", "--no-notify", "--var"} {
		code, stderr := captureStderr(t, func() int { return cmdRunDue([]string{bad}) })
		if code != 2 {
			t.Fatalf("run-due %s: exit = %d, want 2", bad, code)
		}
		if !strings.Contains(stderr, "unknown flag "+bad) {
			t.Fatalf("run-due %s: stderr = %q, want it to name the flag", bad, stderr)
		}
	}
}

// TestRunDueAcceptsNoGitBeforeConfigLoad: the one supported flag must still
// work, and the rejection above must fire before loadCfg - proven here by a
// config-less directory failing on the missing config (exit 1, not the
// unknown-flag exit 2).
func TestRunDueAcceptsNoGitBeforeConfigLoad(t *testing.T) {
	chdir(t, t.TempDir())
	code, stderr := captureStderr(t, func() int { return cmdRunDue([]string{"--no-git"}) })
	if code != 1 {
		t.Fatalf("exit = %d, want 1 (missing config, not a flag rejection)", code)
	}
	if strings.Contains(stderr, "unknown flag") {
		t.Fatalf("--no-git must not be rejected: %q", stderr)
	}
}

// A contained run-event (injection-drill's event vector) must be able to skip
// the score and the notification like `run` does.
func TestRunEventAcceptsNoScoreAndNoNotify(t *testing.T) {
	t.Setenv("GITHUB_EVENT_NAME", "")
	code, stderr := captureStderr(t, func() int { return cmdRunEvent([]string{"--no-git", "--no-score", "--no-notify"}) })
	if code != 2 || !strings.Contains(stderr, "GITHUB_EVENT_NAME unset") {
		t.Fatalf("exit = %d, stderr = %q, want the event-name failure", code, stderr)
	}
}

// TestRunEventRejectsUnknownFlag pins the run-event half of #167.
func TestRunEventRejectsUnknownFlag(t *testing.T) {
	code, stderr := captureStderr(t, func() int { return cmdRunEvent([]string{"--typo"}) })
	if code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	if !strings.Contains(stderr, "unknown flag --typo") {
		t.Fatalf("stderr = %q, want it to name the flag", stderr)
	}
}

// TestRunEventAcceptsNoGitBeforeEventCheck: --no-git must still pass through;
// proven by reaching the (distinct) GITHUB_EVENT_NAME-unset failure rather
// than being rejected as an unknown flag.
func TestRunEventAcceptsNoGitBeforeEventCheck(t *testing.T) {
	t.Setenv("GITHUB_EVENT_NAME", "")
	code, stderr := captureStderr(t, func() int { return cmdRunEvent([]string{"--no-git"}) })
	if code != 2 {
		t.Fatalf("exit = %d, want 2 (GITHUB_EVENT_NAME unset)", code)
	}
	if !strings.Contains(stderr, "GITHUB_EVENT_NAME unset") {
		t.Fatalf("stderr = %q, want the event-name failure, not a flag rejection", stderr)
	}
	if strings.Contains(stderr, "unknown flag") {
		t.Fatalf("--no-git must not be rejected: %q", stderr)
	}
}
