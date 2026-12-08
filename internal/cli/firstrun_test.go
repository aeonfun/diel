package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/update"
	"github.com/aeonfun/aeon-next/internal/version"
)

// fakeTerminal makes init and auth login see a terminal on stdin.
func fakeTerminal(t *testing.T) {
	t.Helper()
	orig := stdinIsTTY
	stdinIsTTY = func() bool { return true }
	t.Cleanup(func() { stdinIsTTY = orig })
}

// noTerminal makes init and auth login see no terminal, whatever runs the test.
func noTerminal(t *testing.T) {
	t.Helper()
	orig := stdinIsTTY
	stdinIsTTY = func() bool { return false }
	t.Cleanup(func() { stdinIsTTY = orig })
}

// isolateHome keeps a test off the real home, omp cache and profile vault.
func isolateHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv(omp.PathEnv, "")
	return home
}

// /dev/null is a character device, not a terminal: `init </dev/null` in CI
// must stay non-interactive (UX-02).
func TestIsTTYRejectsDevNull(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if isTTY(f) {
		t.Fatal("isTTY(/dev/null) = true; a redirect from /dev/null would run the interview")
	}
}

// initScript answers the interview with its defaults (sections 1-5, the
// advanced questions skipped).
const initScript = "\n\n\n\n\n\n\n\n\n"

type firstRunSeams struct {
	logins, runs int
}

func stubFirstRun(t *testing.T, input string, loggedIn bool, loginWorks bool) *firstRunSeams {
	t.Helper()
	s := &firstRunSeams{}
	in, hasAuth, login, run := initStdin, initHasAuth, initLogin, initFirstRun
	t.Cleanup(func() { initStdin, initHasAuth, initLogin, initFirstRun = in, hasAuth, login, run })
	initStdin = strings.NewReader(input)
	initHasAuth = func(*config.File) bool { return loggedIn }
	initLogin = func(_ *config.File, provider string) error {
		s.logins++
		if provider == "" || provider == "auto" {
			t.Errorf("login got provider %q; the interview should name one", provider)
		}
		if loginWorks {
			loggedIn = true
		}
		return nil
	}
	initFirstRun = func(string) int { s.runs++; return 0 }
	return s
}

// A new user with no login used to get a first heartbeat that could only fail.
// Now the interview offers a login, and runs the heartbeat only once one
// exists (UX-01).
func TestInteractiveInitGatesFirstRunOnLogin(t *testing.T) {
	isolateHome(t)
	fakeTerminal(t)
	cases := []struct {
		name           string
		answers        string
		loggedIn, done bool
		logins, runs   int
		want           string
	}{
		{"declines login", "n\nn\n", false, false, 0, 0, "skipped: not signed in to an AI yet"},
		{"login fails", "n\ny\n\n", false, false, 1, 0, "skipped: not signed in to an AI yet"},
		{"logs in then runs", "n\ny\n\ny\n", false, true, 1, 1, "run heartbeat now?"},
		{"already logged in", "n\n\n", true, true, 0, 1, "already set up"},
		{"input ends", "", false, false, 0, 0, "skipped: not signed in to an AI yet"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := stubFirstRun(t, initScript+c.answers, c.loggedIn, c.done)
			dir := filepath.Join(t.TempDir(), "ws")
			code, out := captureStdout(t, func() int { return cmdInit([]string{dir}) })
			if code != 0 {
				t.Fatalf("exit %d\n%s", code, out)
			}
			if s.logins != c.logins || s.runs != c.runs {
				t.Fatalf("logins %d runs %d, want %d and %d\n%s", s.logins, s.runs, c.logins, c.runs, out)
			}
			if !strings.Contains(out, c.want) {
				t.Fatalf("output does not say %q:\n%s", c.want, out)
			}
		})
	}
}

// A bare non-interactive init used to fill $HOME with a workspace (UX-13); on a
// terminal it asks for the directory instead.
func TestBareInitDirectory(t *testing.T) {
	home := isolateHome(t)
	t.Run("refuses home", func(t *testing.T) {
		noTerminal(t)
		t.Chdir(home)
		code, stderr := captureStderr(t, func() int { return cmdInit([]string{"--no-interactive"}) })
		if code != 2 || !strings.Contains(stderr, "aeon init my-agent") {
			t.Fatalf("exit %d, stderr %q", code, stderr)
		}
		if _, err := os.Stat(filepath.Join(home, "aeon.toml")); !os.IsNotExist(err) {
			t.Fatalf("a refused init wrote aeon.toml into home: %v", err)
		}
	})
	t.Run("explicit dot is honoured", func(t *testing.T) {
		noTerminal(t)
		ws := t.TempDir()
		t.Chdir(ws)
		if code, out := captureStdout(t, func() int { return cmdInit([]string{"--no-interactive", "."}) }); code != 0 {
			t.Fatalf("init .: exit %d\n%s", code, out)
		}
	})
	t.Run("asks on a terminal", func(t *testing.T) {
		fakeTerminal(t)
		stubFirstRun(t, "agent1\n"+initScript+"n\nn\n", false, false)
		cwd := t.TempDir()
		t.Chdir(cwd)
		if code, out := captureStdout(t, func() int { return cmdInit(nil) }); code != 0 {
			t.Fatalf("exit %d\n%s", code, out)
		}
		if _, err := os.Stat(filepath.Join(cwd, "agent1", "aeon.toml")); err != nil {
			t.Fatalf("answered directory not used: %v", err)
		}
		if _, err := os.Stat(filepath.Join(cwd, "aeon.toml")); !os.IsNotExist(err) {
			t.Fatal("init also wrote into the current directory")
		}
	})
}

