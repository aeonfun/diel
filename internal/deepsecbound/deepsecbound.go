// Package deepsecbound runs one deepsec command under a hard wall clock and
// reports how it ended. It backs `aeon tool deepsec-bounded`, which a
// scanner skill calls from the model's shell.
//
// deepsec's own --max-duration is only checked after its install and login
// phases, and the login phase is awaited without the duration signal. A direct
// or custom model route that still falls into Vercel device login therefore
// waits forever, with nothing but the skill's whole run deadline to stop it
// (#342). This helper owns the bound instead:
//
//	--total   hard wall clock for the whole command, dependency setup included
//	--setup   seconds allowed until the login phase completes (0 = not bounded
//	          separately); needs `--output jsonl` so the phases can be read
//	--keep    seconds of the run's own deadline ($AEON_RUN_DEADLINE) to
//	          leave untouched: --total shrinks to fit before them, and a step
//	          with under a minute left is not started (status no_time)
//	--background STATE
//	          start the bounded command detached from the caller's shell and
//	          return at once; the caller joins it later with --wait STATE
//	          (see background.go)
//
// The command runs in the foreground with stdin closed (a prompt fails at once
// instead of waiting for a keypress) in a process group of its own, so a
// timeout kills npm, node and anything they spawned, not just the first
// process. An install that failed only because deepsec's 3 s `npm --version`
// probe got no answer (a loaded host) is retried once ("retried": 1). Output
// goes to --log (stderr to <log>.stderr), never to this process's stdout,
// which carries exactly one summary line:
//
//	deepsec-bounded: {"status": "ok|failed|timeout|setup_timeout|not_found|no_time", ...}
//
// Exit code: the command's own on completion, 124 on either timeout or
// no_time, 127 when
// the command is missing, 2 on a usage error, 128+N when stopped by signal N.
package deepsecbound

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Usage is the argument synopsis after `aeon tool deepsec-bounded`.
const Usage = "--total SECONDS [--setup SECONDS] [--keep SECONDS] [--grace SECONDS] [--background STATE] --log FILE -- <command> [args...] | --wait STATE"

// RunDeadlineEnv is the run's deadline (RFC 3339, UTC) Aeon Next gives the
// skill's shell; --keep measures from it.
const RunDeadlineEnv = "AEON_RUN_DEADLINE"

// minStep is the least time a step is started with under --keep. A variable
// so tests can lower it.
var minStep = time.Minute

// SummaryPrefix starts the single line written to stdout.
const SummaryPrefix = "deepsec-bounded: "

// installRetryWait is the pause before the one retry of an install that
// missed deepsec's package-manager probe. A variable so tests can lower it.
var installRetryWait = 10 * time.Second

// npmProbeMessage is what deepsec 2.3 reports when neither `pnpm --version`
// nor `npm --version` answered with status 0 inside its 3 s spawnSync timeout.
const npmProbeMessage = "requires pnpm or npm"

// setupPhases are the phases deepsec runs before its duration limit applies.
var setupPhases = map[string]bool{"scaffold": true, "install": true, "login": true}

// Options is one bounded invocation.
type Options struct {
	Total time.Duration // hard wall clock; must be positive
	Setup time.Duration // until the login phase completes; 0 = not bounded separately
	Grace time.Duration // between TERM and KILL
	// Keep is how much of the run's deadline to leave for the rest of the
	// skill; 0 = the deadline does not shrink Total.
	Keep time.Duration
	// Deadline is the run's deadline; zero = none known. ParseArgs reads it
	// from RunDeadlineEnv when --keep is given.
	Deadline time.Time
	Log      string // receives the command's stdout; stderr goes to Log+".stderr"
	Cmd      []string
	// Background, when set, starts the bounded command detached and records
	// its state in this file; Wait joins it from a later shell call.
	Background string
	// Wait joins the background step whose state file this is.
	Wait string
	// runState is the detached helper's own side of --background.
	runState string

	// Signals, when set, replaces the process's own TERM/INT/HUP subscription
	// (tests inject one). A signal received stops the command's group and
	// returns 128+N without a summary line.
	Signals <-chan os.Signal
	// setupSecs keeps --setup exactly as given, for the hint's int(seconds).
	setupSecs float64
}

