package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/daemon"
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
	home := isolateHome(t)
	// A stored anthropic row in the work profile, so logout has something to
	// remove (without sqlite3 the vault is unreadable and omp decides).
	if sq, err := exec.LookPath("sqlite3"); err == nil {
		db := filepath.Join(home, ".omp", "profiles", "work", "agent", "agent.db")
		if err := os.MkdirAll(filepath.Dir(db), 0o755); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(sq, db, "CREATE TABLE auth_credentials (provider TEXT, credential_type TEXT, data TEXT, disabled_cause TEXT); INSERT INTO auth_credentials VALUES ('anthropic','oauth','x',NULL);").CombinedOutput(); err != nil {
			t.Fatalf("seed vault: %v %s", err, out)
		}
	}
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

// auth login/logout refuse an unknown provider before omp runs (omp dumped its
// bundled source and a stack trace), and logout of a provider the profile
// holds no login for says so instead of omp's "Logged out".
func TestAuthRejectsUnknownAndEmptyLogout(t *testing.T) {
	fakeTerminal(t)
	isolateHome(t)
	t.Chdir(t.TempDir())
	argv := filepath.Join(t.TempDir(), "argv")
	fake := filepath.Join(t.TempDir(), "omp")
	script := "#!/bin/sh\n[ \"$1\" = --version ] && { echo omp 1.0.0; exit 0; }\necho \"$@\" >> " + argv + "\n" +
		"case \"$*\" in *'auth-broker list'*) echo '[{\"id\":\"anthropic\",\"name\":\"Anthropic\"},{\"id\":\"openrouter\",\"name\":\"OpenRouter\"}]';; esac\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(omp.PathEnv, fake)
	for _, sub := range []string{"login", "logout"} {
		code, stderr := captureStderr(t, func() int { return cmdAuth([]string{sub, "nosuchprov"}) })
		if code != 2 || !strings.Contains(stderr, `unknown provider "nosuchprov"`) || !strings.Contains(stderr, "aeon auth providers") {
			t.Fatalf("auth %s nosuchprov: exit %d, stderr %q", sub, code, stderr)
		}
	}
	code, stderr := captureStderr(t, func() int { return cmdAuth([]string{"logout", "openrouter"}) })
	if code != 1 || !strings.Contains(stderr, "nothing to log out") {
		t.Fatalf("logout with nothing stored: exit %d, stderr %q", code, stderr)
	}
	if got, _ := os.ReadFile(argv); strings.Contains(string(got), "auth-broker login") || strings.Contains(string(got), "auth-broker logout") {
		t.Fatalf("omp login/logout ran: %q", got)
	}
}

// auth status names a CLAUDE_CODE_OAUTH_TOKEN signed-in anthropic row by that
// var and by where it was set (daemon.env here), not as ANTHROPIC_OAUTH_TOKEN
// from the environment.
func TestWithEnvKeysNamesClaudeCodeTokenSource(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("ANTHROPIC_OAUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	ws := t.TempDir()
	path := daemon.EnvPath(ws)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-daemon\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := daemon.LoadEnv(ws); err != nil {
		t.Fatal(err)
	}
	auth.MapClaudeCodeToken()
	want := "CLAUDE_CODE_OAUTH_TOKEN (daemon.env)"
	got := withEnvKeys([]auth.Subscription{{Provider: "anthropic", Name: auth.ClaudeCodeRowName}}, func(string) string { return "" })
	if len(got) != 1 || got[0].Name != want {
		t.Fatalf("durable row = %+v, want name %q", got, want)
	}
	env := map[string]string{"ANTHROPIC_OAUTH_TOKEN": "sk-ant-oat01-daemon"}
	got = withEnvKeys(nil, func(k string) string { return env[k] })
	if len(got) != 1 || got[0].Name != want {
		t.Fatalf("env row = %+v, want name %q", got, want)
	}
}

// auth status lists a provider whose API key is in the environment (a run uses
// it, doctor counts it) instead of "Not signed in".
func TestWithEnvKeys(t *testing.T) {
	env := map[string]string{"OPENROUTER_API_KEY": "sk-or-x"}
	got := withEnvKeys(nil, func(k string) string { return env[k] })
	if len(got) != 1 || got[0].Provider != "openrouter" || !strings.Contains(got[0].Name, "OPENROUTER_API_KEY") {
		t.Fatalf("withEnvKeys = %+v", got)
	}
}
