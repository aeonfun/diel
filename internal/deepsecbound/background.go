package deepsecbound

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A background step lets a scanner skill run deepsec while its hunters work,
// instead of blocking the run for up to the whole --total first. omp's shell
// kills a call's process group and descendants when it tears the call's shell
// down, and Aeon Next turns omp's own background jobs off (an unjoined job
// fails the run), so a plain `cmd &` does not reliably outlive the call that
// started it. --background therefore re-runs this helper in a new session
// (setsid), out of the shell's group and, once the starter exits, out of its
// descendant tree. The detached helper bounds the command exactly as the
// foreground form does and writes its summary line to the state file, and
// --wait STATE, from any later call, blocks until that line is there and
// prints it as its own. The bounds, the --keep fit and the exit codes are the
// foreground ones.

// selfCommand is the argv that re-runs this helper; tests swap in the test
// binary.
var selfCommand = func() ([]string, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return []string{exe, "tool", "deepsec-bounded"}, nil
}

// readyTimeout bounds how long Start waits for the detached helper to record
// that it is running.
var readyTimeout = 30 * time.Second

// waitPoll is how often Wait reads the state file.
var waitPoll = time.Second

// waitSlack is how long past a step's planned end Wait still waits for its
// summary before it stops the step itself.
var waitSlack = time.Minute

// bgState is the state file: "running" while the step runs, then "done" with
// the summary line and the exit code --wait returns.
type bgState struct {
	Status    string `json:"status"`
	PID       int    `json:"pid,omitempty"`
	StartedAt string `json:"started_at,omitempty"`
	EndsBy    string `json:"ends_by,omitempty"`
	Log       string `json:"log,omitempty"`
	Code      int    `json:"code"`
	Summary   string `json:"summary,omitempty"`
}

// Start launches o's command as a detached background step and prints one
// summary line with status "started" (or "failed" when the helper never came
// up). It does not wait for the command.
func Start(o Options, stdout io.Writer) (int, error) {
	summary := func(status string, code int, extra map[string]any) int {
		out := map[string]any{"status": status, "exit_code": code, "state": o.Background, "log": o.Log}
		for k, v := range extra {
			out[k] = v
		}
		fmt.Fprintln(stdout, SummaryPrefix+pyJSON(out))
		return code
	}
	if err := os.Remove(o.Background); err != nil && !os.IsNotExist(err) {
		return 1, err
	}
	argv, err := selfCommand()
	if err != nil {
		return 1, err
	}
	argv = append(argv, detachedArgs(o)...)
	pr, pw, err := os.Pipe()
	if err != nil {
		return 1, err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin = nil
	cmd.Stdout = pw
	cmd.Stderr = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		return summary("failed", 1, map[string]any{"error": err.Error()}), nil
	}
	pw.Close()
	ready := make(chan bool, 1)
	go func() {
		line, _ := bufio.NewReader(pr).ReadString('\n')
		pr.Close()
		ready <- strings.TrimSpace(line) == "ready"
	}()
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	t := time.NewTimer(readyTimeout)
	defer t.Stop()
	select {
	case ok := <-ready:
		if ok {
			return summary("started", 0, map[string]any{"pid": cmd.Process.Pid}), nil
		}
	case <-t.C:
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	<-exited
	return summary("failed", 1, map[string]any{"hint": "the background helper did not start; run the step in the foreground"}), nil
}

// detachedArgs rebuilds the flags for the detached helper from o.
func detachedArgs(o Options) []string {
	f := func(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', -1, 64) }
	args := []string{"--run-state", o.Background, "--total", f(o.Total), "--grace", f(o.Grace), "--log", o.Log}
	if o.Setup > 0 {
		args = append(args, "--setup", strconv.FormatFloat(o.setupSecs, 'f', -1, 64))
	}
	if o.Keep > 0 {
		args = append(args, "--keep", f(o.Keep))
	}
	return append(append(args, "--"), o.Cmd...)
}

// runDetached is the detached helper: it records that it runs, tells Start so
// on stdout, then runs the bounded command and records the summary.
func runDetached(o Options) (int, error) {
	path := o.runState
	o.runState = ""
	start := time.Now()
	if err := writeState(path, bgState{
		Status:    "running",
		PID:       os.Getpid(),
		StartedAt: start.UTC().Format(time.RFC3339),
		EndsBy:    start.Add(o.Total + 2*o.Grace).UTC().Format(time.RFC3339),
		Log:       o.Log,
	}); err != nil {
		return 1, err
	}
	fmt.Fprintln(os.Stdout, "ready")
	os.Stdout.Close()
	var buf bytes.Buffer
	code, err := Run(o, &buf)
	line := strings.TrimSpace(buf.String())
	if line == "" {
		info := map[string]any{"status": "failed", "exit_code": code, "log": o.Log}
		if err != nil {
			info["error"] = err.Error()
		} else {
			info["hint"] = fmt.Sprintf("the background step was stopped by signal %d", code-128)
		}
		line = SummaryPrefix + pyJSON(info)
	}
	return code, writeState(path, bgState{Status: "done", Code: code, Summary: line})
}

// Wait blocks until the background step recorded in path is done, prints its
// summary line and returns its exit code. A step whose helper is gone without
// a summary, or that runs past its planned end, is reported as failed or
// timeout instead of being waited on forever.
func Wait(path string, stdout io.Writer) (int, error) {
	report := func(status string, code int, hint string) int {
		fmt.Fprintln(stdout, SummaryPrefix+pyJSON(map[string]any{"status": status, "exit_code": code, "state": path, "hint": hint}))
		return code
	}
	var giveUp time.Time
	for {
		st, err := readState(path)
		if err != nil {
			if os.IsNotExist(err) {
				return report("failed", 1, "no background step recorded in this state file; start it with --background"), nil
			}
			return 1, err
		}
		if st.Status == "done" {
			fmt.Fprintln(stdout, st.Summary)
			return st.Code, nil
		}
		if st.PID <= 0 || syscall.Kill(st.PID, 0) != nil {
			// The helper writes "done" before it exits; read once more in
			// case it finished between the two reads.
			if st2, err := readState(path); err == nil && st2.Status == "done" {
				fmt.Fprintln(stdout, st2.Summary)
				return st2.Code, nil
			}
			return report("failed", 1, "the background helper exited without a summary"), nil
		}
		if giveUp.IsZero() {
			giveUp = time.Now().Add(waitSlack)
			if end, err := time.Parse(time.RFC3339, st.EndsBy); err == nil {
				giveUp = end.Add(waitSlack)
			}
		}
		if time.Now().After(giveUp) {
			// TERM makes the helper stop its command's whole group.
			_ = syscall.Kill(st.PID, syscall.SIGTERM)
			return report("timeout", 124, "the background step ran past its planned end and was stopped"), nil
		}
		time.Sleep(waitPoll)
	}
}

func readState(path string) (bgState, error) {
	var st bgState
	raw, err := os.ReadFile(path)
	if err != nil {
		return st, err
	}
	return st, json.Unmarshal(raw, &st)
}

// writeState replaces the state file in one rename, so Wait never reads half
// of it.
func writeState(path string, st bgState) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}
