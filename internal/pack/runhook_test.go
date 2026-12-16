package pack

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestRunGitNeutralizesPlantedHooks: a pack fetch's git runs through the same
// gitsafe flags as every other engine git command, so an executable hook in the
// checkout (here post-checkout, which git runs when runGit switches branches)
// does not execute. runGit inherits os.Environ(), so without this a planted
// hook would run with whatever the parent holds. core.hooksPath=/dev/null on
// the command line outranks the default hooks dir and any core.hooksPath the
// skill wrote into config.
func TestRunGitNeutralizesPlantedHooks(t *testing.T) {
	// Keep the operator's global and system git config (a global hooksPath, a
	// template dir, signing) out of the setup commits below.
	isolateGit(t)
	repo := t.TempDir()
	setup := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	setup("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("f\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	setup("add", "-A")
	setup("commit", "-q", "-m", "seed")
	setup("branch", "other")

	marker := filepath.Join(t.TempDir(), "ran")
	hook := filepath.Join(repo, ".git", "hooks", "post-checkout")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho ran >> "+marker+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	setup("config", "core.hooksPath", filepath.Dir(hook))

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := runGit(ctx, false, repo, "checkout", "other"); err != nil {
		t.Fatalf("runGit checkout: %v", err)
	}
	if b, err := os.ReadFile(marker); err == nil {
		t.Fatalf("pack runGit ran a planted post-checkout hook: %q", b)
	}
}
