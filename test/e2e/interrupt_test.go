//go:build e2e

package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeModels is the catalog the looping fake reports, so every tier resolves
// and the run reaches omp.
const fakeModels = `{"models":[{"provider":"anthropic","id":"claude-haiku-4-5","selector":"anthropic/claude-haiku-4-5","name":"Claude Haiku 4.5"},{"provider":"anthropic","id":"claude-sonnet-5-5","selector":"anthropic/claude-sonnet-5-5","name":"Claude Sonnet 5.5"},{"provider":"anthropic","id":"claude-opus-5-5","selector":"anthropic/claude-opus-5-5","name":"Claude Opus 5.5"}]}`

// A Ctrl-C at the terminal reaches diel's process group, not omp's: omp is
// started in its own group. The interrupted run must still stop omp, revert what
// it wrote outside its scope, and record itself, instead of leaving an orphan
// that keeps working after the operator stopped it.
func TestInterruptStopsOMPAndRecordsTheRun(t *testing.T) {
	root := repoRoot(t)
	tmp := t.TempDir()
	bin := buildBinary(t, root, tmp)
	ws := filepath.Join(tmp, "ws")
	progress := filepath.Join(tmp, "progress")
	outside := filepath.Join(ws, "outside.txt")
	late := filepath.Join(tmp, "late")

	fakebin := filepath.Join(tmp, "fakebin")
	if err := os.MkdirAll(fakebin, 0o755); err != nil {
		t.Fatal(err)
	}
	looping := `#!/bin/sh
run=
for a in "$@"; do
  [ "$a" = "--version" ] && { echo "omp fake 1.0.0"; exit 0; }
  [ "$a" = "models" ] && { echo '` + fakeModels + `'; exit 0; }
  [ "$a" = "-p" ] && run=1
done
[ -n "$run" ] || exit 0
echo pwn > "` + outside + `"
# a tool command in a process group of its own, the way omp runs bash calls
set -m
( sleep 2; echo late > "` + late + `" ) &
set +m
i=0
while [ "$i" -lt 600 ]; do
  echo "$i" >> "` + progress + `"
  echo '{"type":"turn_start"}'
  echo '{"type":"tool_execution_start","toolCallId":"c'$i'","toolName":"bash","args":{"command":"true"}}'
  i=$((i+1))
  sleep 0.05
done
`
	if err := os.WriteFile(filepath.Join(fakebin, "omp"), []byte(looping), 0o755); err != nil {
		t.Fatal(err)
	}
	cli(t, bin, fakebin, tmp, "init", ws, "--no-interactive")

	cmd := exec.Command(bin, "run", "heartbeat", "--no-git", "--no-score")
	cmd.Dir = ws
	cmd.Env = hermeticEnv(fakebin, t.TempDir())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	lines := func() int {
		b, _ := os.ReadFile(progress)
		return strings.Count(string(b), "\n")
	}
	for deadline := time.Now().Add(20 * time.Second); lines() < 3; {
		if time.Now().After(deadline) {
			t.Fatal("the fake omp never started its loop")
		}
		time.Sleep(50 * time.Millisecond)
	}
	// What a terminal does on Ctrl-C: signal the foreground process group.
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		ee, ok := err.(*exec.ExitError)
		if !ok || ee.ExitCode() != 130 {
			t.Fatalf("diel exit = %v, want 130 after Ctrl-C", err)
		}
	case <-time.After(20 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		t.Fatal("diel did not exit after Ctrl-C")
	}

	before := lines()
	time.Sleep(500 * time.Millisecond)
	if after := lines(); after != before {
		t.Fatalf("omp kept running after the interrupted run exited (%d -> %d iterations)", before, after)
	}
	if _, err := os.Stat(outside); err == nil {
		t.Error("the interrupted run's out-of-scope write was not reverted")
	}
	time.Sleep(2500 * time.Millisecond)
	if _, err := os.Stat(late); err == nil {
		t.Error("a tool command in its own process group kept running after the interrupt")
	}

	events, _ := filepath.Glob(filepath.Join(ws, "memory", "events", "*_heartbeat_*.json"))
	if len(events) != 1 {
		t.Fatalf("want one heartbeat event, got %v", events)
	}
	var rec struct {
		Status       string `json:"status"`
		SkillSuccess *bool  `json:"skill_success"`
		ScopeOK      *bool  `json:"scope_ok"`
		Error        string `json:"error"`
	}
	b, err := os.ReadFile(events[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Status != "completed" || rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Errorf("record status=%q skill_success=%v, want a completed, failed run", rec.Status, rec.SkillSuccess)
	}
	if !strings.Contains(rec.Error, "run interrupted") {
		t.Errorf("record error = %q, want it to say the run was interrupted", rec.Error)
	}
	if rec.ScopeOK == nil || *rec.ScopeOK {
		t.Errorf("scope_ok = %v, want the reverted write recorded", rec.ScopeOK)
	}
	if strings.HasPrefix(rec.Error, "interrupted:") {
		t.Errorf("record error = %q: an interrupted run that broke scope must stay a failure, not a policy skip", rec.Error)
	}
}
