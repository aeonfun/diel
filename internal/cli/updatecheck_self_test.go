package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/update"
)

// TestUpdateCheckReportsAStaleBinary: after an update PR merged, the workspace
// pins the newest release but this machine's release binary is still the old
// one. update check said "up to date: v0.2.0"; it now reports the binary the
// way update --dry-run does.
func TestUpdateCheckReportsAStaleBinary(t *testing.T) {
	orig := selfBinary
	t.Cleanup(func() { selfBinary = orig })
	st := update.Status{Repo: "o/r", Channel: "stable", Current: "v0.2.0", CurrentFrom: "pin", Latest: "v0.2.0"}

	selfBinary = func() (string, string) { return "/home/u/.local/bin/aeon", "v0.1.0" }
	var b bytes.Buffer
	writeCheck(&b, st, false)
	out := b.String()
	if strings.HasPrefix(out, "up to date") {
		t.Fatalf("a stale binary reported as up to date:\n%s", out)
	}
	if !strings.Contains(out, "this machine's binary: v0.1.0 -> v0.2.0 (/home/u/.local/bin/aeon)") {
		t.Fatalf("stale binary not reported:\n%s", out)
	}
	// --quiet still says so: the binary is something to act on.
	b.Reset()
	writeCheck(&b, st, true)
	if !strings.Contains(b.String(), "this machine's binary") {
		t.Fatalf("quiet check hid the stale binary:\n%s", b.String())
	}

	// The binary on the latest release, or not a release install: up to date.
	for _, self := range [][2]string{{"/home/u/.local/bin/aeon", "v0.2.0"}, {"", "v0.1.0"}} {
		selfBinary = func() (string, string) { return self[0], self[1] }
		b.Reset()
		writeCheck(&b, st, false)
		if !strings.HasPrefix(b.String(), "up to date: v0.2.0") || strings.Contains(b.String(), "binary") {
			t.Fatalf("binary %v: %q", self, b.String())
		}
	}
}
