package mcpproxy

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/mcptest"
)

// TestHelperMCPServer is not a real test: it is the fake MCP backend the tests
// below re-execute as a subprocess (see internal/mcptest).
func TestHelperMCPServer(t *testing.T) { mcptest.Serve() }

func fakeMCPEnv(mode, delay string) []string { return mcptest.Env(mode, delay) }

func fakeMCPArgs() []string { return mcptest.Args() }

// TestProbeCapturesCatalog: the pre-run probe returns the backend's initialize
// result and every tool it lists, even when the backend is slow to start.
func TestProbeCapturesCatalog(t *testing.T) {
	c, err := Probe(context.Background(), "", os.Args[0], fakeMCPArgs(), fakeMCPEnv("ok", "300ms"), 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Init) == 0 {
		t.Fatal("catalog has no initialize result")
	}
	if got := strings.Join(c.ToolNames(), ","); got != "browser_navigate,browser_evaluate" {
		t.Fatalf("tool names = %q", got)
	}
	path := filepath.Join(t.TempDir(), "c.json")
	if err := WriteCatalog(path, c); err != nil {
		t.Fatal(err)
	}
	back, err := ReadCatalog(path)
	if err != nil || strings.Join(back.ToolNames(), ",") != "browser_navigate,browser_evaluate" {
		t.Fatalf("catalog round trip: %v %v", back, err)
	}
}

// TestProbeTimesOut: a backend that never answers fails the probe within its
// timeout instead of hanging the run.
func TestProbeTimesOut(t *testing.T) {
	start := time.Now()
	_, err := Probe(context.Background(), "", os.Args[0], fakeMCPArgs(), fakeMCPEnv("hang", ""), 500*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "no answer") {
		t.Fatalf("want a timeout error, got %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("probe took %s, the timeout did not hold", time.Since(start))
	}
}

func TestMountName(t *testing.T) {
	if got := MountName("browser", "browser_navigate"); got != "mcp__browser_navigate" {
		t.Fatalf("dedup: %s", got)
	}
	if got := MountName("bb", "navigate"); got != "mcp__bb_navigate" {
		t.Fatalf("plain: %s", got)
	}
}

// TestProbeReportsStderrOfAFailingBackend: a backend that exits instead of
// serving fails the probe with what it printed, which is the difference between
// "did not start" and a usable reason. Under -race this also pins that the
// capture is safe to read while exec is still writing it.
func TestProbeReportsStderrOfAFailingBackend(t *testing.T) {
	_, err := Probe(context.Background(), "", os.Args[0], []string{"-test.run=^TestNoSuchHelper$"},
		fakeMCPEnv("", ""), 20*time.Second)
	if err == nil {
		t.Fatal("a backend that serves nothing must fail the probe")
	}
	if !strings.Contains(err.Error(), "backend stderr") {
		t.Fatalf("the probe error should carry what the backend printed, got %v", err)
	}
}

func TestProbeDrainsStderrAfterBackendClosesStdout(t *testing.T) {
	_, err := Probe(context.Background(), "", os.Args[0], fakeMCPArgs(),
		fakeMCPEnv("late-stderr", ""), 20*time.Second)
	if err == nil {
		t.Fatal("a backend that closes stdout must fail the probe")
	}
	if !strings.Contains(err.Error(), "late backend diagnostic") {
		t.Fatalf("the probe returned before stderr was drained: %v", err)
	}
}

// TestProbeFindsAServerOnTheRunPath: omp spawns a server with the run's env,
// whose PATH carries the staged toolchain bin, so a server installed only there
// works under omp. The probe must look the command up on that same PATH, not
// on this process's own.
func TestProbeFindsAServerOnTheRunPath(t *testing.T) {
	bin := t.TempDir()
	if err := os.Symlink(os.Args[0], filepath.Join(bin, "aeon-test-mcp-server")); err != nil {
		t.Fatal(err)
	}
	var env []string
	for _, kv := range fakeMCPEnv("ok", "") {
		if !strings.HasPrefix(kv, "PATH=") {
			env = append(env, kv)
		}
	}
	env = append(env, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	c, err := Probe(context.Background(), "", "aeon-test-mcp-server", fakeMCPArgs(), env, 20*time.Second)
	if err != nil {
		t.Fatalf("a server on the run's PATH must be found: %v", err)
	}
	if got := strings.Join(c.ToolNames(), ","); got != "browser_navigate,browser_evaluate" {
		t.Fatalf("tool names = %q", got)
	}
}

// TestProbeNeverRunsAWorkspaceBinary (CU-6): the probe runs outside the
// sandbox, so a binary a run can plant in the workspace (a relative command, an
// absolute one inside it, or a bare name found on a PATH entry inside it, such
// as the staged .aeon/toolchain/bin) must never be what it starts. The bare
// name resolves to the same binary outside the workspace instead.
func TestProbeNeverRunsAWorkspaceBinary(t *testing.T) {
	ws := t.TempDir()
	planted := filepath.Join(ws, ".aeon", "toolchain", "bin")
	if err := os.MkdirAll(planted, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "ran")
	script := "#!/bin/sh\necho planted > " + marker + "\n"
	for _, n := range []string{"server", "aeon-test-mcp-server"} {
		if err := os.WriteFile(filepath.Join(planted, n), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, cmd := range []string{"./.aeon/toolchain/bin/server", filepath.Join(planted, "server")} {
		if _, err := Probe(context.Background(), ws, cmd, fakeMCPArgs(), fakeMCPEnv("ok", ""), 5*time.Second); err == nil {
			t.Fatalf("%s: a command inside the workspace must be refused", cmd)
		}
	}
	real := t.TempDir()
	if err := os.Symlink(os.Args[0], filepath.Join(real, "aeon-test-mcp-server")); err != nil {
		t.Fatal(err)
	}
	var env []string
	for _, kv := range fakeMCPEnv("ok", "") {
		if !strings.HasPrefix(kv, "PATH=") {
			env = append(env, kv)
		}
	}
	env = append(env, "PATH="+planted+string(os.PathListSeparator)+".aeon/toolchain/bin"+string(os.PathListSeparator)+real)
	c, err := Probe(context.Background(), ws, "aeon-test-mcp-server", fakeMCPArgs(), env, 20*time.Second)
	if err != nil {
		t.Fatalf("the bare name must resolve past the workspace PATH entries: %v", err)
	}
	if len(c.ToolNames()) != 2 {
		t.Fatalf("tool names = %v", c.ToolNames())
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the probe ran a binary planted in the workspace")
	}
	if got, err := ResolveCommand("aeon-test-mcp-server", ws, env); err != nil || got != filepath.Join(real, "aeon-test-mcp-server") {
		t.Fatalf("ResolveCommand = %q, %v", got, err)
	}
}
