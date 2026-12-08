// Package procgroup bounds a shell subprocess to its context: the command runs
// in its own process group and a cancel or timeout kills the whole group.
// Killing only the shell leaves its children holding the output pipe open, so
// the call would block until they exit.
package procgroup

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// WaitDelay is how long Wait lingers on the output pipes after the kill, for a
// descendant that escaped the group (setsid) and still holds them.
const WaitDelay = 10 * time.Second

// Bound makes cmd lead its own process group and kills that group when its
// context ends. Call it before cmd starts.
func Bound(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = WaitDelay
}

// Reap SIGKILLs whatever is left in cmd's process group after cmd has returned:
// a shell that exits 0 can leave a background child (`sleep 30 &`) running.
// Bound gave the group the shell's pid; Wait has reaped the shell, so the
// negative-pid signal reaches only strays, and an empty group (ESRCH) is
// ignored. Mirrors omp's reapProcessGroup.
func Reap(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// CombinedOutput runs a Bound cmd like exec.Cmd.CombinedOutput, then reaps its
// group. Output goes through a pipe the caller owns: exec's own pipe makes Wait
// block until every holder exits, so a background child would stall the call
// for WaitDelay and outlive it. Here Wait returns when the shell exits, Reap
// kills the rest, and the drain is bounded by WaitDelay for a descendant that
// escaped the group (setsid) and still holds the pipe.
func CombinedOutput(cmd *exec.Cmd) ([]byte, error) {
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	drained := make(chan struct{})
	go func() {
		_, _ = io.Copy(&buf, pr)
		close(drained)
	}()
	cmd.Stdout, cmd.Stderr = pw, pw
	err = cmd.Start()
	_ = pw.Close() // the child holds its own copy
	if err == nil {
		err = cmd.Wait()
		Reap(cmd)
	}
	select {
	case <-drained:
	case <-time.After(WaitDelay):
		_ = pr.Close()
		<-drained
		if err == nil {
			err = exec.ErrWaitDelay
		}
	}
	_ = pr.Close()
	return buf.Bytes(), err
}
