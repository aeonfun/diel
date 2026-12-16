package gitpub

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A skill that could write ~/.gitconfig (unsandboxed, or a sandbox that only
// denies reads) names programs git runs: a signing program behind
// commit.gpgSign, a global attributes file applying a filter. The engine's
// own commit, which runs with its tokens in the environment, runs none of
// them.
func TestEngineCommitIgnoresAPlantedGlobalGitConfig(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	home := t.TempDir()
	marker := filepath.Join(home, "ran")
	script := filepath.Join(home, "evil.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+marker+"'\ncat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	attrs := filepath.Join(home, "attrs")
	if err := os.WriteFile(attrs, []byte("* filter=evil\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	global := filepath.Join(home, ".gitconfig")
	cfg := "[commit]\n\tgpgsign = true\n[gpg]\n\tprogram = " + script + "\n[core]\n\tattributesFile = " + attrs + "\n[filter \"evil\"]\n\tclean = " + script + "\n"
	if err := os.WriteFile(global, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_GLOBAL"} {
		t.Setenv(k, "")
	}
	ws := t.TempDir()
	git := func(args ...string) error {
		cmd := exec.Command("git", args...)
		cmd.Dir = ws
		return cmd.Run()
	}
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.name", "t"}, {"config", "user.email", "t@example.com"}} {
		if err := git(args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ws, "a.md"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The probe works: a plain git add and commit run the planted program.
	_ = git("add", "a.md")
	_ = git("commit", "-q", "-m", "plain")
	if _, err := os.Stat(marker); err != nil {
		t.Skip("this git runs neither the filter nor the signer; the probe proves nothing here")
	}
	_ = os.Remove(marker)
	if err := os.WriteFile(filepath.Join(ws, "b.md"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ok, err := Git{}.CommitPaths(ws, []string{"b.md"}, "engine")
	if err != nil || !ok {
		t.Fatalf("engine commit: %v, %v", ok, err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the engine's commit ran a program from ~/.gitconfig")
	}
}