// UsageError is a bad invocation; Main reports it and exits 2.
type UsageError struct{ msg string }

func (e UsageError) Error() string { return e.msg }

// ParseArgs reads the flags before the command. Flags take `--flag value` or
// `--flag=value`; the command starts after `--` or at the first non-flag word.
func ParseArgs(args []string) (Options, error) {
	var o Options
	var total, setup, grace, keep = math.NaN(), 0.0, 10.0, 0.0
	haveLog, others := false, false
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		name, val, hasVal := strings.Cut(a, "=")
		switch name {
		case "--total", "--setup", "--keep", "--grace", "--log", "--background", "--wait", "--run-state":
		default:
			return o, UsageError{"unrecognized argument: " + a}
		}
		if !hasVal {
			if i+1 >= len(args) {
				return o, UsageError{"argument " + name + ": expected one argument"}
			}
			val = args[i+1]
			i++
		}
		i++
		switch name {
		case "--wait":
			o.Wait = val
			continue
		case "--background":
			o.Background, others = val, true
			continue
		case "--run-state":
			o.runState, others = val, true
			continue
		case "--log":
			o.Log, haveLog, others = val, true, true
			continue
		}
		others = true
		f, err := strconv.ParseFloat(val, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return o, UsageError{fmt.Sprintf("argument %s: invalid float value: %q", name, val)}
		}
		switch name {
		case "--total":
			total = f
		case "--setup":
			setup = f
		case "--grace":
			grace = f
		case "--keep":
			keep = f
		}
	}
	o.Cmd = args[i:]
	if o.Wait != "" {
		if others || len(o.Cmd) > 0 {
			return o, UsageError{"--wait takes only the state file of a --background step"}
		}
		return o, nil
	}
	if o.Background != "" && o.runState != "" {
		return o, UsageError{"--background and --run-state are exclusive"}
	}
	var missing []string
	if math.IsNaN(total) {
		missing = append(missing, "--total")
	}
	if !haveLog {
		missing = append(missing, "--log")
	}
	if len(missing) > 0 {
		return o, UsageError{"the following arguments are required: " + strings.Join(missing, ", ")}
	}
	if len(o.Cmd) == 0 {
		return o, UsageError{"missing command after --"}
	}
	if total <= 0 {
		return o, UsageError{"--total must be positive"}
	}
	if setup > 0 && !anyContains(o.Cmd, "jsonl") {
		return o, UsageError{"--setup reads deepsec's phases, so the command needs --output jsonl"}
	}
	o.Total = secs(total)
	if setup > 0 {
		o.Setup = secs(setup)
	}
	o.Grace = secs(math.Max(grace, 0))
	if keep > 0 {
		o.Keep = secs(keep)
		// An unset or unreadable deadline leaves --total as given: the run's
		// own timeout still stops everything.
		if d, err := time.Parse(time.RFC3339, os.Getenv(RunDeadlineEnv)); err == nil {
			o.Deadline = d
		}
	}
	o.setupSecs = setup
	return o, nil
}

// Main is the `aeon tool deepsec-bounded` entry point.
func Main(args []string, stdout, stderr io.Writer) int {
	o, err := ParseArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "usage: aeon tool deepsec-bounded %s\nerror: %v\n", Usage, err)
		return 2
	}
	var code int
	switch {
	case o.Wait != "":
		code, err = Wait(o.Wait, stdout)
	case o.Background != "":
		code, err = Start(o, stdout)
	case o.runState != "":
		code, err = runDetached(o)
	default:
		code, err = Run(o, stdout)
	}
	if err != nil {
		fmt.Fprintf(stderr, "aeon tool deepsec-bounded: %v\n", err)
	}
	return code
}

