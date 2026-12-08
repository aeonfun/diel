package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/runner"
)

func finishedRun(t *testing.T, ok bool, output string) (string, *ledger.Record) {
	t.Helper()
	ws := t.TempDir()
	start := time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC)
	done := start.Add(12 * time.Second)
	rec := &ledger.Record{
		ID:           "run_20260921T120000Z_heartbeat_abc123",
		Skill:        "heartbeat",
		Status:       ledger.StatusCompleted,
		ActualModel:  "anthropic/claude-sonnet-5",
		SkillSuccess: ledger.Bool(ok),
		CreatedAt:    start,
		CompletedAt:  &done,
	}
	if output != "" {
		rec.ResultPath = filepath.Join(ws, "output", "heartbeat", rec.ID+".md")
		if err := os.MkdirAll(filepath.Dir(rec.ResultPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(rec.ResultPath, []byte(output), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return ws, rec
}

func render(ws string, rec *ledger.Record, asJSON, terminal bool) string {
	var b bytes.Buffer
	writeRunResult(&b, ws, rec, asJSON, terminal)
	return b.String()
}

// At a terminal a finished run shows the skill's output and one line of what
// happened, with the output file to open next, not the ledger record.
func TestRunShowsResultAtTerminal(t *testing.T) {
	ws, rec := finishedRun(t, true, "HEARTBEAT_OK\n")
	got := render(ws, rec, false, true)
	want := "HEARTBEAT_OK\n\nheartbeat: done · in 12s · anthropic/claude-sonnet-5\n  output: output/heartbeat/" + rec.ID + ".md\n"
	if got != want {
		t.Fatalf("terminal output:\n%s\nwant:\n%s", got, want)
	}
}

// A failed run says so, gives the reason as recorded, and names the command
// for the details. Its partial output is not dumped inline, but the file it got
// as far as writing is named so the work is not lost.
func TestRunShowsFailureAtTerminal(t *testing.T) {
	ws, rec := finishedRun(t, false, "half an answer\n")
	rec.Error = "not signed in to any model provider: run `aeon auth login` to sign in"
	got := render(ws, rec, false, true)
	for _, want := range []string{
		"heartbeat: failed · in 12s",
		"  not signed in to any model provider: run `aeon auth login` to sign in",
		"  partial output: output/heartbeat/" + rec.ID + ".md",
		"  details: aeon trace " + rec.ID,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "half an answer") {
		t.Errorf("a failed run's partial output was dumped as its result:\n%s", got)
	}
}

// A provider failure's remedy is printed under the reason, for a failed run
// and for one that only succeeded on a fallback.
func TestRunShowsTheRemedy(t *testing.T) {
	for _, ok := range []bool{false, true} {
		ws, rec := finishedRun(t, ok, "HEARTBEAT_OK\n")
		rec.Remedy = "openrouter rejected OPENROUTER_API_KEY (expired, revoked or mistyped): create a new key and set it in OPENROUTER_API_KEY"
		if got := render(ws, rec, false, true); !strings.Contains(got, "  what to do: openrouter rejected OPENROUTER_API_KEY") {
			t.Errorf("ok=%v: no remedy in:\n%s", ok, got)
		}
	}
}

// A failed run that wrote no output names no partial-output file.
func TestRunFailureWithoutOutputNamesNoFile(t *testing.T) {
	ws, rec := finishedRun(t, false, "")
	rec.Error = "not signed in to any model provider: run `aeon auth login` to sign in"
	got := render(ws, rec, false, true)
	if strings.Contains(got, "partial output:") {
		t.Errorf("named a partial-output file for a run that produced none:\n%s", got)
	}
}

// Anything that is not a person at a terminal, and --json, still gets exactly
// the record `aeon run` has always printed.
func TestRunPrintsRecordForScriptsAndJSON(t *testing.T) {
	ws, rec := finishedRun(t, true, "HEARTBEAT_OK\n")
	want, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name             string
		asJSON, terminal bool
	}{
		{"piped", false, false},
		{"--json at a terminal", true, true},
		{"--json piped", true, false},
	} {
		if got := render(ws, rec, tc.asJSON, tc.terminal); got != string(want)+"\n" {
			t.Errorf("%s: output is not the ledger record:\n%s", tc.name, got)
		}
	}
}

// A run waiting on the operator ends with the command that answers it.
func TestRunShowsNextCommandWhenWaiting(t *testing.T) {
	ws, rec := finishedRun(t, true, "opened a pull request\n")
	rec.Approval = &ledger.Approval{State: ledger.ApprovalPending, Kind: ledger.ApprovalProposal, Ref: "https://github.com/o/r/pull/7"}
	got := render(ws, rec, false, true)
	for _, want := range []string{"approval needed: https://github.com/o/r/pull/7", "aeon approve " + rec.ID} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}

	ws, rec = finishedRun(t, true, "")
	rec.Choice = "pending"
	got = render(ws, rec, false, true)
	for _, want := range []string{"heartbeat: waiting for your pick", "aeon choose " + rec.ID + " a|b|neither"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

// Long output is cut so the summary line stays on screen.
func TestRunCutsLongOutput(t *testing.T) {
	var long strings.Builder
	for i := 1; i <= maxResultLines+40; i++ {
		fmt.Fprintf(&long, "line %d\n", i)
	}
	ws, rec := finishedRun(t, true, long.String())
	got := render(ws, rec, false, true)
	if !strings.Contains(got, fmt.Sprintf("line %d\n… 40 more lines", maxResultLines)) {
		t.Errorf("long output not cut at %d lines:\n%s", maxResultLines, got)
	}
	if strings.Contains(got, fmt.Sprintf("line %d\n", maxResultLines+1)) {
		t.Errorf("printed past the cut")
	}
}

// Once a tick is interrupted, run-due and run-event start no further skills and
// exit with the interrupted code instead of running the rest of the list.
func TestRunSkillsStopsAfterInterrupt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if code := runSkills(ctx, &config.File{}, []string{"digest", "heartbeat"}, runner.Options{}, runner.Deps{}, "due"); code != exitInterrupted {
		t.Fatalf("runSkills after an interrupt = %d, want %d", code, exitInterrupted)
	}
}

// The live progress stream is on only for a person at a terminal: --json and a
// non-terminal stdout (pipes, CI, scripts) keep stdout's bytes untouched, so
// their runs must not set opts.Stream. runStreams is the gate cmdRun applies.
func TestStreamGate(t *testing.T) {
	orig := stdoutIsTerminal
	t.Cleanup(func() { stdoutIsTerminal = orig })
	for _, tc := range []struct {
		name     string
		terminal bool
		asJSON   bool
		want     bool
	}{
		{"terminal, no --json", true, false, true},
		{"terminal, --json", true, true, false},
		{"piped", false, false, false},
		{"piped, --json", false, true, false},
	} {
		stdoutIsTerminal = func() bool { return tc.terminal }
		if got := runStreams(tc.asJSON); got != tc.want {
			t.Errorf("%s: stream = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A run omp answered on another model than the pinned one says so in the
// summary, not only in the ledger.
func TestRunSummaryWarnsOnModelSwap(t *testing.T) {
	ws, rec := finishedRun(t, true, "ok\n")
	rec.ModelSwap = "omp ran anthropic/claude-haiku-4-5 for --model anthropic/claude-haiku-5-5 (not in its model catalog, so it picked a near match)"
	if out := render(ws, rec, false, true); !strings.Contains(out, "  warning: omp ran anthropic/claude-haiku-4-5 for --model anthropic/claude-haiku-5-5") {
		t.Fatalf("summary does not warn on the swap:\n%s", out)
	}
}
