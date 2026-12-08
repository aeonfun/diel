package cli

import (
	"strings"
	"testing"
)

func TestRunModelFlagValidation(t *testing.T) {
	for _, args := range [][]string{
		{"x", "--model"},
		{"x", "--model", "standard"},
		{"x", "--model", "openai-codex/"},
	} {
		code, stderr := captureStderr(t, func() int { return cmdRun(args) })
		if code != 2 || !strings.Contains(stderr, "--model needs a provider/model selector") {
			t.Fatalf("run %v: exit %d, stderr %q", args, code, stderr)
		}
	}
	chdir(t, t.TempDir())
	code, stderr := captureStderr(t, func() int {
		return cmdRun([]string{"x", "--model", "openai-codex/gpt-6-sol"})
	})
	if code != 1 || strings.Contains(stderr, "--model") {
		t.Fatalf("valid model was rejected before config load: exit %d, stderr %q", code, stderr)
	}
}
