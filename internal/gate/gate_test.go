package gate

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestRunPassFailSkip: the subprocess gate reports pass on exit 0, fail on
// non-zero, and skipped when no command is configured (never a false pass).
func TestRunPassFailSkip(t *testing.T) {
	ws := t.TempDir()
	if r := Run(context.Background(), ws, Spec{Command: "true"}, time.Minute); !r.Passed || r.Skipped {
		t.Fatalf("true should pass: %+v", r)
	}
	if r := Run(context.Background(), ws, Spec{Command: "exit 3"}, time.Minute); r.Passed || r.Skipped {
		t.Fatalf("exit 3 should fail without a run error: %+v", r)
	}
	if r := Run(context.Background(), ws, Spec{Command: ""}, time.Minute); !r.Skipped || r.Passed {
		t.Fatalf("empty command should be skipped, not passed: %+v", r)
	}
}

// TestRunCapturesOutputAndCwd: the gate runs in the workspace and captures a tail
// of its output for the proposal record.
func TestRunCapturesOutputAndCwd(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "marker"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := Run(context.Background(), ws, Spec{Command: "ls marker && echo GATE_OUTPUT"}, time.Minute)
	if !r.Passed {
		t.Fatalf("expected pass in workspace cwd: %+v", r)
	}
	if want := "GATE_OUTPUT"; !strings.Contains(r.Output, want) {
		t.Fatalf("output missing %q: %q", want, r.Output)
	}
}

// TestHashDetectsGateEdit: editing a gate file changes the hash, and a proposal
// touching a gate file is flagged as modifying the gate.
func TestHashDetectsGateEdit(t *testing.T) {
	ws := t.TempDir()
	ci := filepath.Join(ws, ".github", "workflows", "test.yml")
	if err := os.MkdirAll(filepath.Dir(ci), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := Spec{Command: "go test ./...", Files: []string{".github/workflows/test.yml"}}

	if err := os.WriteFile(ci, []byte("run: go test ./...\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h1 := Hash(ws, spec)

	if err := os.WriteFile(ci, []byte("run: go test -run NONE ./...\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h2 := Hash(ws, spec)
	if h1 == h2 {
		t.Fatal("editing a gate file must change the hash")
	}

	// Changing the command alone also changes the hash.
	if Hash(ws, Spec{Command: "go vet ./...", Files: spec.Files}) == h2 {
		t.Fatal("changing the gate command must change the hash")
	}

	if !Modifies(spec, []string{"skills/x/SKILL.md", ".github/workflows/test.yml"}) {
		t.Fatal("a proposal touching a gate file must be flagged")
	}
	if Modifies(spec, []string{"skills/x/SKILL.md"}) {
		t.Fatal("a proposal that leaves gate files alone must not be flagged")
	}
}

func TestRunTimeoutKillsWholeProcessTree(t *testing.T) {
	ws := t.TempDir()
	pidFile := filepath.Join(ws, "grandchild.pid")
	spec := Spec{Command: "sleep 30 & echo $! > grandchild.pid; sleep 30"}

	start := time.Now()
	res := Run(context.Background(), ws, spec, time.Second)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("Run returned after %s, want near the 1s timeout", elapsed)
	}
	if !strings.Contains(res.Err, "timed out") {
		t.Fatalf("Err = %q, want a timeout", res.Err)
	}
	assertDead(t, pidFile)
}

func TestRunReapsBackgroundChildOnCleanExit(t *testing.T) {
	ws := t.TempDir()
	pidFile := filepath.Join(ws, "child.pid")
	spec := Spec{Command: "sleep 30 & echo $! > child.pid; echo done"}

	start := time.Now()
	res := Run(context.Background(), ws, spec, time.Minute)
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("Run returned after %s, want it back as soon as the shell exits", elapsed)
	}
	if !res.Passed || res.Err != "" {
		t.Fatalf("Run = %+v, want a pass", res)
	}
	if !strings.Contains(res.Output, "done") {
		t.Fatalf("Output = %q, want the shell's output", res.Output)
	}
	assertDead(t, pidFile)
}

// assertDead fails unless the process whose pid the shell wrote to pidFile is
// gone (or goes within 2s), killing it if it survived.
func assertDead(t *testing.T, pidFile string) {
	t.Helper()
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("child pid not recorded: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatalf("bad pid %q: %v", raw, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("child %d survived the gate", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
