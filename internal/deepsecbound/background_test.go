package deepsecbound

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// selfEnv makes the test binary act as `aeon tool deepsec-bounded`, so
// --background can re-run "itself" as it does in the real binary.
const selfEnv = "DEEPSECBOUND_TEST_SELF"

func TestMain(m *testing.M) {
	if os.Getenv(selfEnv) == "1" {
		for i, a := range os.Args {
			if a == "--" {
				os.Exit(Main(os.Args[i+1:], os.Stdout, os.Stderr))
			}
		}
		os.Exit(2)
	}
	os.Exit(m.Run())
}

func useTestBinary(t *testing.T) {
	t.Helper()
	t.Setenv(selfEnv, "1")
	old := selfCommand
	t.Cleanup(func() { selfCommand = old })
	selfCommand = func() ([]string, error) {
		return []string{os.Args[0], "-test.run=^$", "--"}, nil
	}
}

func parseSummary(t *testing.T, out string) map[string]any {
	t.Helper()
	var summary map[string]any
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(line, SummaryPrefix); ok {
			if err := json.Unmarshal([]byte(rest), &summary); err != nil {
				t.Fatalf("summary line is not JSON: %q", line)
			}
		}
	}
	if summary == nil {
		t.Fatalf("no summary line in %q", out)
	}
	return summary
}

func startBackground(t *testing.T, state string, args ...string) (map[string]any, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Main(append([]string{"--background", state}, args...), &stdout, &stderr)
	return parseSummary(t, stdout.String()), code
}

func waitBackground(t *testing.T, state string) (map[string]any, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Main([]string{"--wait", state}, &stdout, &stderr)
	if n := strings.Count(stdout.String(), "\n"); n != 1 {
		t.Fatalf("--wait printed %d lines, want exactly the summary: %q", n, stdout.String())
	}
	return parseSummary(t, stdout.String()), code
}

// vuln-scanner runs deepsec beside its hunters: the step must return at once,
// keep running in a session of its own (out of reach of the shell call's
// teardown), and hand its usual summary, phase timings included, to a later
// --wait.
func TestDeepSecBoundBackground(t *testing.T) {
	useTestBinary(t)

	t.Run("start returns at once and wait joins", func(t *testing.T) {
		dir := t.TempDir()
		state := filepath.Join(dir, "deepsec.state")
		log := filepath.Join(dir, "deepsec.jsonl")
		t.Setenv("DONE_MARK", filepath.Join(dir, "done"))
		fake := fakeDeepSec(t, loginEvents+`echo '{"type":"setup_event","event":{"type":"phase-complete","phase":"login","durationMs":1}}'
echo '{"type":"setup_event","event":{"type":"phase-start","phase":"process","label":"Process"}}'
sleep 2
echo '{"type":"setup_event","event":{"type":"phase-complete","phase":"process","durationMs":2000}}'
touch "$DONE_MARK"
`)
		start := time.Now()
		sum, code := startBackground(t, state, "--total", "60", "--setup", "30", "--grace", "1", "--log", log, "--", fake, "init", "--output", "jsonl")
		if code != 0 || sum["status"] != "started" || sum["state"] != state {
			t.Fatalf("start: exit %d summary %v", code, sum)
		}
		if _, err := os.Stat(filepath.Join(dir, "done")); err == nil {
			t.Fatalf("--background waited for the command (%s)", time.Since(start))
		}
		pid := int(sum["pid"].(float64))
		// setsid makes the helper lead a new group, out of the caller's.
		if pgid, err := syscall.Getpgid(pid); err == nil && (pgid != pid || pgid == syscall.Getpgrp()) {
			t.Errorf("background helper %d is in process group %d, want a group (and session) of its own", pid, pgid)
		}
		sum, code = waitBackground(t, state)
		if code != 0 || sum["status"] != "ok" || sum["phase"] != "process" {
			t.Fatalf("wait: exit %d summary %v, want 0 ok in process", code, sum)
		}
		if _, err := os.Stat(filepath.Join(dir, "done")); err != nil {
			t.Fatal("--wait returned before the command finished")
		}
		phases, _ := sum["phases"].([]any)
		var names []string
		for _, p := range phases {
			names = append(names, p.(map[string]any)["phase"].(string))
		}
		if strings.Join(names, ",") != "install,login,process" {
			t.Fatalf("phases %v, want install,login,process with timings", sum["phases"])
		}
		if s, _ := phases[2].(map[string]any)["s"].(float64); s < 1.5 {
			t.Errorf("process phase timed at %vs, want about 2s", s)
		}
		if raw, _ := os.ReadFile(log); !strings.Contains(string(raw), `"phase":"process"`) {
			t.Fatalf("log lost the command's output: %q", raw)
		}
		// A second wait reads the same result.
		if again, code2 := waitBackground(t, state); code2 != 0 || again["status"] != "ok" {
			t.Fatalf("second wait: exit %d summary %v", code2, again)
		}
	})

	t.Run("the bound still applies and wait reports the timeout", func(t *testing.T) {
		dir := t.TempDir()
		state := filepath.Join(dir, "deepsec.state")
		pidFile := filepath.Join(dir, "child.pid")
		t.Setenv("CHILD_PID", pidFile)
		fake := fakeDeepSec(t, `sleep 600 &
echo $! > "$CHILD_PID"
wait
`)
		sum, code := startBackground(t, state, "--total", "2", "--grace", "1", "--log", filepath.Join(dir, "log"), "--", fake)
		if code != 0 || sum["status"] != "started" {
			t.Fatalf("start: exit %d summary %v", code, sum)
		}
		sum, code = waitBackground(t, state)
		if code != 124 || sum["status"] != "timeout" {
			t.Fatalf("wait: exit %d summary %v, want 124 timeout", code, sum)
		}
		waitGone(t, pidFile)
	})

	t.Run("no time is reported through wait", func(t *testing.T) {
		dir := t.TempDir()
		state := filepath.Join(dir, "deepsec.state")
		t.Setenv(RunDeadlineEnv, time.Now().Add(5*time.Minute).UTC().Format(time.RFC3339))
		sum, code := startBackground(t, state, "--total", "300", "--keep", "900", "--log", filepath.Join(dir, "log"), "--", "true")
		if code != 0 || sum["status"] != "started" {
			t.Fatalf("start: exit %d summary %v", code, sum)
		}
		sum, code = waitBackground(t, state)
		if code != 124 || sum["status"] != "no_time" {
			t.Fatalf("wait: exit %d summary %v, want 124 no_time", code, sum)
		}
	})

	t.Run("wait without a started step fails at once", func(t *testing.T) {
		sum, code := waitBackground(t, filepath.Join(t.TempDir(), "none.state"))
		if code != 1 || sum["status"] != "failed" {
			t.Fatalf("exit %d summary %v, want 1 failed", code, sum)
		}
	})
}

