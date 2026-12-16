package gitpub

import (
	"os"
	"path/filepath"
	"testing"
)

// TestEngineCommitIgnoresPlantedPostCommitHook: a prompt-injected skill with a
// shell in the checkout can drop an executable .git/hooks/post-commit and point
// core.hooksPath back at it. The engine's own publish commit runs next with
// GH_TOKEN and the channel secrets (TELEGRAM_BOT_TOKEN, SLACK_WEBHOOK_URL) in
// its environment, so the hook must not run: core.hooksPath=/dev/null on the
// command line (gitsafe) outranks both the default hooks dir and any config the
// skill wrote. Complements TestEngineGitIgnoresPlantedHooksAndFSMonitor, which
// covers pre-commit and a planted core.fsmonitor.
func TestEngineCommitIgnoresPlantedPostCommitHook(t *testing.T) {
	root := commitPathsRepo(t)
	marker := filepath.Join(t.TempDir(), "ran")
	hook := filepath.Join(root, ".git", "hooks", "post-commit")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho ran >> "+marker+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	runOr(t, root, "git", "config", "core.hooksPath", filepath.Dir(hook))
	ok, err := Git{}.Commit(root, []string{"a.txt"}, "scoped")
	if err != nil || !ok {
		t.Fatalf("Commit = %v, %v; the publish commit must still land", ok, err)
	}
	if b, err := os.ReadFile(marker); err == nil {
		t.Fatalf("engine git ran a planted post-commit hook: %q", b)
	}
}
