package deepsecbound

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Issue #342: deepsec checks --max-duration only after its install and login
// phases, so a route that falls into Vercel device login hung a headless
// vuln-scanner run until the run's own deadline. These tests run the helper
// against a fake deepsec.

// fakeDeepSec writes an executable shell script standing in for deepsec.
func fakeDeepSec(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "deepsec")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

type boundedResult struct {
	summary map[string]any
	line    string
	code    int
	elapsed time.Duration
	log     string
}

func runBounded(t *testing.T, env []string, args ...string) boundedResult {
	t.Helper()
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	log := filepath.Join(t.TempDir(), "deepsec.jsonl")
	var stdout, stderr bytes.Buffer
	start := time.Now()
	code := Main(append([]string{"--log", log}, args...), &stdout, &stderr)
	res := boundedResult{code: code, elapsed: time.Since(start), log: log}
	for _, line := range strings.Split(stdout.String(), "\n") {
		if rest, ok := strings.CutPrefix(line, SummaryPrefix); ok {
			res.line = line
			if err := json.Unmarshal([]byte(rest), &res.summary); err != nil {
				t.Fatalf("summary line is not JSON: %q", line)
			}
		}
	}
	if res.code != 2 && res.summary == nil {
		t.Fatalf("no deepsec-bounded summary line in %q (stderr %q)", stdout.String(), stderr.String())
	}
	if n := strings.Count(stdout.String(), "\n"); res.summary != nil && n != 1 {
		t.Fatalf("stdout carries %d lines, want exactly the summary: %q", n, stdout.String())
	}
	return res
}

const loginEvents = `echo '{"type":"setup_event","event":{"type":"phase-start","phase":"install","label":"Install"}}'
echo '{"type":"setup_event","event":{"type":"phase-complete","phase":"install","durationMs":5}}'
echo '{"type":"setup_event","event":{"type":"phase-start","phase":"login","label":"Vercel and model access"}}'
`

