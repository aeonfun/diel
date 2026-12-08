package setup

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/scaffold"
)

func gitIn(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// TestApplyKeepsLauncherTracked: the scaffold commits the ./aeon launcher,
// so configuring a fresh workspace must not start ignoring it (the wizard used
// to append /aeon, which dropped the launcher from `git add -A`), and on a
// workspace whose .gitignore already covers the secrets dirs Apply leaves
// .gitignore untouched rather than an uncommitted edit behind.
func TestApplyKeepsLauncherTracked(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	// Apply writes the Telegram token to daemon.env under the user config
	// dir; keep it in a temp HOME, not the operator's real one.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	if out, err := gitIn(t, dir, "init", "-q"); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if out, err := gitIn(t, dir, "add", "-A"); err != nil {
		t.Fatalf("git add: %v %s", err, out)
	}
	if out, err := gitIn(t, dir, "commit", "-q", "-m", "scaffold"); err != nil {
		t.Fatalf("git commit: %v %s", err, out)
	}
	if err := Apply(dir, Answers{Provider: "anthropic", TelegramToken: "tok"}); err != nil {
		t.Fatal(err)
	}
	if out, _ := gitIn(t, dir, "status", "--porcelain", "--", ".gitignore"); out != "" {
		t.Fatalf("Apply must leave the scaffolded .gitignore unchanged, got %q", out)
	}
	if out, err := gitIn(t, dir, "check-ignore", "-q", "aeon"); err == nil {
		t.Fatalf("./aeon launcher must not be ignored (%s)", out)
	}
	if out, err := gitIn(t, dir, "ls-files", "--error-unmatch", "aeon"); err != nil {
		t.Fatalf("./aeon launcher must stay tracked: %v %s", err, out)
	}
	// The secrets file Apply wrote is still ignored.
	if _, err := gitIn(t, dir, "check-ignore", "-q", filepath.Join(".aeon", "daemon.env")); err != nil {
		t.Fatal(".aeon/daemon.env must be ignored")
	}
}

// TestEnsureGitignoreOnlySecrets: on a workspace with no .gitignore, only the
// secret-holding dirs are added, never the /aeon launcher.
func TestEnsureGitignoreOnlySecrets(t *testing.T) {
	dir := t.TempDir()
	if err := ensureGitignore(dir); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{".aeon/", ".omp/", ".scan/"} {
		if !containsLine(got, want) {
			t.Fatalf(".gitignore missing %q:\n%s", want, got)
		}
	}
	if containsLine(got, "/aeon") {
		t.Fatalf(".gitignore must not ignore the committed launcher:\n%s", got)
	}
}
