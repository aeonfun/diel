package omp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExecPassesApprovedAddDirs(t *testing.T) {
	dir := t.TempDir()
	isolateOMPResolution(t)
	argsPath := filepath.Join(dir, "args")
	bin := filepath.Join(dir, "omp")
	script := `#!/bin/sh
[ "$1" = "--version" ] && { echo fake-omp; exit 0; }
printf '%s\n' "$@" > "$ARGS_PATH"
echo '{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"ok"}]}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(dir, "scratch-one")
	second := filepath.Join(dir, "scratch-two")
	if _, err := (Exec{}).Run(context.Background(), Request{
		Binary:    bin,
		Workspace: dir,
		Prompt:    "scan",
		AddDirs:   []string{first, second},
		ExtraEnv:  []string{"ARGS_PATH=" + argsPath},
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	args := string(raw)
	for _, want := range []string{"--add-dir\n" + first + "\n", "--add-dir\n" + second + "\n"} {
		if !strings.Contains(args, want) {
			t.Errorf("omp args missing %q:\n%s", want, args)
		}
	}
}