// A source build used to leave the engine pin "self", so a pushed workspace
// ran `go build` on a repo with no Go source every tick (UX-06). Init also
// printed a placeholder `source set <owner/aeon>` (UX-05).
func TestInitPinsEngineAndPrintsIt(t *testing.T) {
	isolateHome(t)
	noTerminal(t)
	// A login on the host (an omp on PATH, a provider key in the env) would
	// drop the login step from the output this test checks.
	hasAuth := initHasAuth
	t.Cleanup(func() { initHasAuth = hasAuth })
	initHasAuth = func(*config.File) bool { return false }
	dir := filepath.Join(t.TempDir(), "ws")
	code, out := captureStdout(t, func() int { return cmdInit([]string{dir}) })
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Actions.SourceRepo != update.DefaultRepo || cfg.Actions.SourceRef != version.Tag() {
		t.Fatalf("[actions] = %q@%q, want %s@%s", cfg.Actions.SourceRepo, cfg.Actions.SourceRef, update.DefaultRepo, version.Tag())
	}
	if strings.Contains(out, "<owner/aeon>") || !strings.Contains(out, update.DefaultRepo+"@"+version.Tag()) {
		t.Fatalf("next steps do not name the real engine:\n%s", out)
	}
	if !strings.Contains(out, "Next, to a first run:\n  1. cd "+dir+"\n  2. aeon auth login") {
		t.Fatalf("next steps do not start with the login:\n%s", out)
	}
	if !strings.Contains(out, "aeon auth token anthropic --repo owner/name") || !strings.Contains(out, "aeon secrets push AEON_SOURCE_TOKEN") {
		t.Fatalf("next steps miss the Actions login or the source token:\n%s", out)
	}
}

// The Actions step names the configured provider's own credential, not always
// the Claude setup-token.
func TestActionsLoginStep(t *testing.T) {
	for provider, want := range map[string]string{
		"":             "aeon auth token anthropic --repo owner/name",
		"auto":         "aeon auth token anthropic --repo owner/name",
		"claude":       "aeon auth token anthropic --repo owner/name",
		"openai-codex": "aeon auth token openai-codex --repo owner/name",
		"openrouter":   "gh secret set OPENROUTER_API_KEY --repo owner/name (or aeon secrets push OPENROUTER_API_KEY)",
	} {
		if got := actionsLoginStep(provider); got != want {
			t.Errorf("actionsLoginStep(%q) = %q, want %q", provider, got, want)
		}
	}
}

// Without a terminal, auth login used to hand omp's picker a pipe and dump a
// Bun stack trace (UX-11). It now refuses before starting omp.
func TestAuthLoginNeedsTerminal(t *testing.T) {
	isolateHome(t)
	noTerminal(t)
	t.Chdir(t.TempDir())
	argv := filepath.Join(t.TempDir(), "argv")
	fake := filepath.Join(t.TempDir(), "omp")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho \"$@\" >> "+argv+"\necho omp 1.0.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(omp.PathEnv, fake)
	code, stderr := captureStderr(t, func() int { return cmdAuth([]string{"login", "anthropic"}) })
	if code != 1 || !strings.Contains(stderr, "needs a terminal") || !strings.Contains(stderr, "aeon auth token") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if got, _ := os.ReadFile(argv); strings.Contains(string(got), "auth-broker") {
		t.Fatalf("omp login started without a terminal: %q", got)
	}
}

// A run that could not start printed its reason only inside the JSON on
// stdout and exited 1 with an empty stderr (UX-12).
func TestFailedRunLine(t *testing.T) {
	no := false
	rec := &ledger.Record{Status: ledger.StatusCompleted, SkillSuccess: &no, Error: "not signed in to any model provider: run `aeon auth login` to sign in"}
	if got := failedRunLine("heartbeat", rec, 1, false); !strings.Contains(got, "run heartbeat failed: not signed in") {
		t.Fatalf("piped run: %q", got)
	}
	if got := failedRunLine("heartbeat", rec, 1, true); got != "" {
		t.Fatalf("a terminal already shows the summary: %q", got)
	}
	if got := failedRunLine("heartbeat", &ledger.Record{Status: ledger.StatusCompleted}, 0, false); got != "" {
		t.Fatalf("a clean run printed %q", got)
	}
}

// `omp status` says plainly that a broken override stops runs (UX-03).
func TestOMPStatusBrokenOverride(t *testing.T) {
	isolateHome(t)
	t.Chdir(t.TempDir())
	t.Setenv(omp.PathEnv, "/usr/bin/false")
	code, out := captureStdout(t, func() int { return cmdOMP([]string{"status"}) })
	if code != 1 || !strings.Contains(out, "runs fail until "+omp.PathEnv) {
		t.Fatalf("exit %d\n%s", code, out)
	}
}
