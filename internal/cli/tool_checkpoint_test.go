package cli

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/checkpoint"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

func TestRecordCheckpointRequiresRunningRunAndInScopeArtifact(t *testing.T) {
	ws := t.TempDir()
	mustWriteCheckpointFixture(t, ws)
	runID := "run_20260928T120000Z_probe_a1b2c3"
	store := ledger.New(ws)
	rec := &ledger.Record{ID: runID, Skill: "probe", Status: ledger.StatusRunning, CreatedAt: time.Now()}
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(ws, "output", "probe", "progress.json")
	if err := os.MkdirAll(filepath.Dir(artifact), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(artifact, []byte(`{"done":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	state, err := recordCheckpoint(ws, runID, "scan.complete", []string{"output/probe/progress.json"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if state.Sequence != 1 || state.Stage != "scan.complete" {
		t.Fatalf("checkpoint = %+v", state)
	}
	loaded, err := checkpoint.Load(ws, runID)
	if err != nil || loaded.Artifacts[0].Path != "output/probe/progress.json" || len(loaded.Artifacts[0].SHA256) != 64 {
		t.Fatalf("loaded checkpoint = %+v err=%v", loaded, err)
	}

	outside := filepath.Join(ws, "outside.txt")
	if err := os.WriteFile(outside, []byte("no"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := recordCheckpoint(ws, runID, "bad", []string{"outside.txt"}, now); err == nil || !strings.Contains(err.Error(), "outside the run write scope") {
		t.Fatalf("out-of-scope checkpoint error = %v", err)
	}

	rec.Status = ledger.StatusCompleted
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := recordCheckpoint(ws, runID, "late", nil, now); err == nil || !strings.Contains(err.Error(), "require a running skill") {
		t.Fatalf("settled checkpoint error = %v", err)
	}
}

func mustWriteCheckpointFixture(t *testing.T, ws string) {
	t.Helper()
	mustWriteCheckpointFixtureScope(t, ws, "own-memory")
}

func mustWriteCheckpointFixtureScope(t *testing.T, ws, writeScope string) {
	t.Helper()
	files := map[string]string{
		"aeon.toml": `version = 1
[skills.probe]
enabled = true
`,
		"skills/probe/skill.toml": `name = "probe"
entrypoint = "SKILL.md"
runtime = "any"
role = "worker"
risk = "low"
model = "small"
write_scope = "` + writeScope + `"
feedback_mode = "none"
capabilities = []
tools = ["read", "write"]
`,
		"skills/probe/SKILL.md": "# Probe\n",
	}
	for rel, body := range files {
		path := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// startCheckpointRun writes the fixture and a running ledger record for the
// probe skill, plus one in-scope artifact, and returns the run ID.
func startCheckpointRun(t *testing.T, ws, writeScope string) string {
	t.Helper()
	mustWriteCheckpointFixtureScope(t, ws, writeScope)
	runID := "run_20260928T120000Z_probe_a1b2c3"
	rec := &ledger.Record{ID: runID, Skill: "probe", Status: ledger.StatusRunning, CreatedAt: time.Now()}
	if err := ledger.New(ws).Save(rec); err != nil {
		t.Fatal(err)
	}
	writeCheckpointFile(t, ws, "output/probe/progress.json", `{"done":true}`)
	return runID
}

func writeCheckpointFile(t *testing.T, ws, rel, body string) {
	t.Helper()
	path := filepath.Join(ws, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A delegated child has its own run ID, so a running child no longer blocks its
// parent from recording a checkpoint. A crashed child left in running used to
// block the parent until the reconciler caught up.
func TestRecordCheckpointNotBlockedByRunningChild(t *testing.T) {
	ws := t.TempDir()
	parent := startCheckpointRun(t, ws, "own-memory")
	child := &ledger.Record{ID: "run_20260928T120100Z_probe_d4e5f6", Skill: "probe", Status: ledger.StatusRunning, ParentRunID: parent, CreatedAt: time.Now()}
	if err := ledger.New(ws).Save(child); err != nil {
		t.Fatal(err)
	}
	if _, err := recordCheckpoint(ws, parent, "scan.complete", []string{"output/probe/progress.json"}, time.Now()); err != nil {
		t.Fatalf("checkpoint refused while a child is running: %v", err)
	}
}

// AEON_RUN_ID is model-controlled. It is validated before it builds a
// ledger path, so a traversal never reads a file outside memory/events.
func TestRecordCheckpointValidatesRunIDFirst(t *testing.T) {
	ws := t.TempDir()
	mustWriteCheckpointFixture(t, ws)
	writeCheckpointFile(t, ws, "x.json", `{"id":"../../x","skill":"probe","status":"running"}`)
	_, err := recordCheckpoint(ws, "../../x", "scan.complete", []string{"output/probe/progress.json"}, time.Now())
	if err == nil || !strings.Contains(err.Error(), "invalid run id") {
		t.Fatalf("traversal run id error = %v, want invalid run id", err)
	}
}

// Even a broad scope cannot name engine state, credentials, the ledger or the
// agent's own config as a checkpoint artifact, directly or through a symlink.
func TestRecordCheckpointRefusesReservedArtifactsUnderBroadScope(t *testing.T) {
	ws := t.TempDir()
	runID := startCheckpointRun(t, ws, "workspace")
	writeCheckpointFile(t, ws, ".aeon/daemon.env", "TELEGRAM_BOT_TOKEN=x\n")
	writeCheckpointFile(t, ws, "notes/ok.md", "fine\n")
	if err := os.Symlink(filepath.Join(ws, ".aeon", "daemon.env"), filepath.Join(ws, "notes", "env-link")); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{
		".aeon/daemon.env",
		"notes/env-link",
		"skills/probe/SKILL.md",
		"aeon.toml",
		"memory/events/" + runID + ".json",
	} {
		if _, err := recordCheckpoint(ws, runID, "scan.complete", []string{rel}, time.Now()); err == nil {
			t.Errorf("checkpoint accepted reserved artifact %s", rel)
		}
	}
	if _, err := recordCheckpoint(ws, runID, "scan.complete", []string{"notes/ok.md"}, time.Now()); err != nil {
		t.Fatalf("broad scope refused an ordinary file: %v", err)
	}
}

// A symlink inside the run's scope must not carry a checkpoint to a file
// outside it, nor outside the workspace.
func TestRecordCheckpointRefusesSymlinkEscape(t *testing.T) {
	ws := t.TempDir()
	runID := startCheckpointRun(t, ws, "own-memory")
	writeCheckpointFile(t, ws, "outside.txt", "no\n")
	external := filepath.Join(t.TempDir(), "external.txt")
	if err := os.WriteFile(external, []byte("no\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"to-workspace-file": filepath.Join(ws, "outside.txt"),
		"to-external-file":  external,
	} {
		link := filepath.Join(ws, "output", "probe", name)
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if _, err := recordCheckpoint(ws, runID, "scan.complete", []string{"output/probe/" + name}, time.Now()); err == nil {
			t.Errorf("checkpoint followed symlink %s to %s", name, target)
		}
	}
}

func TestRecordCheckpointIncrementsSequence(t *testing.T) {
	ws := t.TempDir()
	runID := startCheckpointRun(t, ws, "own-memory")
	first := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	if _, err := recordCheckpoint(ws, runID, "clone.complete", []string{"output/probe/progress.json"}, first); err != nil {
		t.Fatal(err)
	}
	writeCheckpointFile(t, ws, "output/probe/progress.json", `{"done":2}`)
	state, err := recordCheckpoint(ws, runID, "scan.complete", []string{"output/probe/progress.json"}, first.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if state.Sequence != 2 || state.Stage != "scan.complete" || !state.CreatedAt.Equal(first) || !state.UpdatedAt.Equal(first.Add(time.Minute)) {
		t.Fatalf("second checkpoint = %+v", state)
	}
}

// Parallel calls from one run each get their own sequence number.
func TestRecordCheckpointParallelCallsDoNotShareSequence(t *testing.T) {
	ws := t.TempDir()
	runID := startCheckpointRun(t, ws, "own-memory")
	const n = 8
	seqs := make(chan int, n)
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			state, err := recordCheckpoint(ws, runID, "scan.complete", []string{"output/probe/progress.json"}, time.Now())
			if err != nil {
				errs <- err
				return
			}
			seqs <- state.Sequence
		}()
	}
	wg.Wait()
	close(seqs)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	seen := map[int]bool{}
	for s := range seqs {
		if seen[s] {
			t.Fatalf("sequence %d recorded twice", s)
		}
		seen[s] = true
	}
	if got, err := checkpoint.Load(ws, runID); err != nil || got.Sequence != n {
		t.Fatalf("final checkpoint = %+v err=%v, want sequence %d", got, err, n)
	}
}

func TestRunCheckpointToolEnvAndFlags(t *testing.T) {
	ws := t.TempDir()
	runID := startCheckpointRun(t, ws, "own-memory")
	run := func(args ...string) (int, string, string) {
		var out, errb strings.Builder
		code := runCheckpointTool(args, &out, &errb)
		return code, out.String(), errb.String()
	}

	t.Setenv("AEON_WORKSPACE", "")
	t.Setenv("AEON_RUN_ID", "")
	if code, _, errOut := run("--stage", "scan.complete", "--artifact", "output/probe/progress.json"); code != 1 || !strings.Contains(errOut, "only inside a running Aeon Next skill") {
		t.Fatalf("outside a run: code=%d stderr=%q", code, errOut)
	}
	for _, args := range [][]string{{"--stage"}, {"--artifact"}, {"--bogus"}} {
		if code, _, _ := run(args...); code != 2 {
			t.Errorf("args %v: code=%d, want 2", args, code)
		}
	}

	t.Setenv("AEON_WORKSPACE", ws)
	t.Setenv("AEON_RUN_ID", runID)
	code, out, errOut := run("--stage", "scan.complete", "--artifact", "output/probe/progress.json")
	if code != 0 || !strings.Contains(out, "checkpoint 1 saved: scan.complete") {
		t.Fatalf("inside a run: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
	if _, err := checkpoint.Load(ws, runID); err != nil {
		t.Fatalf("tool did not save the checkpoint: %v", err)
	}
}
