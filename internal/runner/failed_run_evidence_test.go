package runner

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// A run that called a tool and then failed before it could finish keeps the
// tool call in its ledger event, stays a terminal failure, and is never picked
// up for automatic re-dispatch. This is the invariant that lets an operator see
// what a torn computer-use run did to external state without the engine silently
// repeating a non-idempotent action. The event is the only authoritative
// record of what the run did, so the trace must survive the failure.
func TestFailedRunKeepsToolEvidenceAndStaysTerminal(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}

	// A single side-effecting tool call, then omp exits non-zero with its partial
	// stream kept - the shape of a run that typed into a live form and then died.
	jsonl := `{"type":"tool_execution_start","toolName":"mcp__browser_use_browser_type","toolCallId":"c1","args":{"text":"x"}}` + "\n"
	fake := &fakeOMP{
		err:      fmt.Errorf("omp exit 1 (partial result kept): exit status 1"),
		rawJSONL: []byte(jsonl),
	}
	now := time.Date(2026, 10, 14, 3, 0, 0, 0, time.UTC)
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return now },
	})
	if err == nil {
		t.Fatal("a failed omp run must return its error")
	}
	if rec == nil {
		t.Fatal("no record")
	}

	// Terminal failure, not a fabricated success, and nothing graded: the score
	// is skipped because the run produced no trustworthy result, not scored low.
	if rec.Status != ledger.StatusCompleted {
		t.Fatalf("status = %q, want completed", rec.Status)
	}
	if rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatal("skill_success must be false on a failed run")
	}
	if rec.ScoreStatus != ledger.ScoreSkipped {
		t.Fatalf("score_status = %q, want skipped", rec.ScoreStatus)
	}

	// The side-effecting tool call survives in the event, so a torn run stays
	// auditable - this is the only committed record that the action happened.
	if !hasToolCall(rec.ToolCalls, "mcp__browser_use_browser_type") {
		t.Fatalf("tool trace dropped on a failed run; the side effect is unauditable: %+v", rec.ToolCalls)
	}

	// The authoritative record is the persisted event, not the returned struct.
	store := ledger.New(root)
	onDisk, err := store.Load(rec.ID)
	if err != nil {
		t.Fatalf("event not persisted: %v", err)
	}
	if !hasToolCall(onDisk.ToolCalls, "mcp__browser_use_browser_type") {
		t.Fatalf("persisted event lost the tool trace: %+v", onDisk.ToolCalls)
	}

	// Recovery must not silently repeat the action: a completed-failed run is
	// terminal, so the stuck reconciler leaves it alone and queues no retry. The
	// only way to run it again is an explicit, operator-confirmed resume. The
	// ledger stamps UpdatedAt with the wall clock, so reconcile against the wall
	// clock too; a fixed date would put the record in the future and skip it for
	// the wrong reason.
	lost, partial, retries, err := ReconcileStuck(cfg, store, time.Now().UTC().Add(2*time.Hour), 45*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if lost != 0 || partial != 0 || len(retries) != 0 {
		t.Fatalf("a completed-failed run must not be reconciled or re-dispatched; got lost=%d partial=%d retries=%+v", lost, partial, retries)
	}
	after, err := store.Load(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != ledger.StatusCompleted || after.SkillSuccess == nil || *after.SkillSuccess {
		t.Fatalf("reconcile changed a terminal failure: status=%q success=%v", after.Status, after.SkillSuccess)
	}
}

func hasToolCall(calls []ledger.ToolStat, name string) bool {
	for _, c := range calls {
		if c.Name == name {
			return true
		}
	}
	return false
}