func TestDeepSecBoundWaitNeverHangs(t *testing.T) {
	t.Run("helper gone without a summary", func(t *testing.T) {
		gone := exec.Command("true")
		if err := gone.Run(); err != nil {
			t.Fatal(err)
		}
		state := filepath.Join(t.TempDir(), "deepsec.state")
		if err := writeState(state, bgState{Status: "running", PID: gone.Process.Pid, EndsBy: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}); err != nil {
			t.Fatal(err)
		}
		sum, code := waitBackground(t, state)
		if code != 1 || sum["status"] != "failed" {
			t.Fatalf("exit %d summary %v, want 1 failed", code, sum)
		}
	})

	t.Run("past the planned end the step is stopped", func(t *testing.T) {
		old := waitSlack
		t.Cleanup(func() { waitSlack = old })
		waitSlack = 0
		live := exec.Command("sleep", "600")
		if err := live.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan struct{})
		go func() { _ = live.Wait(); close(exited) }()
		t.Cleanup(func() { _ = live.Process.Kill() })
		state := filepath.Join(t.TempDir(), "deepsec.state")
		if err := writeState(state, bgState{Status: "running", PID: live.Process.Pid, EndsBy: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)}); err != nil {
			t.Fatal(err)
		}
		sum, code := waitBackground(t, state)
		if code != 124 || sum["status"] != "timeout" {
			t.Fatalf("exit %d summary %v, want 124 timeout", code, sum)
		}
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			t.Fatal("the overdue helper was not stopped")
		}
	})
}

func TestParseArgsBackground(t *testing.T) {
	o, err := ParseArgs([]string{"--wait", "/x/s"})
	if err != nil || o.Wait != "/x/s" {
		t.Fatalf("--wait alone: %+v %v", o, err)
	}
	o, err = ParseArgs([]string{"--background", "/x/s", "--total", "5", "--log", "l", "--", "true"})
	if err != nil || o.Background != "/x/s" {
		t.Fatalf("--background: %+v %v", o, err)
	}
	for _, bad := range [][]string{
		{"--wait", "s", "--total", "5"},             // wait takes nothing else
		{"--wait", "s", "--", "true"},               // nor a command
		{"--background", "s", "--log", "l", "true"}, // --total still required
		{"--background", "s", "--run-state", "s", "--total", "5", "--log", "l", "--", "true"},
	} {
		if _, err := ParseArgs(bad); err == nil {
			t.Errorf("ParseArgs(%q) accepted a bad invocation", bad)
		}
	}
	got := detachedArgs(Options{Background: "/s", Total: 1500 * time.Second, Setup: 300 * time.Second, setupSecs: 300, Keep: 900 * time.Second, Grace: 10 * time.Second, Log: "/l", Cmd: []string{"deepsec", "init"}})
	want := "--run-state /s --total 1500 --grace 10 --log /l --setup 300 --keep 900 -- deepsec init"
	if strings.Join(got, " ") != want {
		t.Fatalf("detached args %q, want %q", strings.Join(got, " "), want)
	}
}

func TestPyJSONNested(t *testing.T) {
	got := pyJSON(map[string]any{"status": "ok", "phase": "info", "phases": []any{
		map[string]any{"phase": "install", "s": 3.0}, map[string]any{"s": 12.5, "phase": "info"},
	}})
	// python3 -c 'import json;print(json.dumps({...}, sort_keys=True))'
	want := `{"phase": "info", "phases": [{"phase": "install", "s": 3.0}, {"phase": "info", "s": 12.5}], "status": "ok"}`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}
