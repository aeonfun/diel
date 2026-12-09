package cli

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/update"
)

// An update committed in place (`update --here`, then `update continue`) in
// a checkout whose origin is on GitHub has to be pushed for Actions to run
// it; elsewhere the next sync carries it.
func TestCommittedHintFollowsOrigin(t *testing.T) {
	ws := t.TempDir()
	if out, err := exec.Command("git", "-C", ws, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	rep := update.Report{To: "v0.7.3", Committed: true}
	if got := committedHint(rep, ws); !strings.Contains(got, "next sync") {
		t.Fatalf("no origin: %q", got)
	}
	if out, err := exec.Command("git", "-C", ws, "remote", "add", "origin", "https://github.com/o/r.git").CombinedOutput(); err != nil {
		t.Fatalf("git remote: %v %s", err, out)
	}
	got := committedHint(rep, ws)
	if !strings.Contains(got, "push") || !strings.Contains(got, "pull request") || strings.Contains(got, "aeon sync") {
		t.Fatalf("github origin: %q", got)
	}
}
