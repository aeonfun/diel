//go:build linux

package secrets

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

const hideHelperEnv = "DIEL_TEST_HIDE_HELPER"

// TestHideEngineProcessHelper is the engine stand-in the test below starts: it
// hides itself (unless told not to) and starts a shell, as omp's tree would,
// that reads its parent's environment and memory map through /proc (maps
// needs the same ptrace access as mem).
func TestHideEngineProcessHelper(t *testing.T) {
	mode := os.Getenv(hideHelperEnv)
	if mode == "" {
		t.Skip("helper process only")
	}
	if mode == "hide" {
		if err := HideEngineProcess(); err != nil {
			t.Fatal(err)
		}
	}
	// The child's own env holds no secret, as BuildEnv's would not.
	sh := exec.Command("sh", "-c", `cat /proc/$PPID/environ; echo; [ -n "$(head -n 1 /proc/$PPID/maps 2>/dev/null)" ] && echo MAPS-READABLE; true`)
	sh.Env = []string{"PATH=" + os.Getenv("PATH")}
	out, _ := sh.CombinedOutput()
	os.Stdout.Write(out)
}

// A skill's shell is a descendant of the engine and runs as the same user. On
// Linux it could read every credential in the engine's environment from
// /proc/$PPID/environ, so the env filter on omp's child was moot (CS-1). Once
// the engine has hidden itself, the read fails.
func TestHideEngineProcessBlocksParentEnvRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads /proc of any process")
	}
	const canary = "sk-ant-canary-5e3f9a1b7c2d"
	run := func(mode string) string {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHideEngineProcessHelper$", "-test.v")
		cmd.Env = append(os.Environ(), hideHelperEnv+"="+mode, "ANTHROPIC_API_KEY="+canary, "TELEGRAM_BOT_TOKEN="+canary)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("helper %s: %v\n%s", mode, err, out)
		}
		return string(out)
	}
	if out := run("plain"); !strings.Contains(out, canary) || !strings.Contains(out, "MAPS-READABLE") {
		t.Fatalf("control: a child could not read a plain parent's /proc files, so the test proves nothing:\n%s", out)
	}
	out := run("hide")
	if strings.Contains(out, canary) {
		t.Fatalf("a child read the hidden engine's environment:\n%s", out)
	}
	if strings.Contains(out, "MAPS-READABLE") {
		t.Fatalf("a child read the hidden engine's memory:\n%s", out)
	}
}
