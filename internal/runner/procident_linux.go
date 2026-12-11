//go:build linux

package runner

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// processStartToken is when pid started, as the kernel records it: the boot
// it started in and its start time in clock ticks since that boot. Two reads of
// the same live process agree; a pid reused by a later process does not.
func processStartToken(pid int) (string, error) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", err
	}
	// The command name (field 2) is in parentheses and may hold spaces or ')';
	// the fields after the last ')' start at field 3, and starttime is field 22.
	i := bytes.LastIndexByte(raw, ')')
	if i < 0 {
		return "", fmt.Errorf("unreadable /proc/%d/stat", pid)
	}
	fields := strings.Fields(string(raw[i+1:]))
	if len(fields) < 20 {
		return "", fmt.Errorf("unreadable /proc/%d/stat", pid)
	}
	boot, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(boot)) + "/" + fields[19], nil
}

// processExecutable is the absolute path of the binary pid runs. A binary
// replaced on disk since it started reads back with a " (deleted)" suffix.
// The engine makes itself non-dumpable (secrets.HideEngineProcess), so its
// exe link is closed to another engine process; the kernel's copy of the
// path it was started from (argv[0] in /proc/<pid>/cmdline, which only that
// process can rewrite) stands in, resolved the way the exe link is.
func processExecutable(pid int) (string, error) {
	p, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	if os.IsPermission(err) {
		return startedFrom(pid)
	}
	if err != nil {
		return "", err
	}
	p = strings.TrimSuffix(p, " (deleted)")
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("process %d has no absolute executable path", pid)
	}
	return filepath.Clean(p), nil
}

// processIsZombie reports whether pid has exited but not been reaped (state 'Z'
// in /proc/<pid>/stat). A state that cannot be read answers false, so the
// caller keeps treating pid as alive.
func processIsZombie(pid int) bool {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	i := bytes.LastIndexByte(raw, ')')
	if i < 0 {
		return false
	}
	fields := strings.Fields(string(raw[i+1:]))
	return len(fields) > 0 && fields[0] == "Z"
}

// startedFrom is the symlink-free path in pid's argv[0]. A bare name (a
// `diel run` typed in a shell) is looked up on this process's PATH, which
// the operator's engine processes share; any other relative path is refused.
func startedFrom(pid int) (string, error) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return "", err
	}
	if i := bytes.IndexByte(raw, 0); i >= 0 {
		raw = raw[:i]
	}
	p := string(raw)
	if p != "" && !strings.ContainsRune(p, '/') {
		if found, err := exec.LookPath(p); err == nil {
			p = found
		}
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("process %d was started from a relative path %q", pid, p)
	}
	return filepath.EvalSymlinks(p)
}
