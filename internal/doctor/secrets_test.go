package doctor

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/secrets"
	"github.com/aeonfun/diel/internal/skill"
)

func TestSecretFindings(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("POSTHOG_KEY", "")
	t.Setenv("BREW_TOKEN", "")
	cfg := loadWorkspace(t)
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/acme/inst.git"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = cfg.WorkspaceDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	cfg.OMP.Provider = "anthropic"
	// Only outbound "on" hands GH_GLOBAL to a run; off and approve withhold it.
	cfg.Security.Outbound = "on"
	cfg.Grants = map[string]config.Grant{"repo": {Capabilities: []string{"repository_read"}}}
	list := []*skill.Skill{
		{Name: "scanner", Enabled: true, Runtime: "any", Capabilities: []string{"repository_read"}, Secrets: []string{"GH_TOKEN?", "POSTHOG_KEY"}},
		{Name: "brew", Enabled: true, Runtime: "local", Secrets: []string{"BREW_TOKEN"}},
	}
	repoNames := map[string]bool{"CLAUDE_CODE_OAUTH_TOKEN": true}
	asked := ""
	orig := repoSecretNames
	repoSecretNames = func(repo string) map[string]bool { asked = repo; return repoNames }
	t.Cleanup(func() { repoSecretNames = orig })

	f := secretFindings(cfg, list)
	if asked != "acme/inst" {
		t.Fatalf("repo checked = %q", asked)
	}
	for _, want := range []string{
		"secret POSTHOG_KEY (needed by scanner) is unset on this machine",
		"secret BREW_TOKEN (needed by brew) is unset on this machine",
		"skill scanner holds a repository grant and asks for a GitHub token, but on Actions it gets only github.token, which only reads this repo: DIEL_CROSS_REPO_TOKEN is not a repo secret and not mapped by the workflow",
		"does not map POSTHOG_KEY",
		"repo acme/inst has no secret POSTHOG_KEY",
	} {
		if !has(f, "warn", want) {
			t.Fatalf("missing %q in:\n%s", want, msgs(f))
		}
	}
	if has(f, "warn", "CLAUDE_CODE_OAUTH_TOKEN") {
		t.Fatalf("login on the repo still flagged:\n%s", msgs(f))
	}

	// Set locally, pushed, and mapped: only the local-only skill's gap is left.
	t.Setenv("POSTHOG_KEY", "placeholder-doctor")
	repoNames["POSTHOG_KEY"], repoNames[secrets.CrossRepoSecret] = true, true
	path := secrets.WorkflowPath(cfg.WorkspaceDir)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	next, _, err := secrets.SyncWorkflow(raw, []string{"GH_GLOBAL", "POSTHOG_KEY"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, next, 0o644); err != nil {
		t.Fatal(err)
	}
	f = secretFindings(cfg, list)
	if len(f) != 2 || !has(f, "warn", "BREW_TOKEN") || !has(f, "warn", "secrets are not kept in pass") {
		t.Fatalf("want only the BREW_TOKEN and pass warnings:\n%s", msgs(f))
	}
}

// Doctor names each missing piece of the pass store until secrets init has
// set it all up: the folder, the store's key, the hook and the registry.
func TestPassFinding(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	store := filepath.Join(home, "store")
	t.Setenv("PASSWORD_STORE_DIR", store)
	bin := t.TempDir()
	for _, tool := range []string{"pass", "gpg"} {
		if err := os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cfg := loadWorkspace(t)
	if f, ok := passFinding(cfg); !ok || !strings.Contains(f.Msg, "not kept in pass") {
		t.Fatalf("no prefix: %+v %v", f, ok)
	}
	cfg.Secrets.PassPrefix = "diel/inst"
	if f, ok := passFinding(cfg); !ok || !strings.Contains(f.Msg, "has no key yet") {
		t.Fatalf("no store key: %+v %v", f, ok)
	}
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, ".gpg-id"), []byte("KEY\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if f, ok := passFinding(cfg); !ok || !strings.Contains(f.Msg, "do not reach the repo") {
		t.Fatalf("no hook: %+v %v", f, ok)
	}
	if out, err := exec.Command("git", "init", "-q", store).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if err := secrets.InstallHook(store, "/x/diel"); err != nil {
		t.Fatal(err)
	}
	if _, ok := passFinding(cfg); !ok {
		t.Fatal("an unregistered workspace still needs secrets init")
	}
	if err := secrets.Register(cfg.WorkspaceDir); err != nil {
		t.Fatal(err)
	}
	if f, ok := passFinding(cfg); ok {
		t.Fatalf("all set, still warned: %+v", f)
	}
}

// A model login a local run needs is met by the omp vault, and a private
// engine source makes its token required on the repo, worded as a read of
// the source repo.
func TestSecretFindingsLoginAndSource(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("ANTHROPIC_OAUTH_TOKEN", "")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	cfg := loadWorkspace(t)
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/acme/inst.git"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = cfg.WorkspaceDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	cfg.OMP.Provider = "anthropic"
	cfg.Actions.SourceRepo = "acme/engine"
	cfg.Grants = map[string]config.Grant{"model": {Capabilities: []string{"model_credentials"}, Targets: []string{"anthropic"}}}
	list := []*skill.Skill{{Name: "scanner", Enabled: true, Runtime: "any", Secrets: []string{"ANTHROPIC_OAUTH_TOKEN?"}}}
	repoNames := map[string]bool{"CLAUDE_CODE_OAUTH_TOKEN": true}
	origNames, origLogins, origPrivate := repoSecretNames, localLogins, sourcePrivate
	t.Cleanup(func() { repoSecretNames, localLogins, sourcePrivate = origNames, origLogins, origPrivate })
	repoSecretNames = func(string) map[string]bool { return repoNames }
	vault := map[string]bool{}
	localLogins = func(*config.File) map[string]bool { return vault }
	private, known := true, true
	sourcePrivate = func(repo string) (bool, bool) {
		if repo != "acme/engine" {
			t.Fatalf("visibility asked for %q", repo)
		}
		return private, known
	}

	f := secretFindings(cfg, list)
	if !has(f, "warn", "model login anthropic is not signed in on this machine") {
		t.Fatalf("no login anywhere should warn:\n%s", msgs(f))
	}
	for _, want := range []string{"engine source repo acme/engine is private", "READ the engine source repo acme/engine (not this instance repo)", "Contents: Read"} {
		if !has(f, "warn", want) {
			t.Fatalf("missing %q in:\n%s", want, msgs(f))
		}
	}

	vault["anthropic"] = true
	f = secretFindings(cfg, list)
	if has(f, "warn", "ANTHROPIC_OAUTH_TOKEN") || has(f, "warn", "model login") {
		t.Fatalf("an omp vault login still flagged as unset:\n%s", msgs(f))
	}

	private = false
	if f := secretFindings(cfg, list); has(f, "warn", "DIEL_SOURCE_TOKEN") {
		t.Fatalf("a public source needs no token:\n%s", msgs(f))
	}
	private, known = true, false
	if f := secretFindings(cfg, list); has(f, "warn", "DIEL_SOURCE_TOKEN") {
		t.Fatalf("an unknown visibility stays advisory:\n%s", msgs(f))
	}
	private, known = true, true
	// The fleet PAT is no source fallback: the run job would hand it to a skill.
	repoNames["GH_GLOBAL"] = true
	if f := secretFindings(cfg, list); !has(f, "warn", "DIEL_SOURCE_TOKEN") {
		t.Fatalf("GH_GLOBAL alone must not cover the source checkout:\n%s", msgs(f))
	}
	repoNames["GH_OPERATOR_TOKEN"] = true
	if f := secretFindings(cfg, list); has(f, "warn", "DIEL_SOURCE_TOKEN") {
		t.Fatalf("the GH_OPERATOR_TOKEN fallback covers the source checkout:\n%s", msgs(f))
	}
}
