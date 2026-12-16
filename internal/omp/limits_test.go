package omp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fakeLoopingOMP is an omp stand-in that keeps working: each iteration logs
// itself to $PROGRESS, opens a turn, starts a tool call and ends the turn at
// $0.01. It touches $MARKER only if it is allowed to finish.
const fakeLoopingOMP = `#!/bin/sh
[ "$1" = "--version" ] && { echo fake-omp; exit 0; }
i=0
while [ "$i" -lt "$N" ]; do
  echo "$i" >> "$PROGRESS"
  echo '{"type":"turn_start"}'
  echo '{"type":"message_update","message":{"role":"assistant","content":[{"type":"text","text":"working"}]}}'
  echo '{"type":"tool_execution_start","toolCallId":"c'$i'","toolName":"bash","args":{"command":"true"}}'
  echo '{"type":"tool_execution_end","toolCallId":"c'$i'","toolName":"bash","result":"ok"}'
  echo '{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"step"}],"usage":{"input":100,"output":10,"cost":{"total":0.01}}}}'
  i=$((i+1))
  sleep 0.02
done
touch "$MARKER"
echo '{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"done"}]}]}'
`

func runFakeOMP(t *testing.T, iterations string, limits Limits) (Result, error, string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake omp is a POSIX shell script")
	}
	dir := t.TempDir()
	// Run prefers the override and this tool's cached pinned omp over the binary
	// it was handed, so a host with either would run a real omp, not the fake.
	isolateOMPResolution(t)
	bin := filepath.Join(dir, "omp")
	if err := os.WriteFile(bin, []byte(fakeLoopingOMP), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "finished")
	progress := filepath.Join(dir, "progress")
	res, err := Exec{}.Run(context.Background(), Request{
		Binary:    bin,
		Workspace: dir,
		Prompt:    "loop",
		ExtraEnv:  []string{"N=" + iterations, "MARKER=" + marker, "PROGRESS=" + progress},
		Limits:    limits,
	})
	return res, err, marker, progress
}

func iterationsRun(t *testing.T, progress string) int {
	t.Helper()
	b, err := os.ReadFile(progress)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}

// A run that keeps going is stopped when it crosses a bound, not after it
// finishes: the process is dead when Run returns (it never reaches its end and
// makes no progress afterwards), and the error names the bound and the call,
// turn or cost that crossed it.
func TestExecStopsRunAtLimit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		limits Limits
		bound  string
		used   float64
	}{
		{"tool calls", Limits{MaxToolCalls: 5}, "max_tool_calls", 6},
		{"turns", Limits{MaxTurns: 3}, "max_turns", 4},
		{"cost", Limits{MaxCostUSD: 0.035}, "max_run_cost_usd", 0.04},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err, marker, progress := runFakeOMP(t, "500", tc.limits)
			var le *LimitError
			if !errors.As(err, &le) {
				t.Fatalf("err = %v, want a *LimitError", err)
			}
			if le.Bound != tc.bound {
				t.Errorf("bound = %q, want %q", le.Bound, tc.bound)
			}
			if diff := le.Used - tc.used; diff > 1e-9 || diff < -1e-9 {
				t.Errorf("used = %v, want %v", le.Used, tc.used)
			}
			if _, statErr := os.Stat(marker); statErr == nil {
				t.Fatal("the looping process ran to completion; the limit did not stop it")
			}
			before := iterationsRun(t, progress)
			time.Sleep(300 * time.Millisecond)
			if after := iterationsRun(t, progress); after != before {
				t.Fatalf("the process kept running after Run returned (%d -> %d iterations)", before, after)
			}
			if res.Metered.ToolCalls == 0 || res.Metered.Turns == 0 {
				t.Errorf("metered = %+v, want the counts consumed before the stop", res.Metered)
			}
		})
	}
}

// With no bounds the same process runs to completion and the meter's counts
// match what it emitted.
func TestExecMetersUnlimitedRun(t *testing.T) {
	res, err, marker, _ := runFakeOMP(t, "7", Limits{})
	if err != nil {
		t.Fatalf("unlimited run failed: %v", err)
	}
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatal("unlimited run did not finish")
	}
	if res.Text != "done" {
		t.Errorf("text = %q, want done", res.Text)
	}
	if res.Metered.ToolCalls != 7 || res.Metered.Turns != 7 {
		t.Errorf("metered = %+v, want 7 tool calls and 7 turns", res.Metered)
	}
	if d := res.Metered.CostUSD - res.Usage.CostUSD; d > 1e-9 || d < -1e-9 {
		t.Errorf("metered cost %v disagrees with parsed cost %v", res.Metered.CostUSD, res.Usage.CostUSD)
	}
}

func TestLimitsRemaining(t *testing.T) {
	t.Parallel()
	l := Limits{MaxToolCalls: 50, MaxTurns: 40, MaxCostUSD: 2}
	got, ok := l.Remaining(Metered{ToolCalls: 20, Turns: 10, CostUSD: 0.5})
	if !ok || got != (Limits{MaxToolCalls: 30, MaxTurns: 30, MaxCostUSD: 1.5}) {
		t.Errorf("Remaining = %+v, %v", got, ok)
	}
	if _, ok := l.Remaining(Metered{ToolCalls: 50}); ok {
		t.Error("a spent tool-call budget must not be handed to another attempt")
	}
	if _, ok := l.Remaining(Metered{CostUSD: 2}); ok {
		t.Error("a spent cost budget must not be handed to another attempt")
	}
	if got, ok := (Limits{}).Remaining(Metered{ToolCalls: 999, Turns: 999, CostUSD: 99}); !ok || got != (Limits{}) {
		t.Errorf("unbounded limits must stay unbounded, got %+v, %v", got, ok)
	}
}
