//go:build linux && !live

package runner

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

const hiddenHolderEnv = "AEON_TEST_HIDDEN_HOLDER"

// TestHiddenHolderHelper is a run holder that made itself non-dumpable, as
// the engine does at start: it says READY and waits for stdin to close.
func TestHiddenHolderHelper(t *testing.T) {
	if os.Getenv(hiddenHolderEnv) == "" {
		t.Skip("helper process only")
	}
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	os.Stdout.WriteString("READY\n")
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// The engine hides its /proc files from other processes of the same user, the
// next tick's watchdog included. The watchdog must still recognise a hung
// holder as the engine binary, or it would never reap a wedged run on Linux:
// started by its full path (the LaunchAgent, Actions) or by a bare name found
// on PATH (a shell).
func TestVerifyRunHolderSeesHiddenEngine(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads /proc of any process")
	}
	bin, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, argv0 := range []string{bin, filepath.Base(bin)} {
		t.Run(argv0, func(t *testing.T) {
			cmd := exec.Command(bin, "-test.run=^TestHiddenHolderHelper$")
			cmd.Args[0] = argv0
			cmd.Env = append(os.Environ(), hiddenHolderEnv+"=1")
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { stdin.Close(); _ = cmd.Wait() }()
			if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "READY\n" {
				t.Fatalf("helper did not start: %q %v", line, err)
			}
			pid := cmd.Process.Pid
			if _, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe"); !os.IsPermission(err) {
				t.Fatalf("the hidden holder's exe link is readable (err %v), so the test proves nothing", err)
			}
			started, err := processStartToken(pid)
			if err != nil {
				t.Fatal(err)
			}
			if err := verifyRunHolder(pid, started); err != nil {
				t.Fatalf("verifyRunHolder refused the hidden engine: %v", err)
			}
			if err := verifyRunHolder(os.Getppid(), started); err == nil {
				t.Fatal("verifyRunHolder accepted another process")
			}
		})
	}
}
