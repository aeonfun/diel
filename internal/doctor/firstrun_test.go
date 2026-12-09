package doctor

import (
	"errors"
	"strings"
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
	prevLogin := hasLogin
	t.Cleanup(func() { hasLogin = prevLogin })
	hasLogin = func(*config.File, string) bool { return true }
	if f := Run(cfg); has(f, "error", "not signed in") || has(f, "error", "key or login") {
		t.Fatalf("a login clears it:\n%s", msgs(f))
	}
}

// A login to another provider does not clear doctor when [omp] provider names
// one with no key: every run goes there and is refused.
func TestRunFailsWhenTheNamedProviderHasNoLogin(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	stubCatalog(t, nil, errors.New("omp not installed"))
	cfg := loadWorkspace(t)
	cfg.OMP.Provider = "openrouter"
	prev, prevLogin := hasAuth, hasLogin
	t.Cleanup(func() { hasAuth, hasLogin = prev, prevLogin })
	hasAuth = func(*config.File) bool { return true } // an anthropic token
	hasLogin = func(_ *config.File, p string) bool { return p == "anthropic" }
	f := Run(cfg)
	if len(f) == 0 || !has(f[:1], "error", "no openrouter key or login") || !has(f[:1], "error", "OPENROUTER_API_KEY") {
		t.Fatalf("want the openrouter failure first:\n%s", msgs(f))
	}
	cfg.OMP.Provider = "anthropic"
	if f := Run(cfg); has(f, "error", "key or login") {
		t.Fatalf("anthropic login clears it:\n%s", msgs(f))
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

// On a machine whose schedule runs on Actions ([scheduler] owner =
// "actions"), a missing login here is a note, not an error: Actions runs
// with the repo's secrets. It names the omp profile looked in, and a login
// omp disabled there.
func TestMissingLoginIsANoteWhenActionsOwnsTheSchedule(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	stubCatalog(t, nil, errors.New("omp not installed"))
	cfg := loadWorkspace(t)
	cfg.OMP.Provider = "openai-codex"
	cfg.OMP.Profile = "miniaeon"
	prev, prevLogin, prevDis := hasAuth, hasLogin, disabledLogin
	t.Cleanup(func() { hasAuth, hasLogin, disabledLogin = prev, prevLogin, prevDis })
	hasAuth = func(*config.File) bool { return true }
	hasLogin = func(*config.File, string) bool { return false }
	disabledLogin = func(*config.File, string) string { return "refresh token revoked" }

	cfg.Scheduler.Owner = "local"
	f := credentialFindings(cfg)
	if !has(f, "error", `no openai-codex key or login (omp profile "miniaeon": its openai-codex login there was disabled by omp, refresh token revoked)`) {
		t.Fatalf("local owner: %s", msgs(f))
	}
	cfg.Scheduler.Owner = "actions"
	f = credentialFindings(cfg)
	if len(f) != 1 || f[0].Level != "note" || !has(f, "note", "the schedule runs on GitHub Actions") {
		t.Fatalf("actions owner: %s", msgs(f))
	}
	for _, x := range Run(cfg) {
		if x.Level == "error" && strings.Contains(x.Msg, "key or login") {
			t.Fatalf("still an error: %s", x.Msg)
		}
	}
	// An enabled skill pinned to runtime = "local" is scheduled on this
	// machine even so: its runs are refused here, so it stays an error.
	list, err := skill.List(cfg.WorkspaceDir, cfg)
	if err != nil || len(list) == 0 {
		t.Fatalf("skills: %v", err)
	}
	if cfg.Skills == nil {
		cfg.Skills = map[string]config.SkillConfig{}
	}
	sc := cfg.Skills[list[0].Name]
	sc.Enabled, sc.Runtime = true, "local"
	cfg.Skills[list[0].Name] = sc
	if f := credentialFindings(cfg); !has(f, "error", "every run is refused") {
		t.Fatalf("actions owner, %s pinned local: %s", list[0].Name, msgs(f))
	}
	delete(cfg.Skills, list[0].Name)
	// On the Actions runner itself it stays an error: that run is refused.
	t.Setenv("GITHUB_ACTIONS", "true")
	if f := credentialFindings(cfg); !has(f, "error", "every run is refused") {
		t.Fatalf("on actions: %s", msgs(f))
	}
}
