//go:build darwin

package runner

import (
	"bytes"
	"fmt"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// processStartToken is when pid started, as the kernel records it. Two reads
// of the same live process agree; a pid reused by a later process does not.
func processStartToken(pid int) (string, error) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return "", err
	}
	if int(kp.Proc.P_pid) != pid {
		return "", fmt.Errorf("no process %d", pid)
	}
	t := kp.Proc.P_starttime
	return fmt.Sprintf("%d.%06d", t.Sec, t.Usec), nil
}

// processExecutable is the absolute path pid was started from, read from the
// kernel (kern.procargs2: argc, then the exec path).
func processExecutable(pid int) (string, error) {
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return "", err
	}
	if len(raw) < 5 {
		return "", fmt.Errorf("no arguments for process %d", pid)
	}
	path := raw[4:]
	if i := bytes.IndexByte(path, 0); i >= 0 {
		path = path[:i]
	}
	p := string(path)
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("process %d was started from a relative path %q", pid, p)
	}
	return filepath.Clean(p), nil
}

// szomb is the kernel's process state for an exited process its parent has not
// yet waited on (SZOMB in <sys/proc.h>).
const szomb = 5

// processIsZombie reports whether pid has exited but not been reaped. A state
// that cannot be read answers false, so the caller keeps treating pid as alive.
func processIsZombie(pid int) bool {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(kp.Proc.P_pid) != pid {
		return false
	}
	return kp.Proc.P_stat == szomb
}
