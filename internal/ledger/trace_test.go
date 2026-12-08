package ledger

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBuildTraceWalksToRootAndNestsChildren(t *testing.T) {
	base := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	recs := []*Record{
		{ID: "root", Skill: "monolith", Status: StatusCompleted, TriggerKind: "schedule", TriggerRef: "monolith|slot", CreatedAt: base},
		{ID: "child1", Skill: "digest", Status: StatusCompleted, ParentRunID: "root", DelegatePerm: "run", TriggerKind: "delegate", CreatedAt: base.Add(time.Minute)},
		{ID: "child2", Skill: "github-monitor", Status: StatusCompleted, ParentRunID: "root", TriggerKind: "delegate", CreatedAt: base.Add(2 * time.Minute)},
		{ID: "grandchild", Skill: "changelog", Status: StatusCompleted, ParentRunID: "child1", TriggerKind: "delegate", CreatedAt: base.Add(3 * time.Minute)},
		{ID: "unrelated", Skill: "heartbeat", Status: StatusCompleted, CreatedAt: base},
	}
	// Ask for a deep node: trace must climb to root and surface the whole tree.
	root, target, err := BuildTrace(recs, "grandchild")
	if err != nil {
		t.Fatal(err)
	}
	if root.Record.ID != "root" {
		t.Fatalf("root = %s, want root", root.Record.ID)
	}
	if target.ID != "grandchild" {
		t.Fatalf("target = %s", target.ID)
	}
	if len(root.Children) != 2 {
		t.Fatalf("root children = %d, want 2", len(root.Children))
	}
	// Children are ordered by CreatedAt: child1 before child2.
	if root.Children[0].Record.ID != "child1" || root.Children[1].Record.ID != "child2" {
		t.Fatalf("child order %s, %s", root.Children[0].Record.ID, root.Children[1].Record.ID)
	}
	if len(root.Children[0].Children) != 1 || root.Children[0].Children[0].Record.ID != "grandchild" {
		t.Fatalf("grandchild not nested under child1")
	}
	out := Format(root, target.ID, true, "")
	if !strings.Contains(out, "grandchild [changelog] completed *") {
		t.Fatalf("target not marked in output:\n%s", out)
	}
	if !strings.Contains(out, "delegated by child1") {
		t.Fatalf("report missing delegate why-line:\n%s", out)
	}
	if !strings.Contains(out, "scheduled slot monolith|slot") {
		t.Fatalf("report missing schedule why-line:\n%s", out)
	}
}

func TestBuildTraceMissingRun(t *testing.T) {
	if _, _, err := BuildTrace(nil, "nope"); err == nil {
		t.Fatal("want error for missing run")
	}
}

func TestBuildTraceConnectsCheckpointResume(t *testing.T) {
	base := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	recs := []*Record{
		{ID: "run_partial", Skill: "scan", Status: StatusPartial, TriggerKind: "manual", CreatedAt: base},
		{ID: "run_resumed", Skill: "scan", Status: StatusCompleted, TriggerKind: "resume", TriggerRef: "run_partial", CreatedAt: base.Add(time.Minute)},
	}
	root, target, err := BuildTrace(recs, "run_resumed")
	if err != nil {
		t.Fatal(err)
	}
	if root.Record.ID != "run_partial" || target.ID != "run_resumed" || len(root.Children) != 1 || root.Children[0].Record.ID != "run_resumed" {
		t.Fatalf("resume trace root=%s target=%s children=%v", root.Record.ID, target.ID, root.Children)
	}
	if out := Format(root, target.ID, true, ""); !strings.Contains(out, "resumed from checkpoint on run_partial") {
		t.Fatalf("resume trace missing source:\n%s", out)
	}
}

