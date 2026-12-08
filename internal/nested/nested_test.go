package nested

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/usage"
)

func runDir(t *testing.T) (ws, runID, file string) {
	t.Helper()
	ws = t.TempDir()
	runID = "run_20261016T120000Z_scanner-recall_abc123"
	if err := os.MkdirAll(filepath.Join(ws, ".aeon", runID), 0o755); err != nil {
		t.Fatal(err)
	}
	return ws, runID, filepath.Join(ws, Rel(runID))
}

func row(id string, cost float64) Row {
	start := time.Date(2026, 10, 16, 12, 1, 0, 0, time.UTC)
	return Row{
		NestedRun: ledger.NestedRun{
			RunID: id, Skill: "vuln-scanner", Status: ledger.StatusCompleted,
			Start: start, End: start.Add(25 * time.Minute),
			Usage: usage.Usage{InputTokens: 10, OutputTokens: 20, CostUSD: cost},
		},
		Attempts: []Attempt{{N: 1, Provider: "anthropic", Stream: StreamName(id, 1)}},
	}
}

func TestReportRoundTrips(t *testing.T) {
	ws, runID, file := runDir(t)
	id := "run_20261016T120100Z_vuln-scanner_def456"
	stream := []byte(`{"type":"turn_start"}` + "\n")
	if err := Report(file, row(id, 2.86), map[string][]byte{StreamName(id, 1): stream}); err != nil {
		t.Fatal(err)
	}
	rows := Read(ws, runID)
	if len(rows) != 1 || rows[0].RunID != id || rows[0].Usage.CostUSD != 2.86 || rows[0].Attempts[0].Stream != StreamName(id, 1) {
		t.Fatalf("rows = %+v", rows)
	}
	if got := Stream(ws, runID, rows[0].Attempts[0].Stream); string(got) != string(stream) {
		t.Fatalf("stream = %q", got)
	}
	if Cost(rows) != 2.86 || len(Runs(rows)) != 1 {
		t.Fatalf("cost = %v, runs = %v", Cost(rows), Runs(rows))
	}
}

func TestReportNeedsTheParentsFile(t *testing.T) {
	if err := Report("relative/nested.jsonl", row("run_x", 1), nil); err == nil {
		t.Fatal("a relative report path was accepted")
	}
	if err := Report(filepath.Join(t.TempDir(), "other.json"), row("run_x", 1), nil); err == nil {
		t.Fatal("a report file not named nested.jsonl was accepted")
	}
}

// The report file is in the parent's run dir, which the parent's own skill
// can write. A row cannot lower the parent's spend, count twice, claim more
// was billed than it cost, or point the trace at a file of its choosing.
func TestReadDistrustsTheFile(t *testing.T) {
	ws, runID, file := runDir(t)
	lines := []string{
		`{"run_id":"run_a","skill":"vuln-scanner","usage":{"input_tokens":-5,"output_tokens":1,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"cost_usd":-3},"billed_cost_usd":9}`,
		`not json`,
		`{"run_id":"run_b","skill":"vuln-scanner","usage":{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"cost_usd":1},"billed_cost_usd":9,"attempts":[{"n":1,"stream":"../../../etc/passwd"}]}`,
		`{"run_id":"run_b","skill":"vuln-scanner","usage":{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"cost_usd":1.5}}`,
	}
	if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rows := Read(ws, runID)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want one per nested run id", rows)
	}
	if a := rows[0]; a.Usage.CostUSD != 0 || a.Usage.InputTokens != 0 || a.BilledUSD != 0 {
		t.Fatalf("negative values were kept: %+v", a)
	}
	if b := rows[1]; b.Usage.CostUSD != 1.5 || len(b.Attempts) != 0 {
		t.Fatalf("a repeated run id must keep its last row: %+v", b)
	}
	if Stream(ws, runID, "../../../etc/passwd") != nil {
		t.Fatal("a stream name outside the stream dir was read")
	}
}

// The live meter rereads the file only up to its last complete line, so a
// row still being written is not half-counted.
func TestMeterCountsCompleteRows(t *testing.T) {
	ws, runID, file := runDir(t)
	m := Meter(ws, runID)
	if m() != 0 {
		t.Fatal("no file must read as no spend")
	}
	if err := Report(file, row("run_a", 2), nil); err != nil {
		t.Fatal(err)
	}
	if got := m(); got != 2 {
		t.Fatalf("meter = %v, want 2", got)
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"run_id":"run_b","usage":{"cost_usd":5`)
	_ = f.Close()
	if got := m(); got != 2 {
		t.Fatalf("meter = %v, want 2 while the second row is incomplete", got)
	}
	if err := Report(file, row("run_c", 1), nil); err != nil {
		t.Fatal(err)
	}
	// The torn line and the new row now share a line: unreadable, so only
	// the first row counts. A real nested run writes one whole line at once.
	if got := m(); got != 2 {
		t.Fatalf("meter = %v, want 2", got)
	}
}
