package omp

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/aeonfun/aeon-next/internal/sandbox"
)

// TestExecRunsUnderTheSandboxProfile: a request with a SandboxProfile launches
// omp under sandbox-exec, so omp and everything it starts are held to the
// profile; without one omp runs as before. darwin only.
func TestExecRunsUnderTheSandboxProfile(t *testing.T) {
	if why := sandbox.Unsupported(sandbox.ModeMacOS, "local"); why != "" {
		t.Skip(why)
	}
	dir := t.TempDir()
	isolateOMPResolution(t)
	secretDir := filepath.Join(dir, "secret")
	if err := os.MkdirAll(secretDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretDir, "token"), []byte("operator-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "omp")
	script := `#!/bin/sh
[ "$1" = "--version" ] && { echo fake-omp; exit 0; }
cat "$SECRET_FILE" > "$OUT_FILE" 2>/dev/null
echo '{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"ok"}]}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	profile, cleanup, err := sandbox.WriteProfile(sandbox.MacOSProfile(sandbox.Options{ReadDeny: []string{secretDir}}))
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	run := func(profile, out string) string {
		if _, err := (Exec{}).Run(context.Background(), Request{
			Binary:         bin,
			Workspace:      dir,
			Prompt:         "x",
			SandboxProfile: profile,
			ExtraEnv:       []string{"SECRET_FILE=" + filepath.Join(secretDir, "token"), "OUT_FILE=" + out},
		}); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(out)
		return string(b)
	}
	if got := run("", filepath.Join(dir, "open.out")); got != "operator-token" {
		t.Fatalf("without a profile omp should read the file, got %q", got)
	}
	if got := run(profile, filepath.Join(dir, "sandboxed.out")); got != "" {
		t.Fatalf("under the profile omp read a denied file: %q", got)
	}
}