// Run executes o.Cmd under the bounds, writes the summary line to stdout and
// returns the exit code. An error means the log files could not be opened; no
// summary is written then and the code is 1.
func Run(o Options, stdout io.Writer) (int, error) {
	if o.setupSecs == 0 && o.Setup > 0 {
		o.setupSecs = o.Setup.Seconds()
	}
	summary := func(status string, code int, extra map[string]any) int {
		out := map[string]any{"status": status, "exit_code": code}
		for k, v := range extra {
			out[k] = v
		}
		fmt.Fprintln(stdout, SummaryPrefix+pyJSON(out))
		return code
	}

	start := time.Now()
	var capped map[string]any
	if o.Keep > 0 && !o.Deadline.IsZero() {
		left := o.Deadline.Sub(start) - o.Keep
		if left < minStep {
			return summary("no_time", 124, map[string]any{
				"left_s": math.Round(max(left, 0).Seconds()),
				"hint":   fmt.Sprintf("under %ds of the run is left before the last %ds this skill keeps for its own work; the step was not started", int(minStep.Seconds()), int(o.Keep.Seconds())),
			}), nil
		}
		if left < o.Total {
			o.Total = left
			capped = map[string]any{"total_s": math.Round(left.Seconds()), "capped_by": "run deadline"}
		}
	}
	status, code, info, err := runOnce(o, capped)
	if err != nil || status == "" {
		return code, err
	}
	// deepsec's probe times out on a loaded host (nested scans started side by
	// side on a 2-vCPU runner) and reports npm missing while it is on PATH. A
	// second try after a short pause usually gets its answer.
	if status == "failed" && missedNPMProbe(info) {
		first, _ := info["last_message"].(string)
		time.Sleep(installRetryWait)
		if left := o.Total - time.Since(start); left > installRetryWait {
			retry := o
			retry.Total = left
			status, code, info, err = runOnce(retry, capped)
			if err != nil || status == "" {
				return code, err
			}
			info["retried"] = 1
			info["first_attempt"] = first
			info["elapsed_s"] = math.Round(time.Since(start).Seconds()*10) / 10
		}
	}
	return summary(status, code, info), nil
}

