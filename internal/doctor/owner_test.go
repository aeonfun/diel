package doctor

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
)

func TestOwnerFindings(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	ws := t.TempDir()
	plist := filepath.Join(t.TempDir(), "agent.plist")
	cfg := func(owner string) *config.File {
		return &config.File{WorkspaceDir: ws, Scheduler: config.Scheduler{Owner: owner}}
	}
	// owner = "local" with no daemon here: nothing ticks the schedule.
	if f := ownerFindings(cfg("local"), "local", plist); !has(f, "warn", "no daemon is installed here") {
		t.Fatalf("owner here, no daemon: %+v", f)
	}
	// Off macOS doctor cannot see cron or a systemd timer: a hint, not a warn.
	if f := ownerFindings(cfg("local"), "local", ""); !has(f, "ok", "systemd timer") {
		t.Fatalf("owner here, no LaunchAgent platform: %+v", f)
	}
	if f := ownerFindings(cfg("actions"), "local", plist); !has(f, "ok", `schedules only skills with runtime = "local"`) {
		t.Fatalf("owner elsewhere: %+v", f)
	}
	if err := os.WriteFile(plist, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Set on purpose, the daemon here is not second-guessed.
	if f := ownerFindings(cfg("actions"), "local", plist); has(f, "warn", "") {
		t.Fatalf("an explicit owner was warned: %+v", f)
	}
	if f := ownerFindings(cfg("actions"), "actions", plist); !has(f, "ok", "this machine runs the schedule") {
		t.Fatalf("actions owner on actions: %+v", f)
	}
	if f := ownerFindings(cfg("local"), "local", plist); !has(f, "ok", "this machine runs the schedule") {
		t.Fatalf("owner here, daemon installed: %+v", f)
	}
}

// TestOwnerFindingsWarnsIdleDaemon: a laptop with its daemon installed whose
// instance defaults to Actions as the owner is warned, since an instance
// Actions never ticks would then run no schedule anywhere.
func TestOwnerFindingsWarnsIdleDaemon(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	ws := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/o/r.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", ws}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	wf := filepath.Join(ws, ".github", "workflows", "aeon.yml")
	if err := os.MkdirAll(filepath.Dir(wf), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wf, []byte("on: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	plist := filepath.Join(t.TempDir(), "agent.plist")
	if err := os.WriteFile(plist, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := ownerFindings(&config.File{WorkspaceDir: ws}, "local", plist)
	if !has(f, "warn", `set [scheduler] owner = "local"`) {
		t.Fatalf("idle daemon not warned: %+v", f)
	}
}

// TestOwnerFindingsWarnsUnrecognizedHost (#513): a laptop that owns the
// schedule only because its origin host is not recognized as GitHub (here a
// self-hosted GitHub Enterprise Server) is warned when the workflow is present
// and the daemon installed, since an Actions tick always owns and both would
// run it. A set owner, a missing daemon, or a GitHub origin is not warned.
func TestOwnerFindingsWarnsUnrecognizedHost(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	ws := func(t *testing.T, origin string) string {
		t.Helper()
		dir := t.TempDir()
		for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", origin}} {
			if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		wf := filepath.Join(dir, ".github", "workflows", "aeon.yml")
		if err := os.MkdirAll(filepath.Dir(wf), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(wf, []byte("on: {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	plist := filepath.Join(t.TempDir(), "agent.plist")
	if err := os.WriteFile(plist, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	ghe := ws(t, "https://ghe.corp.example/o/r.git")
	f := ownerFindings(&config.File{WorkspaceDir: ghe}, "local", plist)
	if !has(f, "warn", "origin host ghe.corp.example is not recognized as GitHub: if Actions ticks this repo, set [scheduler] owner") {
		t.Fatalf("unrecognized host not warned: %+v", f)
	}
	if f := ownerFindings(&config.File{WorkspaceDir: ghe}, "local", filepath.Join(t.TempDir(), "none.plist")); has(f, "warn", "") {
		t.Fatalf("warned with no daemon installed: %+v", f)
	}
	if f := ownerFindings(&config.File{WorkspaceDir: ghe, Scheduler: config.Scheduler{Owner: "local"}}, "local", plist); has(f, "warn", "") {
		t.Fatalf("an explicit owner was warned: %+v", f)
	}
	if f := ownerFindings(&config.File{WorkspaceDir: ws(t, "/srv/repo")}, "local", plist); has(f, "warn", "") {
		t.Fatalf("a local-path origin was warned: %+v", f)
	}
	if f := ownerFindings(&config.File{WorkspaceDir: ws(t, "https://acme.ghe.com/o/r")}, "local", plist); has(f, "warn", "not recognized") {
		t.Fatalf("a ghe.com origin was warned as unrecognized: %+v", f)
	}
}

// TestOwnerFindingsWarnsUnresolvedAlias (#555): an ssh alias origin whose
// `ssh -G` did not answer in time leaves the owner a guess, so doctor warns
// and suggests pinning [scheduler] owner. A set owner is not warned.
func TestOwnerFindingsWarnsUnresolvedAlias(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	sleep := "/bin/sleep"
	if _, err := os.Stat(sleep); err != nil {
		t.Skip("no /bin/sleep")
	}
	t.Setenv("GITHUB_ACTIONS", "")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\nexec "+sleep+" 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Cleanup(gitpub.SetSSHResolveTimeout(300 * time.Millisecond))
	ws := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "git@slow-alias:o/r.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", ws}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	wf := filepath.Join(ws, ".github", "workflows", "aeon.yml")
	if err := os.MkdirAll(filepath.Dir(wf), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wf, []byte("on: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	plist := filepath.Join(t.TempDir(), "none.plist")
	f := ownerFindings(&config.File{WorkspaceDir: ws}, "local", plist)
	if !has(f, "warn", "a guess since ssh could not resolve origin host slow-alias in time: set [scheduler] owner") {
		t.Fatalf("unresolved alias not warned: %+v", f)
	}
	if f := ownerFindings(&config.File{WorkspaceDir: ws, Scheduler: config.Scheduler{Owner: "actions"}}, "local", plist); has(f, "warn", "") {
		t.Fatalf("an explicit owner was warned: %+v", f)
	}
}
