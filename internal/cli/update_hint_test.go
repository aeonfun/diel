package cli

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/aeonfun/diel/internal/update"
)

// An update committed in place (`update --here`, then `update continue`) in
// a checkout whose origin is on GitHub has to be pushed for Actions to run
// it; elsewhere the next sync carries it.
func TestCommittedHintFollowsOrigin(t *testing.T) {
	ws := t.TempDir()
	if out, err := exec.Command("git", "-C", ws, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	rep := update.Report{To: "v0.2.0", Committed: true}
	if got := committedHint(rep, ws); !strings.Contains(got, "next sync") {
		t.Fatalf("no origin: %q", got)
	}
	if out, err := exec.Command("git", "-C", ws, "remote", "add", "origin", "https://github.com/o/r.git").CombinedOutput(); err != nil {
		t.Fatalf("git remote: %v %s", err, out)
	}
	got := committedHint(rep, ws)
	if !strings.Contains(got, "push") || !strings.Contains(got, "pull request") || strings.Contains(got, "diel sync") {
		t.Fatalf("github origin: %q", got)
	}
}

// An update that stopped on conflicts exits non-zero, like one that failed:
// a script chaining `diel update --here && git push` must not push the
// conflict markers.
func TestUpdateExitOnConflicts(t *testing.T) {
	if rc := updateExit(update.Report{Pending: true, Conflicts: []string{"AGENTS.md"}}, nil); rc != 1 {
		t.Fatalf("stopped on conflicts: rc %d", rc)
	}
	if rc := updateExit(update.Report{Committed: true}, nil); rc != 0 {
		t.Fatalf("committed: rc %d", rc)
	}
	if rc := updateExit(update.Report{PR: "https://github.com/o/r/pull/1", Conflicts: []string{"AGENTS.md"}}, nil); rc != 0 {
		t.Fatalf("draft PR: rc %d", rc)
	}
}
