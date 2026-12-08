package chat

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/gitpub"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestSendCommitsOnlyAeonToml: a settings-chat turn that edits aeon.toml
// commits aeon.toml alone. A file the operator staged by hand stays staged and
// out of the chat commit.
func TestSendCommitsOnlyAeonToml(t *testing.T) {
	global := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(global, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.com")
	}
	cfg := newWorkspace(t)
	ws := cfg.WorkspaceDir
	gitIn(t, ws, "init", "-q")
	gitIn(t, ws, "add", "-A")
	gitIn(t, ws, "commit", "-q", "-m", "init")
	if err := os.WriteFile(filepath.Join(ws, "notes.txt"), []byte("operator work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, ws, "add", "notes.txt")

	edit := "version = 1\n[skills.digest]\nvar = \"http caching\"\n"
	fs := fakeStreamer{writeRel: "aeon.toml", writeContent: edit, text: "set digest var"}
	tr := New(cfg, fs, gitpub.Git{}).Send(context.Background(), "set digest var", nil)
	if tr.Err != nil {
		t.Fatalf("unexpected err: %v", tr.Err)
	}
	if tr.Committed == "" {
		t.Fatal("expected the aeon.toml edit to be committed")
	}
	if files := gitIn(t, ws, "show", "--name-only", "--format=", "HEAD"); files != "aeon.toml" {
		t.Fatalf("chat commit holds %q, want aeon.toml only", files)
	}
	if got := gitIn(t, ws, "diff", "--cached", "--name-only"); got != "notes.txt" {
		t.Fatalf("staged after chat commit = %q, want the operator's notes.txt still staged", got)
	}
}
