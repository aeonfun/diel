package omp

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// omp starts a bash tool call in a process group of its own. killTree must
// reach it: killing only the parent's group leaves the tool command running.
func TestKillTreeReachesChildGroups(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("process groups are unix")
	}
	pidFile := filepath.Join(t.TempDir(), "child")
	// set -m gives the background job a process group of its own, the way omp
	// spawns `bash -c <tool command>`.
	parent := exec.Command("sh", "-c", `set -m; sleep 30 & echo $! > "$0"; wait`, pidFile)
	parent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = parent.Wait(); close(done) }()

	var child int
	for deadline := time.Now().Add(5 * time.Second); child == 0; {
		if b, err := os.ReadFile(pidFile); err == nil {
			child, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		if time.Now().After(deadline) {
			t.Fatal("child never started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if g, err := syscall.Getpgid(child); err != nil || g == parent.Process.Pid {
		t.Skipf("shell did not give the child its own group (pgid %d, %v)", g, err)
	}

	if err := killTree(parent.Process.Pid); err != nil {
		t.Fatalf("killTree: %v", err)
	}
	<-done
	for deadline := time.Now().Add(3 * time.Second); ; {
		if syscall.Kill(child, 0) != nil {
			return
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(child, syscall.SIGKILL)
			t.Fatal("the child in its own process group survived killTree")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
