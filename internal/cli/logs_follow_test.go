package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// TestLogsFollowTailsTheTraceUntilTheRunEnds: `aeon logs` printed the
// trace once, so a run in flight could not be watched. --follow keeps printing
// what omp appends (whole lines, each once, across the final rewrite at exit)
// until the record leaves running, then prints the settled status.
func TestLogsFollowTailsTheTraceUntilTheRunEnds(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n[omp]\nbinary = \"omp\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	chdir(t, ws)
	prev := logsFollowPoll
	logsFollowPoll = 10 * time.Millisecond
	t.Cleanup(func() { logsFollowPoll = prev })

	store := ledger.New(ws)
	now := time.Now().UTC()
	rec := &ledger.Record{ID: "run_" + now.Format("20060102T150405Z") + "_digest_abc123", Skill: "digest", Status: ledger.StatusRunning, CreatedAt: now}
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(ws, ".aeon", rec.ID, "omp.jsonl")
	if err := os.MkdirAll(filepath.Dir(trace), 0o755); err != nil {
		t.Fatal(err)
	}
	first := `{"type":"turn_start"}` + "\n"
	second := `{"type":"tool_execution_start","toolCallId":"c1"}` + "\n"
	if err := os.WriteFile(trace, []byte(first), 0o644); err != nil {
		t.Fatal(err)
	}

	go func() {
		time.Sleep(50 * time.Millisecond)
		f, _ := os.OpenFile(trace, os.O_APPEND|os.O_WRONLY, 0o644)
		_, _ = f.WriteString(second[:10])
		time.Sleep(50 * time.Millisecond)
		_, _ = f.WriteString(second[10:])
		_ = f.Close()
		time.Sleep(50 * time.Millisecond)
		// omp's exit rewrite: same content, new file.
		tmp := trace + ".tmp"
		_ = os.WriteFile(tmp, []byte(first+second), 0o644)
		_ = os.Rename(tmp, trace)
		time.Sleep(50 * time.Millisecond)
		rec.Status = ledger.StatusCompleted
		_ = store.Save(rec)
	}()

	done := make(chan struct{})
	var code int
	var out string
	go func() {
		code, out = captureStdout(t, func() int { return cmdLogs([]string{rec.ID, "--follow"}) })
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("logs --follow did not stop once the run completed")
	}
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if strings.Count(out, first) != 1 || strings.Count(out, second) != 1 {
		t.Errorf("want each trace line exactly once:\n%s", out)
	}
	if !strings.Contains(out, rec.ID+" completed") {
		t.Errorf("no settled status line:\n%s", out)
	}
	if c, _ := captureStdout(t, func() int { return cmdLogs([]string{"--folow"}) }); c != 2 {
		t.Errorf("unknown flag exit %d, want 2", c)
	}
}
