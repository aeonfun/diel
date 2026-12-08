package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// `aeon auth token <provider> --repo owner/name` only pushes a secret to
// the named repo, so it must work outside a workspace instead of failing on a
// missing aeon.toml. Without --repo it still needs the workspace's origin.
func TestAuthTokenWithRepoRunsOutsideWorkspace(t *testing.T) {
	t.Chdir(t.TempDir())
	code, stderr := captureStderr(t, func() int { return cmdAuth([]string{"token", "zai", "--repo", "o/n"}) })
	if strings.Contains(stderr, "aeon.toml not found") {
		t.Fatalf("auth token --repo asked for a workspace: %q", stderr)
	}
	if code != 1 || !strings.Contains(stderr, "no token on stdin") {
		t.Fatalf("code %d, stderr %q", code, stderr)
	}
	code, stderr = captureStderr(t, func() int { return cmdAuth([]string{"token", "zai"}) })
	if code != 1 || !strings.Contains(stderr, "aeon.toml not found") {
		t.Fatalf("without --repo: code %d, stderr %q", code, stderr)
	}
}

// auth login/logout/push-secret are profile-scoped and must run outside a
// workspace: they touch the profile vault, not aeon.toml. Only push-secret
// without --repo (which defaults the repo from the git origin) needs one.
func TestAuthProfileCommandsRunOutsideWorkspace(t *testing.T) {
	fakeTerminal(t)
	t.Chdir(t.TempDir())
	argv := filepath.Join(t.TempDir(), "argv")
	bin := t.TempDir()
	fake := filepath.Join(bin, "omp")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\n[ \"$1\" = --version ] && { echo omp 1.0.0; exit 0; }\necho \"$@\" >> "+argv+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(omp.PathEnv, fake)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, sub := range []string{"login", "logout"} {
		_, stderr := captureStderr(t, func() int {
			return cmdAuth([]string{sub, "--profile", "aeon", "openai-codex"})
		})
		if strings.Contains(stderr, "aeon.toml not found") {
			t.Fatalf("auth %s asked for a workspace outside one: %q", sub, stderr)
		}
	}
	// push-secret with --repo needs no workspace; without --repo it still does.
	_, stderr := captureStderr(t, func() int {
		return cmdAuth([]string{"push-secret", "openai-codex", "--repo", "o/n", "--profile", "aeon"})
	})
	if strings.Contains(stderr, "aeon.toml not found") {
		t.Fatalf("auth push-secret --repo asked for a workspace: %q", stderr)
	}
	code, stderr := captureStderr(t, func() int { return cmdAuth([]string{"push-secret", "openai-codex"}) })
	if code != 1 || !strings.Contains(stderr, "aeon.toml not found") {
		t.Fatalf("push-secret without --repo: code %d, stderr %q", code, stderr)
	}
}

// auth login and logout take --profile like the other auth commands, instead
// of handing "--profile" to omp as the provider.
func TestAuthLoginLogoutProfileFlag(t *testing.T) {
	fakeTerminal(t)
	ws := t.TempDir()
	if err := scaffold.MustInit(ws, false); err != nil {
		t.Fatal(err)
	}
	t.Chdir(ws)
	argv := filepath.Join(t.TempDir(), "argv")
	bin := t.TempDir()
	fake := filepath.Join(bin, "omp")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\n[ \"$1\" = --version ] && { echo omp 1.0.0; exit 0; }\necho \"$@\" >> "+argv+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(omp.PathEnv, fake)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, sub := range []string{"login", "logout"} {
		if code := cmdAuth([]string{sub, "--profile", "work", "anthropic"}); code != 0 {
			t.Fatalf("auth %s: exit %d", sub, code)
		}
	}
	got, _ := os.ReadFile(argv)
	for _, want := range []string{"--profile work auth-broker login anthropic", "--profile work auth-broker logout anthropic"} {
		if !strings.Contains(string(got), want) {
			t.Errorf("omp argv missing %q:\n%s", want, got)
		}
	}
}
