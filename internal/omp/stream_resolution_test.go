package omp

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestStreamUsesCachedPinnedOMP(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake omp is a POSIX shell script")
	}
	isolateOMPResolution(t)
	t.Setenv("PATH", "/usr/bin:/bin")
	dir, err := CacheDir(PinnedVersion)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "omp")
	script := `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo 'omp/18.1.22'
  exit 0
fi
echo '{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"from cached omp"}]}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := (Exec{}).Stream(context.Background(), StreamRequest{
		Binary:    "omp",
		Workspace: t.TempDir(),
		NoPTY:     true,
		Prompt:    "hello",
	}, nil)
	if err != nil {
		t.Fatalf("Stream must use the cached pin when omp is absent from PATH: %v", err)
	}
	if res.Text != "from cached omp" {
		t.Fatalf("text = %q, want cached omp output", res.Text)
	}
}