func TestBuildTraceToleratesParentCycle(t *testing.T) {
	// A corrupt cycle in ParentRunID must not loop forever.
	recs := []*Record{
		{ID: "a", ParentRunID: "b"},
		{ID: "b", ParentRunID: "a"},
	}
	if _, _, err := BuildTrace(recs, "a"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestFormatShowsSnapshot: the report run-line surfaces the published commit
// (shortened) so an operator can rewind a run to its snapshot.
func TestFormatShowsSnapshot(t *testing.T) {
	rec := &Record{ID: "run_x", Skill: "digest", Status: StatusCompleted, TriggerKind: "manual", CommitSHA: "abcdef1234567890abcdef"}
	out := Format(&TraceNode{Record: rec}, "run_x", true, "")
	if !strings.Contains(out, "snapshot=abcdef1234") {
		t.Fatalf("report should show the shortened snapshot, got:\n%s", out)
	}
	// Without a report the run-line is omitted entirely, snapshot included.
	if plain := Format(&TraceNode{Record: rec}, "run_x", false, ""); strings.Contains(plain, "snapshot=") {
		t.Fatalf("non-report trace must not print run details, got:\n%s", plain)
	}
}

// TestFormatShowsToolsAndStripped: the report run-line surfaces the tool
// evidence (name*count) and any stripped capabilities.
func TestFormatShowsToolsAndStripped(t *testing.T) {
	rec := &Record{
		ID: "run_t", Skill: "browse", Status: StatusCompleted, TriggerKind: "manual",
		ToolCalls:    []ToolStat{{Name: "bash", Count: 3}, {Name: "web_fetch", Count: 1}},
		StrippedCaps: []string{"deploy"},
	}
	out := Format(&TraceNode{Record: rec}, "run_t", true, "")
	if !strings.Contains(out, "tools=bash*3,web_fetch") {
		t.Fatalf("report should show tool evidence, got:\n%s", out)
	}
	if !strings.Contains(out, "stripped=deploy") {
		t.Fatalf("report should show stripped capabilities, got:\n%s", out)
	}
}

// TestFormatSurfacesPerChannelReceipts: the report run-line reads the per-run
// notify.json the runner writes and surfaces each channel's outcome, so a mixed
// delivery (one ok, one failed) is no longer masked by the aggregate
// "delivered" status. An absent file (a skipped or no-notify run never writes
// one) falls back to the aggregate Record.Notify.
func TestFormatSurfacesPerChannelReceipts(t *testing.T) {
	ws := t.TempDir()
	rec := &Record{ID: "run_n", Skill: "digest", Status: StatusCompleted, TriggerKind: "manual", Notify: NotifyDelivered}
	dir := filepath.Join(ws, ".aeon", rec.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A mixed delivery: telegram delivered, slack failed. The aggregate the
	// runner records is still "delivered" (sent > 0) - exactly the masking this
	// fix removes.
	notify := `{"status":"delivered","receipts":{"telegram":"ok"},"errors":{"slack":"webhook 500"}}`
	if err := os.WriteFile(filepath.Join(dir, "notify.json"), []byte(notify), 0o644); err != nil {
		t.Fatal(err)
	}
	out := Format(&TraceNode{Record: rec}, rec.ID, true, ws)
	if !strings.Contains(out, "notify=telegram:ok,slack:failed") {
		t.Fatalf("report should surface per-channel receipts, got:\n%s", out)
	}

	// Absent file: a skipped/no-notify run never writes notify.json, so the line
	// falls back to the aggregate status the ledger holds.
	bare := &Record{ID: "run_s", Skill: "digest", Status: StatusCompleted, TriggerKind: "manual", Notify: NotifySkipped}
	plain := Format(&TraceNode{Record: bare}, bare.ID, true, ws)
	if !strings.Contains(plain, "notify=skipped") {
		t.Fatalf("absent notify.json should fall back to the aggregate, got:\n%s", plain)
	}
}

// TestWhyLine pins the human-readable trigger explanation for every trigger
// kind and its ref/permission fallbacks, plus the empty and unknown kinds.
func TestWhyLine(t *testing.T) {
	cases := []struct {
		rec  *Record
		want string
	}{
		{&Record{TriggerKind: "delegate", ParentRunID: "run_p", DelegatePerm: "run_action"}, "delegated by run_p (permission run_action)"},
		{&Record{TriggerKind: "delegate", TriggerRef: "run_ref"}, "delegated by run_ref (permission run)"}, // no parent, no perm
		{&Record{TriggerKind: "schedule", TriggerRef: "2026-09-04T08:00:00Z"}, "scheduled slot 2026-09-04T08:00:00Z"},
		{&Record{TriggerKind: "schedule"}, "scheduled"},
		{&Record{TriggerKind: "reactive", TriggerRef: "consecutive_fails >= 3"}, "reactive when consecutive_fails >= 3"},
		{&Record{TriggerKind: "reactive"}, "reactive condition"},
		{&Record{TriggerKind: "event", TriggerRef: "issues.opened"}, "github event issues.opened"},
		{&Record{TriggerKind: "event"}, "external event"},
		{&Record{TriggerKind: "resume", TriggerRef: "run_partial"}, "resumed from checkpoint on run_partial"},
		{&Record{TriggerKind: "resume"}, "resumed from checkpoint"},
		{&Record{TriggerKind: "manual"}, "manual run"},
		{&Record{TriggerKind: ""}, "unknown"},                                // empty normalizes to unknown
		{&Record{TriggerKind: "repository_dispatch"}, "repository_dispatch"}, // unknown kind passes through
	}
	for _, c := range cases {
		if got := whyLine(c.rec); got != c.want {
			t.Errorf("whyLine(%+v) = %q, want %q", c.rec, got, c.want)
		}
	}
}
