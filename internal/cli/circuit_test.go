package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// `aeon circuit` lists failure streaks and which are paused; `circuit
// reset <skill>` ends one and leaves the marker a rebuild honours.
func TestCircuitStatusAndReset(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.Init(dir, true); err != nil {
		t.Fatal(err)
	}
	chdir(t, dir)
	code, out := captureStdout(t, func() int { return cmdCircuit(nil) })
	if code != 0 || !strings.Contains(out, "no skill has a failure streak") {
		t.Fatalf("empty: exit %d, %q", code, out)
	}

	store := ledger.New(dir)
	now := time.Now().UTC()
	for i := 0; i < 3; i++ {
		at := now.Add(time.Duration(i-3) * time.Minute)
		r := &ledger.Record{ID: "run_" + string(rune('a'+i)), Skill: "digest", TriggerKind: "schedule", Status: ledger.StatusCompleted, SkillSuccess: ledger.Bool(false), CreatedAt: at, CompletedAt: &at}
		if err := store.Save(r); err != nil {
			t.Fatal(err)
		}
		if err := store.TouchCron(r.Skill, r); err != nil {
			t.Fatal(err)
		}
	}
	code, out = captureStdout(t, func() int { return cmdCircuit([]string{"status"}) })
	if code != 0 || !strings.Contains(out, "digest: 3 failed in a row, paused until ") {
		t.Fatalf("status: exit %d, %q", code, out)
	}

	code, stderr := captureStderr(t, func() int { return cmdCircuit([]string{"reset"}) })
	if code != 2 || !strings.Contains(stderr, "circuit reset <skill>") {
		t.Fatalf("no skill: exit %d, %q", code, stderr)
	}
	code, out = captureStdout(t, func() int { return cmdCircuit([]string{"reset", "digest", "--no-git"}) })
	if code != 0 || !strings.Contains(out, "digest circuit reset") {
		t.Fatalf("reset: exit %d, %q", code, out)
	}
	if cron, _ := store.LoadCron(); cron["digest"].ConsecutiveFails != 0 {
		t.Fatalf("after reset: %+v", cron["digest"])
	}
	if err := store.RebuildCron(); err != nil {
		t.Fatal(err)
	}
	if cron, _ := store.LoadCron(); cron["digest"].ConsecutiveFails != 0 || cron["digest"].TotalFailures != 3 {
		t.Fatalf("after rebuild: %+v", cron["digest"])
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "memory", "events", "resets", "*_digest.json")); len(m) != 1 {
		t.Fatalf("reset markers = %v", m)
	}
	code, out = captureStdout(t, func() int { return cmdCircuit([]string{"reset", "digest", "--no-git"}) })
	if code != 0 || !strings.Contains(out, "digest has no failure streak") {
		t.Fatalf("second reset: exit %d, %q", code, out)
	}
	code, stderr = captureStderr(t, func() int { return cmdCircuit([]string{"reset", "nosuch", "--no-git"}) })
	if code == 0 || !strings.Contains(stderr, `unknown skill "nosuch"`) {
		t.Fatalf("unknown skill: exit %d, %q", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, ".aeon", "run.lock")); !os.IsNotExist(err) {
		t.Fatalf("the run lock was left held: %v", err)
	}
}