// runOnce runs o.Cmd once under the bounds and returns how it ended. An empty
// status means a stop signal ended it (code 128+N, no summary); an error means
// the log files could not be opened.
func runOnce(o Options, capped map[string]any) (string, int, map[string]any, error) {
	start := time.Now()
	logf, err := os.Create(o.Log)
	if err != nil {
		return "", 1, nil, err
	}
	defer logf.Close()
	errf, err := os.Create(o.Log + ".stderr")
	if err != nil {
		return "", 1, nil, err
	}
	defer errf.Close()

	pr, pw, err := os.Pipe()
	if err != nil {
		return "", 1, nil, err
	}
	cmd := exec.Command(o.Cmd[0], o.Cmd[1:]...)
	cmd.Stdin = nil // the null device: a prompt fails at once
	cmd.Stdout = pw
	cmd.Stderr = errf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil { // also a bare name missing from PATH
		pr.Close()
		pw.Close()
		return "not_found", 127, map[string]any{"error": err.Error(), "log": o.Log}, nil
	}
	pw.Close() // the child holds the write end now; EOF comes when its tree closes it
	g := &group{pid: cmd.Process.Pid, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		g.state = cmd.ProcessState
		close(g.done)
	}()

	// Forward a stop request (Aeon Next cancelling the run) to the whole group.
	sigs := o.Signals
	if sigs == nil {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
		defer signal.Stop(ch)
		sigs = ch
	}

	// The reader keeps the log complete for as long as the command writes; once
	// Run is done it stops handing lines over but still copies to the log until
	// the pipe closes, and Run waits (briefly) for that before closing the log.
	lines := make(chan string)
	stop := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		defer pr.Close()
		r := bufio.NewReader(pr)
		for {
			raw, err := r.ReadBytes('\n')
			if len(raw) > 0 {
				_, _ = logf.Write(raw)
				select {
				case lines <- string(raw):
				case <-stop:
				}
			}
			if err != nil {
				close(lines)
				return
			}
		}
	}()
	defer func() {
		close(stop)
		t := time.NewTimer(time.Second)
		defer t.Stop()
		select {
		case <-readerDone:
		case <-t.C:
		}
	}()

	totalDeadline := start.Add(o.Total)
	var setupDeadline time.Time
	setupDone := o.Setup <= 0
	if !setupDone {
		setupDeadline = start.Add(o.Setup)
	}
	var phase, lastMessage, reason string
	// phases records how long each deepsec phase ran, by this helper's clock,
	// so the evidence shows where the time went and not only the last phase.
	var phases []map[string]any
	var openPhase string
	var openAt time.Time
	closePhase := func(at time.Time) {
		if openPhase == "" {
			return
		}
		phases = append(phases, map[string]any{"phase": openPhase, "s": math.Round(at.Sub(openAt).Seconds()*10) / 10})
		openPhase = ""
	}
	eof := false
	var exitedAt time.Time
	for {
		now := time.Now()
		deadline := totalDeadline
		if !setupDone && setupDeadline.Before(deadline) {
			deadline = setupDeadline
		}
		if !now.Before(deadline) {
			if setupDone || !now.Before(totalDeadline) {
				reason = "timeout"
			} else {
				reason = "setup_timeout"
			}
			break
		}
		if g.exited() {
			if eof {
				break
			}
			// The command is done but something it started still holds the
			// pipe: drain briefly, then clear the group and report the exit.
			if exitedAt.IsZero() {
				exitedAt = now
			}
			if now.Sub(exitedAt) > o.Grace {
				g.kill(o.Grace)
				break
			}
		}
		wait := min(500*time.Millisecond, deadline.Sub(now))
		timer := time.NewTimer(wait)
		var line string
		var ok, got bool
		select {
		case line, ok = <-lines:
			got = true
		case s := <-sigs:
			timer.Stop()
			g.kill(min(o.Grace, 2*time.Second))
			return "", 128 + signum(s), nil, nil
		case <-g.doneUntilSeen(exitedAt):
		case <-timer.C:
		}
		timer.Stop()
		if !got {
			continue
		}
		if !ok {
			eof = true
			lines = nil // a closed channel would spin the select
			continue
		}
		ev, isEvent := parseEvent(line)
		if !isEvent {
			continue
		}
		kind, _ := ev["type"].(string)
		evPhase, _ := ev["phase"].(string)
		if kind == "phase-start" && evPhase != "" {
			closePhase(time.Now())
			openPhase, openAt = evPhase, time.Now()
			phase = evPhase
			if !setupPhases[evPhase] {
				setupDone = true
			}
		} else if (kind == "phase-complete" || kind == "phase-skip") && evPhase == "login" {
			setupDone = true
		}
		if (kind == "phase-complete" || kind == "phase-skip" || kind == "phase-error") && evPhase != "" && evPhase == openPhase {
			closePhase(time.Now())
		}
		if kind == "log" || kind == "phase-error" {
			if msg, _ := ev["message"].(string); msg != "" {
				lastMessage = truncRunes(msg, 300)
			}
		}
	}

	elapsed := math.Round(time.Since(start).Seconds()*10) / 10
	info := map[string]any{"elapsed_s": elapsed, "log": o.Log}
	for k, v := range capped {
		info[k] = v
	}
	if phase != "" {
		info["phase"] = phase
	} else {
		info["phase"] = nil
	}
	if lastMessage != "" {
		info["last_message"] = lastMessage
	}
	closePhase(time.Now())
	if len(phases) > 0 {
		list := make([]any, len(phases))
		for i, p := range phases {
			list[i] = p
		}
		info["phases"] = list
	}
	if reason != "" {
		g.kill(o.Grace)
		if reason == "setup_timeout" {
			p := phase
			if p == "" {
				p = "first"
			}
			info["hint"] = fmt.Sprintf("setup did not finish its %s phase within %ds; in login this means the "+
				"model route fell back to Vercel login or device auth", p, int(o.setupSecs))
		}
		return reason, 124, info, nil
	}
	<-g.done
	code := exitCode(g.state)
	status := "failed"
	if code == 0 {
		status = "ok"
	} else if hint := failureHint(phase, lastMessage); hint != "" {
		info["hint"] = hint
	}
	return status, code, info, nil
}

