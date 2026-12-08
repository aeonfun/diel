package runner

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scope"
)

// TestScoreArtifactsIncludesCurrentRunLog pins the ordering between the scope
// diff and Aeon Next's own run-log append. The append happens after changes is
// captured, so the current log is not itself a scope change; scoreArtifacts
// must still hand its current on-disk contents to the scorer.
func TestScoreArtifactsIncludesCurrentRunLog(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	logPath := filepath.Join(root, "memory", "logs", "2026-09-21.md")
	mustWrite(t, logPath, "### prior-skill\n- run_id: run_prior\n"+strings.Repeat("old log entry\n", 200))
	mustWrite(t, filepath.Join(root, "output", "fear-divergence", "latest.md"), "Logged FEAR_DIVERGENCE_SKIP\n")

	// This is the scope diff captured before the engine appends its own entry.
	changes := []scope.Change{
		{Path: "output/fear-divergence/latest.md", Kind: "added", Allowed: true},
	}
	runID := "run_20260921T092435Z_fear-divergence_a51ce7"
	if err := appendFile(logPath, ledger.EngineLogEntry("fear-divergence", runID, "completed")); err != nil {
		t.Fatal(err)
	}

	arts := scoreArtifacts(root, scope.Snapshot{}, changes, nil, logPath)
	for _, a := range arts {
		if a.Path == "memory/logs/2026-09-21.md" &&
			strings.Contains(a.Content, "### fear-divergence") &&
			strings.Contains(a.Content, runID) {
			return
		}
	}
	t.Fatalf("current run log entry missing from scorer artifacts: %+v", arts)
}

// TestScoreArtifactsIncludesOutputAndMemory pins issue #216: scoreArtifacts
// previously reused the proposal path, whose scope.IsMutation filter is
// deliberately restricted to the self-evolution proposal paths (aeon.toml,
// AGENTS.md, STRATEGY.md, soul/, skills/) and excludes output/ and memory/ -
// so an ordinary skill's actual written deliverable never reached the
// scorer. scoreArtifacts must see every allowed write, not just
// proposal-worthy ones.
func TestScoreArtifactsIncludesOutputAndMemory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "output", "changelog", "latest.md"), "# Changelog\n\n- real entry\n")
	mustWrite(t, filepath.Join(root, "memory", "skills", "changelog", "latest.md"), "# Changelog\n\n- real entry\n")

	changes := []scope.Change{
		{Path: "output/changelog/latest.md", Kind: "added", Allowed: true},
		{Path: "memory/skills/changelog/latest.md", Kind: "added", Allowed: true},
	}
	arts := scoreArtifacts(root, scope.Snapshot{}, changes, nil, "")
	if len(arts) != 2 {
		t.Fatalf("want 2 artifacts (output/ and memory/ writes), got %d: %+v", len(arts), arts)
	}
	byPath := map[string]string{}
	for _, a := range arts {
		byPath[a.Path] = a.Content
	}
	for _, p := range []string{"output/changelog/latest.md", "memory/skills/changelog/latest.md"} {
		if byPath[p] != "# Changelog\n\n- real entry\n" {
			t.Fatalf("artifact %s missing or wrong content: %+v", p, arts)
		}
	}
}

// TestScoreArtifactsSkipsUnallowedChanges: a change the scope diff marked
// disallowed (and which scope.Revert will undo) must never reach the scorer
// as if it were a legitimate written deliverable.
func TestScoreArtifactsSkipsUnallowedChanges(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "elsewhere", "leak.md"), "should not be scored")
	changes := []scope.Change{
		{Path: "elsewhere/leak.md", Kind: "added", Allowed: false},
	}
	if arts := scoreArtifacts(root, scope.Snapshot{}, changes, nil, ""); len(arts) != 0 {
		t.Fatalf("disallowed change must not become a scorer artifact: %+v", arts)
	}
}

// TestCollectMutationsStillExcludesOutputAndMemory guards the other half of
// #216's fix: the self-evolution proposal path must keep its narrower
// scope.IsMutation filter - an ordinary skill's output/
// memory write must never be treated as a self-modification proposal, under a
// narrow scope or a broad one (#335 flips the rule only outside those trees).
func TestCollectMutationsStillExcludesOutputAndMemory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "output", "digest", "latest.md"), "not a proposal")
	mustWrite(t, filepath.Join(root, "memory", "pvr-log.json"), "{}")
	changes := []scope.Change{
		{Path: "output/digest/latest.md", Kind: "added", Allowed: true},
		{Path: "memory/pvr-log.json", Kind: "added", Allowed: true},
	}
	for _, ws := range []string{"own-memory", "workspace", "external", "computer-use"} {
		filter := scope.MutationFilter(ws, scope.Allowed(ws, "digest", "run_1"))
		muts, err := collectChangedFiles(root, scope.Snapshot{}, changes, filter)
		if err != nil {
			t.Fatal(err)
		}
		if len(muts) != 0 {
			t.Fatalf("%s: collectChangedFiles must still exclude output/ and memory/: %+v", ws, muts)
		}
	}
}

