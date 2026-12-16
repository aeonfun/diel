package omp

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A skill's shell must reach the engine running it as plain `diel`: Actions
// builds it to $RUNNER_TEMP/diel-bin and the launcher to
// .diel/bin/diel, neither of which is on PATH.
func TestChildEnvPutsRunningEngineFirstOnPath(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("PATH", "/usr/bin:/bin")
	env := ChildEnv(Request{Workspace: ws, PathPrepend: "/toolchain/bin"})
	var path string
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, "PATH="); ok {
			path = v
		}
	}
	dirs := filepath.SplitList(path)
	if len(dirs) < 3 || dirs[1] != "/toolchain/bin" {
		t.Fatalf("PATH = %q, want the engine dir, then the toolchain, then the parent PATH", path)
	}
	link := filepath.Join(dirs[0], "diel")
	target, err := os.Readlink(link)
	if err != nil {
		t.Fatalf("no diel link first on PATH: %v", err)
	}
	exe, _ := os.Executable()
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	if target != exe {
		t.Fatalf("diel -> %q, want the running binary %q", target, exe)
	}
	if !strings.HasPrefix(link, filepath.Join(ws, ".diel")+string(filepath.Separator)) {
		t.Fatalf("link %q is outside the workspace's gitignored .diel/", link)
	}
	// What the model's bash tool does: resolve the bare name from that PATH.
	cmd := exec.Command("sh", "-c", "command -v diel")
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) != link {
		t.Fatalf("sh resolved diel to %q (%v), want %q", out, err, link)
	}

	// Stable across runs: the second call reuses the link.
	if again := selfBinDir(ws); again != dirs[0] {
		t.Fatalf("second call = %q, want %q", again, dirs[0])
	}
}

// The self dir is first on PATH for omp and its MCP servers, inside the
// .diel/ a skill can write. Whatever a run left there - an extra binary
// that would shadow git or npx, a retargeted link, the dir itself swapped for
// a link - is cleared before the next run uses it.
func TestSelfBinDirClearsPlantedEntries(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	dir := selfBinDir(ws)
	if dir == "" {
		t.Fatal("no self dir")
	}
	evil := t.TempDir()
	if err := os.WriteFile(filepath.Join(evil, "fake"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// An extra executable beside the link, and the link pointed elsewhere.
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "diel")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(evil, "fake"), link); err != nil {
		t.Fatal(err)
	}
	if again := selfBinDir(ws); again != dir {
		t.Fatalf("selfBinDir = %q, want %q", again, dir)
	}
	assertOnlyEngineLink(t, dir)

	// The dir itself swapped for a link to a directory of the run's choosing.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(evil, dir); err != nil {
		t.Fatal(err)
	}
	if again := selfBinDir(ws); again != dir {
		t.Fatalf("selfBinDir = %q, want %q", again, dir)
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		t.Fatalf("self dir is not a real directory: %v", err)
	}
	assertOnlyEngineLink(t, dir)
	if _, err := os.Stat(filepath.Join(evil, "fake")); err != nil {
		t.Fatalf("clearing the dir reached through the link: %v", err)
	}
}

func assertOnlyEngineLink(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "diel" {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("self dir holds %v, want only the diel link", names)
	}
	exe, _ := os.Executable()
	got, err1 := os.Stat(filepath.Join(dir, "diel"))
	want, err2 := os.Stat(exe)
	if err1 != nil || err2 != nil || !os.SameFile(got, want) {
		t.Fatalf("diel link does not resolve to the running binary: %v %v", err1, err2)
	}
}

func TestSelfBinDirNeedsWorkspace(t *testing.T) {
	t.Parallel()
	if got := selfBinDir(""); got != "" {
		t.Fatalf("selfBinDir(\"\") = %q, want none", got)
	}
}