func missedNPMProbe(info map[string]any) bool {
	msg, _ := info["last_message"].(string)
	return info["phase"] == "install" && strings.Contains(msg, npmProbeMessage)
}

// failureHint explains a failed info phase, the one deepsec's setup agent
// runs to write its threat model before any scan. deepsec 2.3 caps that agent
// at 40 turns with no flag to raise it, and reports any error result from the
// Claude agent (a large repository running out of turns is the usual one) only
// as "Claude setup task failed". The workspace is installed by then, so its
// pattern scan and AI review still run without the phase. A rejected model
// credential fails here too, in seconds, and the review would fail the same way.
func failureHint(phase, lastMessage string) string {
	if phase == "install" && strings.Contains(lastMessage, npmProbeMessage) {
		return "deepsec runs `npm --version` with a 3 s timeout to find npm, so a loaded host (several scans at once) " +
			"fails install this way even with npm on PATH; run fewer scans side by side"
	}
	if phase != "info" {
		return ""
	}
	low := strings.ToLower(lastMessage)
	for _, auth := range []string{"authenticat", "401", "403", "invalid api key"} {
		if strings.Contains(low, auth) {
			return "the info phase's first model call was refused; the route's credential is invalid or not accepted"
		}
	}
	return "deepsec's threat-model agent ended without a result (its fixed 40-turn cap on a large repository, " +
		"or another error result); the workspace is installed, so deepsec scan and deepsec process still run without it"
}

// group is the command's process group; its leader's pid is the pgid.
type group struct {
	pid   int
	done  chan struct{} // closed once the leader is reaped
	state *os.ProcessState
}

func (g *group) exited() bool {
	select {
	case <-g.done:
		return true
	default:
		return false
	}
}

// doneUntilSeen wakes the loop when the leader exits, but only until that has
// been seen once; after that the loop is draining the pipe and polls instead.
func (g *group) doneUntilSeen(exitedAt time.Time) <-chan struct{} {
	if !exitedAt.IsZero() || g.exited() {
		return nil
	}
	return g.done
}

// kill TERMs the group, then KILLs whatever is left: the leader may be gone
// while children it started still run in its group.
func (g *group) kill(grace time.Duration) {
	_ = syscall.Kill(-g.pid, syscall.SIGTERM)
	g.waitLeader(grace)
	_ = syscall.Kill(-g.pid, syscall.SIGKILL)
	g.waitLeader(grace)
}

func (g *group) waitLeader(d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-g.done:
	case <-t.C:
	}
}

// exitCode matches Python's Popen.returncode: the exit status, or -N when the
// command died from signal N.
func exitCode(ps *os.ProcessState) int {
	if ps == nil {
		return -1
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return -int(ws.Signal())
	}
	return ps.ExitCode()
}

func signum(s os.Signal) int {
	if n, ok := s.(syscall.Signal); ok {
		return int(n)
	}
	return int(syscall.SIGTERM)
}

// parseEvent returns deepsec's setup event object from one JSONL line.
func parseEvent(line string) (map[string]any, bool) {
	var obj map[string]any
	if err := json.Unmarshal([]byte(line), &obj); err != nil {
		return nil, false
	}
	if t, _ := obj["type"].(string); t != "setup_event" {
		return nil, false
	}
	ev, ok := obj["event"].(map[string]any)
	return ev, ok
}

func anyContains(args []string, sub string) bool {
	for _, a := range args {
		if strings.Contains(a, sub) {
			return true
		}
	}
	return false
}

func secs(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }

func truncRunes(s string, n int) string {
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}
