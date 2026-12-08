package doctor

import (
	"errors"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// No login fails doctor, first, and says how to sign in in plain words.
func TestRunFailsFirstWithoutALogin(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	stubCatalog(t, nil, errors.New("omp not installed"))
	cfg := loadWorkspace(t)
	prev := hasAuth
	t.Cleanup(func() { hasAuth = prev })
	hasAuth = func(*config.File) bool { return false }
	f := Run(cfg)
	if len(f) == 0 || f[0].Level != "error" || !has(f[:1], "error", "not signed in to any model provider") || !has(f[:1], "error", "aeon auth login") || !has(f[:1], "error", "ANTHROPIC_API_KEY") {
		t.Fatalf("want the login failure first:\n%s", msgs(f))
	}
	hasAuth = func(*config.File) bool { return true }
	if f := Run(cfg); has(f, "error", "not signed in") {
		t.Fatalf("a login clears it:\n%s", msgs(f))
	}
}

func TestSQLiteFindings(t *testing.T) {
	if f := sqliteFindings(true, func() string { return "x" }); len(f) != 0 {
		t.Fatalf("sqlite3 present: %v", f)
	}
	f := sqliteFindings(false, func() string { return "sudo apt install sqlite3" })
	if !has(f, "warn", "sqlite3 is not installed") || !has(f, "warn", "cannot mask") || !has(f, "warn", "sudo apt install sqlite3") {
		t.Fatalf("missing sqlite3: %v", f)
	}
}

func TestProviderFindings(t *testing.T) {
	for _, p := range []string{"auto", "anthropic", "claude", "openai-codex"} {
		if f := providerFindings(p); len(f) != 0 {
			t.Errorf("%s: %v", p, f)
		}
	}
	f := providerFindings("antropic")
	if !has(f, "warn", `[omp] provider "antropic" is not a provider Aeon Next knows`) || !has(f, "warn", `Did you mean "anthropic"?`) || !has(f, "warn", "openai-codex") {
		t.Fatalf("typo: %v", f)
	}
}

// A workspace with no GitHub origin and no pass store has nothing for pass to
// keep in step, so a fresh local one gets no pass warning.
func TestNoPassWarningWithoutARepo(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GITHUB_ACTIONS", "")
	cfg := loadWorkspace(t)
	list, err := skill.List(cfg.WorkspaceDir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if f := secretFindings(cfg, list); has(f, "warn", "not kept in pass") {
		t.Fatalf("local workspace warned about pass:\n%s", msgs(f))
	}
}