func waitGone(t *testing.T, pidFile string) {
	t.Helper()
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("child %d of the fake deepsec outlived the bound", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// setupBound sizes a setup bound that clears process start on this machine.
//
// A fixed 1s bound raced the spawn: the first fake deepsec started in the
// package took ~900ms on a loaded machine, so the bound could fire before the
// helper read the fake's first phase event (phase <nil> instead of login).
// This measures one real start-and-exit through the helper instead.
//
// The calibration run must itself succeed, or the test fails. A calibration
// that returns early measures argument parsing rather than a spawn and yields a
// bound no different from the constant it replaced (what #389 did: --setup
// without --output jsonl is a usage error, exit 2, which runBounded does not
// treat as a failure). It passes no --setup for that reason.
//
// The result is whole seconds so the flag, the elapsed checks and the
// helper's "within Ns" hint, which formats the bound as an integer, all agree.
func setupBound(t *testing.T) int {
	t.Helper()
	fake := fakeDeepSec(t, "exit 0\n")
	start := time.Now()
	res := runBounded(t, nil, "--total", "60", "--grace", "1", "--", fake)
	cost := time.Since(start)
	if res.code != 0 || res.summary["status"] != "ok" {
		t.Fatalf("calibration spawn did not complete, so it measured nothing: exit %d summary %v", res.code, res.summary)
	}
	bound := int(math.Ceil((4*cost + time.Second).Seconds()))
	t.Logf("calibration: spawn took %s, setup bound %ds", cost.Round(time.Millisecond), bound)
	return bound
}

func TestDeepSecBound(t *testing.T) {
	// The reported hang: login starts and never completes. The setup bound
	// must end it long before the total bound, and take the whole tree down.
	setup := setupBound(t)

	t.Run("stalled login is cut at the setup bound", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "child.pid")
		fake := fakeDeepSec(t, loginEvents+`echo 'waiting for device login' >&2
sleep 600 &
echo $! > "$CHILD_PID"
wait
`)
		res := runBounded(t, []string{"CHILD_PID=" + pidFile},
			"--total", "120", "--setup", strconv.Itoa(setup), "--grace", "1", "--", fake, "init", "--output", "jsonl")
		if res.code != 124 || res.summary["status"] != "setup_timeout" {
			t.Fatalf("exit %d summary %v, want 124 setup_timeout", res.code, res.summary)
		}
		if res.summary["phase"] != "login" {
			t.Fatalf("phase %v, want login", res.summary["phase"])
		}
		if hint, _ := res.summary["hint"].(string); !strings.Contains(hint, fmt.Sprintf("login phase within %ds", setup)) {
			t.Fatalf("hint %q does not name the phase and the %ds bound", hint, setup)
		}
		if res.elapsed > time.Duration(setup)*time.Second+20*time.Second {
			t.Fatalf("stalled login took %s to abort with a %ds setup bound", res.elapsed, setup)
		}
		waitGone(t, pidFile)
		if log, _ := os.ReadFile(res.log); !strings.Contains(string(log), `"phase":"login"`) {
			t.Fatalf("stdout was not kept in the log: %q", log)
		}
		if errLog, _ := os.ReadFile(res.log + ".stderr"); !strings.Contains(string(errLog), "device login") {
			t.Fatalf("stderr was not kept beside the log: %q", errLog)
		}
	})

	// Past login, deepsec's own --max-duration applies; the setup bound must
	// lift and only the total bound may stop the work.
	t.Run("work after login is cut only at the total bound", func(t *testing.T) {
		fake := fakeDeepSec(t, loginEvents+`echo '{"type":"setup_event","event":{"type":"phase-complete","phase":"login","durationMs":5}}'
echo '{"type":"setup_event","event":{"type":"phase-start","phase":"process","label":"Process"}}'
sleep 600
`)
		// Total stays above setup, so a setup bound that wrongly fired would
		// show as setup_timeout rather than hide inside the total.
		total := setup + 2
		res := runBounded(t, nil,
			"--total", strconv.Itoa(total), "--setup", strconv.Itoa(setup), "--grace", "1", "--", fake, "init", "--output", "jsonl")
		if res.code != 124 || res.summary["status"] != "timeout" || res.summary["phase"] != "process" {
			t.Fatalf("exit %d summary %v, want 124 timeout in process", res.code, res.summary)
		}
		totalDur := time.Duration(total) * time.Second
		if res.elapsed < totalDur || res.elapsed > totalDur+20*time.Second {
			t.Fatalf("elapsed %s, want the %ds total bound", res.elapsed, total)
		}
	})

	// A prompt must fail at once, not wait on a keypress: stdin is closed.
	t.Run("stdin is closed", func(t *testing.T) {
		fake := fakeDeepSec(t, `if read -r line; then exit 0; fi
exit 7
`)
		res := runBounded(t, nil, "--total", "30", "--", fake, "export", "--format", "json")
		if res.code != 7 || res.summary["status"] != "failed" {
			t.Fatalf("exit %d summary %v, want the command's own exit 7", res.code, res.summary)
		}
	})

	t.Run("completion passes through", func(t *testing.T) {
		fake := fakeDeepSec(t, `echo '[{"id":"f1"}]'
`)
		res := runBounded(t, nil, "--total", "30", "--", fake, "export", "--format", "json")
		if res.code != 0 || res.summary["status"] != "ok" {
			t.Fatalf("exit %d summary %v, want 0 ok", res.code, res.summary)
		}
		if log, _ := os.ReadFile(res.log); strings.TrimSpace(string(log)) != `[{"id":"f1"}]` {
			t.Fatalf("export output not in the log: %q", log)
		}
		// The line keeps the Python helper's json.dumps(sort_keys=True) shape.
		want := `deepsec-bounded: {"elapsed_s": `
		if !strings.HasPrefix(res.line, want) || !strings.HasSuffix(res.line, `, "exit_code": 0, "log": "`+res.log+`", "phase": null, "status": "ok"}`) {
			t.Fatalf("summary line %q lost the established shape", res.line)
		}
	})

	// A background child that keeps stdout open must not hold the helper past
	// the command's exit: it drains for the grace period, then clears the group.
	t.Run("exit with a lingering child reports the command's exit", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "child.pid")
		fake := fakeDeepSec(t, `sleep 600 &
echo $! > "$CHILD_PID"
exit 5
`)
		res := runBounded(t, []string{"CHILD_PID=" + pidFile}, "--total", "60", "--grace", "1", "--", fake, "export")
		if res.code != 5 || res.summary["status"] != "failed" {
			t.Fatalf("exit %d summary %v, want the command's own exit 5", res.code, res.summary)
		}
		if res.elapsed > 20*time.Second {
			t.Fatalf("took %s with a 1s grace", res.elapsed)
		}
		waitGone(t, pidFile)
	})

	// I8: on Actions the threat-model agent ran out of its 40 turns on a large
	// repo and deepsec said only "Claude setup task failed". The summary must
	// name the phase and point at the pattern scan and review that still work;
	// a refused credential gets its own hint, since the review would fail too.
	t.Run("failed info phase carries a hint", func(t *testing.T) {
		infoFails := func(msg string) string {
			return loginEvents + `echo '{"type":"setup_event","event":{"type":"phase-complete","phase":"login","durationMs":1}}'
echo '{"type":"setup_event","event":{"type":"phase-start","phase":"info","label":"Threat model"}}'
echo '{"type":"setup_event","event":{"type":"log","phase":"info","level":"info","message":"Read: crates/server/src/http.rs"}}'
echo '{"type":"setup_event","event":{"type":"phase-error","phase":"info","message":"` + msg + `"}}'
exit 1
`
		}
		for _, tc := range []struct{ msg, want string }{
			{"Claude setup task failed", "deepsec scan and deepsec process"},
			{"Claude Code returned an error result: Failed to authenticate. API Error: 401 OAuth access token is invalid.", "credential"},
		} {
			fake := fakeDeepSec(t, infoFails(tc.msg))
			res := runBounded(t, nil, "--total", "30", "--setup", "30", "--", fake, "init", "--output", "jsonl")
			if res.code != 1 || res.summary["status"] != "failed" || res.summary["phase"] != "info" || res.summary["last_message"] != tc.msg {
				t.Fatalf("exit %d summary %v, want 1 failed in info with %q", res.code, res.summary, tc.msg)
			}
			if hint, _ := res.summary["hint"].(string); !strings.Contains(hint, tc.want) {
				t.Errorf("hint %q for %q does not mention %q", hint, tc.msg, tc.want)
			}
		}
		// Other failures keep the established shape, with no hint.
		fake := fakeDeepSec(t, loginEvents+`exit 1
`)
		res := runBounded(t, nil, "--total", "30", "--setup", "30", "--", fake, "init", "--output", "jsonl")
		if _, ok := res.summary["hint"]; ok || res.summary["phase"] != "login" {
			t.Fatalf("summary %v, want a failure in login without a hint", res.summary)
		}
	})

	t.Run("missing command is reported", func(t *testing.T) {
		res := runBounded(t, nil, "--total", "30", "--", filepath.Join(t.TempDir(), "no-deepsec"))
		if res.code != 127 || res.summary["status"] != "not_found" {
			t.Fatalf("exit %d summary %v, want 127 not_found", res.code, res.summary)
		}
		res = runBounded(t, nil, "--total", "30", "--", "no-such-deepsec-on-path")
		if res.code != 127 || res.summary["status"] != "not_found" {
			t.Fatalf("bare name: exit %d summary %v, want 127 not_found", res.code, res.summary)
		}
	})

	// The setup bound reads phases from JSONL; without it a healthy run would
	// look stuck in setup and be killed.
	t.Run("setup bound requires jsonl output", func(t *testing.T) {
		res := runBounded(t, nil, "--total", "30", "--setup", "5", "--", "true", "init")
		if res.code != 2 {
			t.Fatalf("exit %d, want usage error 2", res.code)
		}
	})
}