// TestCollectMutationsIncludesGoSource pins #335: a workspace-scoped skill can
// edit any path in the checkout, so those edits must enter the proposal
// pipeline instead of surviving as unreviewed dirty-tree changes.
func TestCollectMutationsIncludesGoSource(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	paths := []string{
		"cmd/aeon/main.go",
		"internal/runner/runner.go",
	}
	changes := make([]scope.Change, 0, len(paths))
	for _, path := range paths {
		mustWrite(t, filepath.Join(root, filepath.FromSlash(path)), "package changed\n")
		changes = append(changes, scope.Change{Path: path, Kind: "modified", Allowed: true})
	}

	muts, err := collectChangedFiles(root, scope.Snapshot{}, changes, scope.MutationFilter("workspace", scope.Allowed("workspace", "coder", "run_1")))
	if err != nil {
		t.Fatal(err)
	}
	if len(muts) != len(paths) {
		t.Fatalf("collectChangedFiles returned %d source edits, want %d: %+v", len(muts), len(paths), muts)
	}
	for i, path := range paths {
		if muts[i].Path != path {
			t.Errorf("mutation %d path = %q, want %q", i, muts[i].Path, path)
		}
	}
}

// TestScoreArtifactsIncludeIdenticalRewrites: a second heartbeat on the same
// day rewrote output/heartbeat/status.txt with the same bytes. The scope diff
// has no change for it, so the scorer flagged it missing from the ground
// truth. A file the run's write or edit call wrote successfully, inside its
// scope, now counts; a failed call, an out-of-scope path and a path the diff
// already carries do not add an entry.
func TestScoreArtifactsIncludeIdenticalRewrites(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "output", "heartbeat", "status.txt"), "HEARTBEAT_OK\n")
	mustWrite(t, filepath.Join(root, "output", "heartbeat", "latest.md"), "ok\n")
	mustWrite(t, filepath.Join(root, "memory", "skills", "heartbeat", "state.json"), "{}\n")
	mustWrite(t, filepath.Join(root, "STRATEGY.md"), "strategy\n")
	raw := strings.Join([]string{
		`{"type":"tool_execution_start","toolCallId":"1","toolName":"write","args":{"path":"` + filepath.Join(root, "output", "heartbeat", "status.txt") + `","content":"HEARTBEAT_OK\n"}}`,
		`{"type":"tool_execution_end","toolCallId":"1","result":{"content":[{"type":"text","text":"wrote"}]}}`,
		`{"type":"tool_execution_start","toolCallId":"2","toolName":"edit","args":{"path":"memory/skills/heartbeat/state.json"}}`,
		`{"type":"tool_execution_end","toolCallId":"2","isError":true,"result":"no match"}`,
		`{"type":"tool_execution_start","toolCallId":"3","toolName":"write","args":{"path":"STRATEGY.md"}}`,
		`{"type":"tool_execution_end","toolCallId":"3","result":"wrote"}`,
		`{"type":"tool_execution_start","toolCallId":"4","toolName":"write","args":{"path":"output/heartbeat/latest.md"}}`,
		`{"type":"tool_execution_end","toolCallId":"4","result":"wrote"}`,
	}, "\n")
	allow := scope.Allowed("own-memory", "heartbeat", "run_x")
	changes := []scope.Change{{Path: "output/heartbeat/latest.md", Kind: "modified", Allowed: true}}

	got := rewrittenFiles(root, []byte(raw), allow, changes)
	if len(got) != 1 || got[0].Path != "output/heartbeat/status.txt" || string(got[0].Bytes) != "HEARTBEAT_OK\n" {
		t.Fatalf("rewritten = %+v, want only the identical status.txt rewrite", got)
	}
	arts := scoreArtifacts(root, scope.Snapshot{}, changes, nil, "", got...)
	found := false
	for _, a := range arts {
		if a.Path == "output/heartbeat/status.txt" && strings.Contains(a.Content, "HEARTBEAT_OK") {
			found = true
		}
	}
	if !found {
		t.Fatalf("status.txt missing from the scorer ground truth: %+v", arts)
	}
}
