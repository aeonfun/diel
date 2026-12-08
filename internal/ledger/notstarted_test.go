package ledger

import (
	"strings"
	"testing"
	"time"
)

// A run a gate refused before it started stays completed in the ledger (the
// cron reducer reads that), but shows as skipped with its reason.
func TestNotStartedShowsAsSkipped(t *testing.T) {
	refused := &Record{ID: "run_x", Skill: "heartbeat", Status: StatusCompleted, Error: "not signed in to any model provider"}
	if !NotStarted(refused) || DisplayStatus(refused) != StatusSkipped {
		t.Fatalf("refused run: NotStarted=%v status=%q", NotStarted(refused), DisplayStatus(refused))
	}
	out := Format(&TraceNode{Record: refused}, "run_x", false, "")
	if !strings.Contains(out, "[heartbeat] skipped") || !strings.Contains(out, "  not run: not signed in") {
		t.Fatalf("trace:\n%s", out)
	}

	dead := time.Now()
	started := &Record{ID: "run_y", Skill: "heartbeat", Status: StatusCompleted, Error: "boom", Deadline: &dead}
	if NotStarted(started) || DisplayStatus(started) != StatusCompleted {
		t.Fatal("a run that started is not skipped")
	}
	if out := Format(&TraceNode{Record: started}, "run_y", false, ""); !strings.Contains(out, "  error: boom") {
		t.Fatalf("trace:\n%s", out)
	}
	if NotStarted(&Record{Status: StatusCompleted}) || NotStarted(nil) {
		t.Fatal("a clean run without a reason is not a skip")
	}
}
