package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/omp"
)

// Off a terminal the download prints a plain line at most every few seconds,
// and always the final one, so a log shows it moving without a line per chunk.
func TestFetchProgressThrottlesPlainLines(t *testing.T) {
	var buf bytes.Buffer
	p := newFetchProgress(&buf, false)
	now := time.Unix(0, 0)
	p.now = func() time.Time { return now }

	p.update(0, 200<<20)
	p.update(10<<20, 200<<20) // same instant: throttled
	now = now.Add(6 * time.Second)
	p.update(100<<20, 200<<20)
	p.update(200<<20, 200<<20) // final: always printed
	p.finish()

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 3:\n%s", len(lines), buf.String())
	}
	if !strings.Contains(lines[1], "100.0 MB of 200.0 MB (50%)") {
		t.Errorf("middle line = %q", lines[1])
	}
	if !strings.Contains(lines[2], "(100%)") {
		t.Errorf("last line = %q", lines[2])
	}
}

// On a terminal the line redraws in place and finish ends it with a newline.
func TestFetchProgressRedrawsOnTerminal(t *testing.T) {
	var buf bytes.Buffer
	p := newFetchProgress(&buf, true)
	p.update(1<<20, -1)
	p.finish()
	out := buf.String()
	if !strings.HasPrefix(out, "\r") || !strings.HasSuffix(out, "\n") || strings.Count(out, "\n") != 1 {
		t.Errorf("terminal output = %q, want one redrawn line ended by finish", out)
	}
	if strings.Contains(out, " of ") {
		t.Errorf("unknown total rendered a size: %q", out)
	}
}

// omp setup with the override names the version it found, not the pin, and
// warns when they differ.
func TestOMPSetupNamesOverrideVersion(t *testing.T) {
	t.Chdir(t.TempDir())
	fake := filepath.Join(t.TempDir(), "omp")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho omp 1.0.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(omp.PathEnv, fake)
	var code int
	stderr := ""
	_, stdout := captureStdout(t, func() int {
		code, stderr = captureStderr(t, func() int { return cmdOMP([]string{"setup"}) })
		return code
	})
	if code != 0 || !strings.Contains(stdout, "omp 1.0.0 ready at "+fake) || strings.Contains(stdout, omp.PinnedVersion) {
		t.Fatalf("exit %d, stdout %q", code, stdout)
	}
	if !strings.Contains(stderr, "pinned to") {
		t.Fatalf("no mismatch warning: %q", stderr)
	}
}
