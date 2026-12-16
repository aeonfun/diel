package omp

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// A configured thinking level reaches omp as --thinking, on skill runs and in
// the config chat; unset passes nothing, leaving omp's default.
func TestArgvPassesThinking(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake omp is a POSIX shell script")
	}
	dir := t.TempDir()
	isolateOMPResolution(t)
	argsPath := filepath.Join(dir, "args")
	bin := filepath.Join(dir, "omp")
	if err := os.WriteFile(bin, []byte(argsRecorder), 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{"ARGS_PATH=" + argsPath}
	has := func(args []string, level string) bool {
		i := slices.Index(args, "--thinking")
		return i >= 0 && i+1 < len(args) && args[i+1] == level
	}
	for _, level := range []string{"", "low"} {
		if _, err := (Exec{}).Run(context.Background(), Request{Binary: bin, Workspace: dir, Prompt: "x", Thinking: level, ExtraEnv: env}); err != nil {
			t.Fatal(err)
		}
		run := recordedArgs(t, argsPath)
		if _, err := (Exec{}).Stream(context.Background(), StreamRequest{Binary: bin, Workspace: dir, NoPTY: true, Prompt: "x", Thinking: level, ExtraEnv: env}, nil); err != nil {
			t.Fatal(err)
		}
		chat := recordedArgs(t, argsPath)
		if level == "" {
			if slices.Contains(run, "--thinking") || slices.Contains(chat, "--thinking") {
				t.Fatalf("unset thinking passed --thinking: run %q chat %q", run, chat)
			}
			continue
		}
		if !has(run, level) || !has(chat, level) {
			t.Fatalf("--thinking %s missing: run %q chat %q", level, run, chat)
		}
	}
}

// A mounted MCP server still starting when omp is ready to run fails the run
// instead of running the skill without that server's tools.
func TestBuildEnvRequiresMCPReady(t *testing.T) {
	t.Parallel()
	env := BuildEnv([]string{"PATH=/bin", "OMP_MCP_REQUIRE_READY=0"}, EnvSpec{})
	if got := envMap(env)["OMP_MCP_REQUIRE_READY"]; got != "1" {
		t.Fatalf("OMP_MCP_REQUIRE_READY = %q, want 1: %v", got, env)
	}
}

// Under an isolated or capped $HOME the native addon loader is pointed at the
// operator's real ~/.omp/natives; an operator PI_NATIVES_DIR or an XDG omp
// data dir is left to the loader.
func TestWithNativesDir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	home := filepath.Join(dir, "iso")
	realOmp := filepath.Join(dir, "real", ".omp")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, capHomeMarker), []byte(realOmp+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := envMap(withNativesDir([]string{"HOME=" + home}))["PI_NATIVES_DIR"]
	if got != filepath.Join(realOmp, "natives") {
		t.Fatalf("PI_NATIVES_DIR = %q, want the real ~/.omp/natives", got)
	}
	if got := envMap(withNativesDir([]string{"HOME=" + home, "PI_NATIVES_DIR=/opt/natives"}))["PI_NATIVES_DIR"]; got != "/opt/natives" {
		t.Fatalf("operator PI_NATIVES_DIR replaced: %q", got)
	}
	xdg := filepath.Join(dir, "xdg")
	if err := os.MkdirAll(filepath.Join(xdg, "omp"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, ok := envMap(withNativesDir([]string{"HOME=" + home, "XDG_DATA_HOME=" + xdg}))["PI_NATIVES_DIR"]; ok {
		t.Fatal("PI_NATIVES_DIR set over an XDG omp data dir the loader would use")
	}
	if _, ok := envMap(withNativesDir([]string{"HOME=" + dir}))["PI_NATIVES_DIR"]; ok {
		t.Fatal("PI_NATIVES_DIR set for a $HOME that is not an isolated view")
	}
	if got := envMap(BuildEnv([]string{"PI_NATIVES_DIR=/opt/natives"}, EnvSpec{}))["PI_NATIVES_DIR"]; got != "/opt/natives" {
		t.Fatalf("BuildEnv dropped the operator's PI_NATIVES_DIR: %q", got)
	}
}

// A view left pointing at a deleted HOME (a test's fake operator home, an
// older layout's natives link) is rebuilt on the next run: the profile link
// is re-pointed and links the view no longer wants are removed.
func TestIsolatedHomeRebuildsStaleLinks(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	realHome := filepath.Join(tmp, "realhome")
	realProfile := filepath.Join(realHome, ".omp", "profiles", "diel")
	if err := os.MkdirAll(realProfile, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", realHome)
	iso := isoHome(t, "diel", "")
	if iso == "" {
		t.Fatal("no isolated home")
	}
	view := filepath.Join(iso, ".omp")
	gone := filepath.Join(tmp, "deleted-test-home", ".omp")
	link := filepath.Join(view, "profiles", "diel")
	for p, target := range map[string]string{
		link:                                    filepath.Join(gone, "profiles", "diel"),
		filepath.Join(view, "natives"):          filepath.Join(gone, "natives"),
		filepath.Join(view, "profiles", "test"): filepath.Join(gone, "profiles", "test"),
	} {
		_ = os.Remove(p)
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(view, "install-id"), []byte("omp state"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := isoHome(t, "diel", ""); got != iso {
		t.Fatalf("isolatedHome = %q, want %q", got, iso)
	}
	if got, err := os.Readlink(link); err != nil || got != realProfile {
		t.Fatalf("profile link = %q (%v), want %q", got, err, realProfile)
	}
	for _, stale := range []string{filepath.Join(view, "natives"), filepath.Join(view, "profiles", "test")} {
		if _, err := os.Lstat(stale); !os.IsNotExist(err) {
			t.Fatalf("stale link %s survived: %v", stale, err)
		}
	}
	if _, err := os.Stat(filepath.Join(view, "install-id")); err != nil {
		t.Fatalf("omp's own state in the view was removed: %v", err)
	}
}
