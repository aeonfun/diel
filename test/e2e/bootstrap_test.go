//go:build e2e

package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// cliHome is cliRaw with an overridden $HOME so daemon.Install writes its plist
// into a temp LaunchAgents dir instead of the operator's real one. Everything
// else (fake omp on PATH, no channel creds, dummy provider key) matches cliRaw.
func cliHome(t *testing.T, bin, fakebin, home, workdir string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = workdir
	cmd.Env = hermeticEnv(fakebin, home)
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("exec aeon %s: %v", strings.Join(args, " "), err)
	}
	return string(out), code
}

func gitCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = gitEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// TestColdBootstrap closes gap 12: a full cold `init` on a clean machine followed
// by `daemon install` -- profile-free scaffold, LaunchAgent plist written, first
// isolated checkout cloned from origin, and daemon.env sealed at 0600 outside the workspace. It drives
// the real binary (fake omp on PATH, no model call) and installs into a temp
// $HOME so nothing touches the operator's real LaunchAgents. macOS only: Install
// refuses to run elsewhere.
func TestColdBootstrap(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("LaunchAgent install is macOS only")
	}
	root := repoRoot(t)
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := buildBinary(t, root, tmp)
	fakebin := writeFakeOMP(t, tmp)
	ws := filepath.Join(tmp, "ws")

	// 1. Cold init: a fresh workspace scaffolds without any pre-existing profile.
	if out, code := cliHome(t, bin, fakebin, home, tmp, "init", ws, "--no-interactive"); code != 0 {
		t.Fatalf("cold init exited %d\n%s", code, out)
	}
	for _, rel := range []string{
		"aeon.toml", "STRATEGY.md",
		filepath.Join(".github", "workflows", "aeon.yml"),
		filepath.Join("skills", "heartbeat"),
		filepath.Join("memory", "events"),
		filepath.Join("output", "heartbeat"),
	} {
		if _, err := os.Stat(filepath.Join(ws, rel)); err != nil {
			t.Fatalf("cold init did not scaffold %s: %v", rel, err)
		}
	}

	// 2. Give the workspace an origin with one commit so the daemon's first
	//    checkout has something to clone (an origin-less workspace would just
	//    reuse itself, skipping the clone path this gap is about).
	remote := filepath.Join(tmp, "remote.git")
	gitCmd(t, tmp, "init", "--bare", "-b", "main", remote)
	gitCmd(t, ws, "init", "-b", "main")
	gitCmd(t, ws, "config", "user.email", "e2e@example.com")
	gitCmd(t, ws, "config", "user.name", "e2e")
	gitCmd(t, ws, "add", "-A")
	gitCmd(t, ws, "commit", "-m", "cold bootstrap")
	gitCmd(t, ws, "remote", "add", "origin", remote)
	gitCmd(t, ws, "push", "origin", "main")

	// 3. Install the LaunchAgent (no launchctl load, so the test stays hermetic).
	out, code := cliHome(t, bin, fakebin, home, ws, "daemon", "install", "--no-load")
	if code != 0 {
		t.Fatalf("daemon install exited %d\n%s", code, out)
	}
	// Each workspace gets its own label: fun.aeon.aeon.<name>-<hash>.
	plists, _ := filepath.Glob(filepath.Join(home, "Library", "LaunchAgents", "fun.aeon.aeon.ws-*.plist"))
	if len(plists) != 1 {
		t.Fatalf("want one per-workspace plist, got %v\n%s", plists, out)
	}
	plist := plists[0]
	if !strings.Contains(out, plist) {
		t.Errorf("install output did not name the plist path %s:\n%s", plist, out)
	}

	// 3a. The plist landed in the temp HOME and drives run-due for this workspace.
	body, err := os.ReadFile(plist)
	if err != nil {
		t.Fatalf("plist not written: %v", err)
	}
	checkout := filepath.Join(ws, ".aeon", "checkout")
	for _, want := range []string{"run-due", "fun.aeon.aeon", checkout, "<integer>300</integer>"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("plist missing %q:\n%s", want, body)
		}
	}

	// 3b. The first isolated checkout was cloned from origin.
	if _, err := os.Stat(filepath.Join(checkout, ".git")); err != nil {
		t.Fatalf("daemon did not create the isolated checkout clone: %v", err)
	}

	// 3c. daemon.env exists outside the workspace (under the user config dir,
	//     where a skill run in the checkout cannot read it) and is sealed at 0600.
	envs, _ := filepath.Glob(filepath.Join(home, "Library", "Application Support", "aeon", "*", "daemon.env"))
	if len(envs) != 1 {
		t.Fatalf("want one daemon.env under the user config dir, got %v", envs)
	}
	envPath := envs[0]
	if _, err := os.Stat(filepath.Join(ws, ".aeon", "daemon.env")); !os.IsNotExist(err) {
		t.Errorf("daemon.env must not be written inside the workspace: %v", err)
	}
	if !strings.Contains(string(body), envPath) {
		t.Errorf("plist does not source %s:\n%s", envPath, body)
	}
	fi, err := os.Stat(envPath)
	if err != nil {
		t.Fatalf("daemon.env not written: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("daemon.env mode = %o, want 600", perm)
	}

	// 4. status reports the installed (unloaded) plist rather than "not installed".
	if s, _ := cliHome(t, bin, fakebin, home, ws, "daemon", "status"); !strings.Contains(s, "plist at") {
		t.Errorf("daemon status should reference the installed plist:\n%s", s)
	}

	// 5. uninstall removes the plist so a fresh machine can be re-bootstrapped.
	if u, code := cliHome(t, bin, fakebin, home, ws, "daemon", "uninstall"); code != 0 {
		t.Fatalf("daemon uninstall exited %d\n%s", code, u)
	}
	if _, err := os.Stat(plist); !os.IsNotExist(err) {
		t.Errorf("plist should be gone after uninstall, stat err = %v", err)
	}
}