// Aeon Next cancelling the run sends TERM to the helper; the helper must take
// the command's whole group down with it and exit 128+15.
func TestDeepSecBoundForwardsStopSignal(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	t.Setenv("CHILD_PID", pidFile)
	fake := fakeDeepSec(t, `sleep 600 &
echo $! > "$CHILD_PID"
wait
`)
	o, err := ParseArgs([]string{"--total", "120", "--grace", "1", "--log", filepath.Join(t.TempDir(), "log"), "--", fake})
	if err != nil {
		t.Fatal(err)
	}
	sigs := make(chan os.Signal, 1)
	o.Signals = sigs
	go func() {
		for i := 0; i < 100; i++ {
			if _, err := os.Stat(pidFile); err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		sigs <- syscall.SIGTERM
	}()
	var stdout bytes.Buffer
	start := time.Now()
	code, err := Run(o, &stdout)
	if err != nil {
		t.Fatal(err)
	}
	if code != 128+int(syscall.SIGTERM) {
		t.Fatalf("exit %d, want %d", code, 128+int(syscall.SIGTERM))
	}
	if stdout.Len() != 0 {
		t.Fatalf("a stopped helper printed %q, want no summary", stdout.String())
	}
	if time.Since(start) > 20*time.Second {
		t.Fatalf("stop took %s", time.Since(start))
	}
	waitGone(t, pidFile)
}

func TestParseArgs(t *testing.T) {
	o, err := ParseArgs([]string{"--total=1500", "--setup", "300", "--log", "/x/l.jsonl", "--", "deepsec", "init", "--output", "jsonl"})
	if err != nil {
		t.Fatal(err)
	}
	if o.Total != 1500*time.Second || o.Setup != 300*time.Second || o.Grace != 10*time.Second || o.Log != "/x/l.jsonl" {
		t.Fatalf("parsed %+v", o)
	}
	if strings.Join(o.Cmd, " ") != "deepsec init --output jsonl" {
		t.Fatalf("cmd %q", o.Cmd)
	}
	for _, bad := range [][]string{
		{"--log", "l", "--", "true"},                    // --total missing
		{"--total", "5", "--", "true"},                  // --log missing
		{"--total", "0", "--log", "l", "--", "true"},    // not positive
		{"--total", "x", "--log", "l", "--", "true"},    // not a number
		{"--total", "5", "--log", "l", "--"},            // no command
		{"--total", "5", "--log", "l", "--bogus", "--"}, // unknown flag
		{"--total"}, // flag without value
	} {
		if _, err := ParseArgs(bad); err == nil {
			t.Errorf("ParseArgs(%q) accepted a bad invocation", bad)
		}
	}
}

func TestPyJSONMatchesPythonDumps(t *testing.T) {
	got := pyJSON(map[string]any{
		"status": "timeout", "exit_code": 124, "elapsed_s": 3.0, "phase": nil,
		"last_message": "caf\u00e9 \"q\" \\ \n <x> \U0001F600",
	})
	// python3 -c 'import json;print(json.dumps({...}, sort_keys=True))'
	want := `{"elapsed_s": 3.0, "exit_code": 124, "last_message": "caf\u00e9 \"q\" \\ \n <x> \ud83d\ude00", "phase": null, "status": "timeout"}`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	for f, want := range map[float64]string{0: "0.0", 12.3: "12.3", 1500: "1500.0", 1e16: "1e+16"} {
		if got := pyFloat(f); got != want {
			t.Errorf("pyFloat(%v) = %q, want %q", f, got, want)
		}
	}
}

// --keep fits each step before the part of the run the skill keeps for its
// hunters, verifiers and write-up, so a long deepsec step can no longer be a
// reason to skip deepsec: the helper shortens it instead, and refuses to start
// a step with no time left.
func TestDeepSecBoundKeepsRunDeadline(t *testing.T) {
	deadline := func(d time.Duration) string {
		return RunDeadlineEnv + "=" + time.Now().Add(d).UTC().Format(time.RFC3339)
	}
	t.Run("caps total", func(t *testing.T) {
		old := minStep
		t.Cleanup(func() { minStep = old })
		minStep = time.Second
		fake := fakeDeepSec(t, "sleep 30\n")
		res := runBounded(t, []string{deadline(1000 * time.Second)}, "--total", "1500", "--keep", "998", "--grace", "1", "--", fake)
		// 1000s to the deadline, 998s kept: about 2s (the RFC 3339 second
		// rounding can take one) instead of 1500s.
		if res.summary["status"] != "timeout" || res.code != 124 || res.elapsed > 10*time.Second {
			t.Fatalf("got %v code %d after %s", res.summary, res.code, res.elapsed)
		}
		if res.summary["capped_by"] != "run deadline" {
			t.Errorf("summary does not say the deadline capped it: %v", res.summary)
		}
	})
	t.Run("no time", func(t *testing.T) {
		fake := fakeDeepSec(t, "echo ran > \"$0.ran\"\n")
		res := runBounded(t, []string{deadline(10 * time.Minute)}, "--total", "300", "--keep", "900", "--", fake)
		if res.summary["status"] != "no_time" || res.code != 124 {
			t.Fatalf("got %v code %d", res.summary, res.code)
		}
		if _, err := os.Stat(fake + ".ran"); err == nil {
			t.Error("a step with no time left was started")
		}
	})
	t.Run("room left keeps total", func(t *testing.T) {
		fake := fakeDeepSec(t, "exit 0\n")
		res := runBounded(t, []string{deadline(time.Hour)}, "--total", "300", "--keep", "900", "--", fake)
		if res.summary["status"] != "ok" || res.summary["capped_by"] != nil {
			t.Fatalf("got %v", res.summary)
		}
	})
	t.Run("no deadline", func(t *testing.T) {
		fake := fakeDeepSec(t, "exit 0\n")
		res := runBounded(t, []string{RunDeadlineEnv + "="}, "--total", "300", "--keep", "900", "--", fake)
		if res.summary["status"] != "ok" {
			t.Fatalf("an unset deadline must leave --total as given: %v", res.summary)
		}
	})
}

// deepsec 2.3 finds its package manager with `npm --version` under a 3 s
// timeout; nine nested scans started together on a 2-vCPU runner missed it
// with npm on PATH. The helper retries such
// an install failure once.
func TestDeepSecBoundRetriesMissedNPMProbe(t *testing.T) {
	old := installRetryWait
	t.Cleanup(func() { installRetryWait = old })
	installRetryWait = 10 * time.Millisecond
	const missed = `echo '{"type":"setup_event","event":{"type":"phase-start","phase":"install","label":"Install"}}'
echo '{"type":"setup_event","event":{"type":"phase-error","phase":"install","message":"Deepsec requires pnpm or npm, but neither command is available on PATH"}}'
exit 1
`
	count := func(t *testing.T, file string) int {
		t.Helper()
		raw, _ := os.ReadFile(file)
		return strings.Count(string(raw), "x")
	}

	t.Run("a second try that finds npm succeeds", func(t *testing.T) {
		calls := filepath.Join(t.TempDir(), "calls")
		fake := fakeDeepSec(t, `printf x >> "$CALLS"
if [ "$(wc -c < "$CALLS")" -lt 2 ]; then
`+missed+`fi
echo '{"type":"setup_event","event":{"type":"phase-start","phase":"install","label":"Install"}}'
echo '{"type":"setup_event","event":{"type":"phase-complete","phase":"install","durationMs":5}}'
`)
		res := runBounded(t, []string{"CALLS=" + calls}, "--total", "60", "--", fake, "init", "--output", "jsonl")
		if res.code != 0 || res.summary["status"] != "ok" || res.summary["retried"] != float64(1) {
			t.Fatalf("exit %d summary %v, want ok after one retry", res.code, res.summary)
		}
		if first, _ := res.summary["first_attempt"].(string); !strings.Contains(first, "requires pnpm or npm") {
			t.Fatalf("first_attempt %q does not keep the first failure", first)
		}
		if n := count(t, calls); n != 2 {
			t.Fatalf("deepsec ran %d times, want 2", n)
		}
	})

	t.Run("a second miss fails with a hint and no third try", func(t *testing.T) {
		calls := filepath.Join(t.TempDir(), "calls")
		fake := fakeDeepSec(t, `printf x >> "$CALLS"
`+missed)
		res := runBounded(t, []string{"CALLS=" + calls}, "--total", "60", "--", fake, "init", "--output", "jsonl")
		if res.code != 1 || res.summary["status"] != "failed" || res.summary["phase"] != "install" || res.summary["retried"] != float64(1) {
			t.Fatalf("exit %d summary %v, want failed in install after one retry", res.code, res.summary)
		}
		if hint, _ := res.summary["hint"].(string); !strings.Contains(hint, "npm --version") {
			t.Fatalf("hint %q does not explain the probe", hint)
		}
		if n := count(t, calls); n != 2 {
			t.Fatalf("deepsec ran %d times, want 2", n)
		}
	})

	t.Run("other failures are not retried", func(t *testing.T) {
		calls := filepath.Join(t.TempDir(), "calls")
		fake := fakeDeepSec(t, `printf x >> "$CALLS"
echo '{"type":"setup_event","event":{"type":"phase-start","phase":"install","label":"Install"}}'
echo '{"type":"setup_event","event":{"type":"phase-error","phase":"install","message":"npm ERR! code E404"}}'
exit 1
`)
		res := runBounded(t, []string{"CALLS=" + calls}, "--total", "60", "--", fake, "init", "--output", "jsonl")
		if res.code != 1 || res.summary["retried"] != nil {
			t.Fatalf("exit %d summary %v, want one failed attempt", res.code, res.summary)
		}
		if n := count(t, calls); n != 1 {
			t.Fatalf("deepsec ran %d times, want 1", n)
		}
	})
}
