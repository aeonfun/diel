package mcpproxy

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/aeonfun/aeon-next/internal/omp"
)

// ShutdownGrace is how long a backend gets to exit by itself once the proxy
// closes its stdin, and how long the proxy then waits for the backend's stdout
// to close, before it kills the backend's process tree.
var ShutdownGrace = 2 * time.Second

// Backend is the real MCP server a proxy speaks to, started in a process group
// of its own so the proxy can end it together with whatever it spawned (a
// browser-use server's Chrome, for one) once the proxy's client is gone.
type Backend struct {
	Stdin  io.WriteCloser
	Stdout *os.File
	cmd    *exec.Cmd
	exited chan struct{}
	err    error
}

// StartBackend starts realCmd with the proxy's environment. Its stdout is a
// plain pipe the proxy owns, not exec's StdoutPipe, so the backend can be
// waited on while the proxy still reads what it printed.
func StartBackend(realCmd string, realArgs []string) (*Backend, error) {
	cmd := exec.Command(realCmd, realArgs...)
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout = pw
	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return nil, fmt.Errorf("start backend mcp server %q: %w", realCmd, err)
	}
	_ = pw.Close()
	b := &Backend{Stdin: stdin, Stdout: pr, cmd: cmd, exited: make(chan struct{})}
	go func() {
		b.err = cmd.Wait()
		close(b.exited)
	}()
	return b, nil
}

// Kill ends the backend's whole process tree at once. Safe to call more than
// once and after the backend exited.
func (b *Backend) Kill() {
	select {
	case <-b.exited:
		// Its own group may still hold a process it left behind.
		_ = syscall.Kill(-b.cmd.Process.Pid, syscall.SIGKILL)
	default:
		_ = omp.KillTree(b.cmd.Process.Pid)
	}
}

// Shutdown ends the backend after the proxy's client closed its stream (or the
// proxy was told to stop): it closes the backend's stdin, gives it
// ShutdownGrace to exit by itself, then kills its process tree, and waits until
// pumpDone says the proxy has read the backend's stdout to its end. A process
// outside the tree that still holds that pipe cannot keep the proxy alive: the
// proxy closes its end after another ShutdownGrace. It returns the backend's
// exit error when it exited by itself, and nil when the proxy had to kill it.
func (b *Backend) Shutdown(pumpDone <-chan struct{}) error {
	_ = b.Stdin.Close()
	self := true
	select {
	case <-b.exited:
	case <-time.After(ShutdownGrace):
		self = false
	}
	b.Kill()
	<-b.exited
	select {
	case <-pumpDone:
	case <-time.After(ShutdownGrace):
		_ = b.Stdout.Close()
		<-pumpDone
	}
	_ = b.Stdout.Close()
	if !self {
		return nil
	}
	return b.err
}
