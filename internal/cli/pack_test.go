package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/scaffold"
	"github.com/aeonfun/aeon-next/internal/secrets"
)

// TestPackInstallCatalogNameNotVendored: in a state-only workspace (no
// examples/ next to it) a catalog name is fetched from the engine source, and
// when that fails too it ends in the same plain message the TUI gives, not a
// git clone of a bare word.
func TestPackInstallCatalogNameNotVendored(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.Init(dir, true); err != nil {
		t.Fatal(err)
	}
	chdir(t, dir)
	t.Setenv("AEON_GIT_BASE", "file://"+filepath.ToSlash(filepath.Join(t.TempDir(), "none")))
	t.Setenv("AEON_SOURCE_TOKEN", "x")
	code, stderr := captureStderr(t, func() int { return cmdPack([]string{"install", "research"}) })
	if code != 1 || !strings.Contains(stderr, "pack research is not vendored here and fetching it from aeonfun/aeon-next@") ||
		!strings.Contains(stderr, "install it by path or git URL") || strings.Contains(stderr, "git clone") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}

// pack install used to end "enable explicitly in aeon.toml when you want it",
// and pack enable printed only "enable <skill>" (M12, M7). Install now ends
// with the exact command, and enable says when the skill runs and what it
// works on.
func TestPackInstallAndEnableSayWhatNext(t *testing.T) {
	isolateHome(t)
	dir := t.TempDir()
	if err := scaffold.Init(dir, false); err != nil {
		t.Fatal(err)
	}
	src, err := filepath.Abs(filepath.Join("..", "..", "examples", "research"))
	if err != nil {
		t.Fatal(err)
	}
	chdir(t, dir)
	code, out := captureStdout(t, func() int { return cmdPack([]string{"install", src}) })
	if code != 0 {
		t.Fatalf("install: exit %d\n%s", code, out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if last := strings.TrimSpace(lines[len(lines)-1]); !strings.HasPrefix(last, "aeon pack enable ") || strings.Contains(out, "enable explicitly") {
		t.Fatalf("install does not end with the enable command:\n%s", out)
	}
	code, out = captureStdout(t, func() int { return cmdPack([]string{"enable", "digest"}) })
	if code != 0 || !strings.Contains(out, `digest is on: it runs on the schedule "0 14 * * *" (UTC time)`) || !strings.Contains(out, "STRATEGY.md") {
		t.Fatalf("enable digest: exit %d\n%s", code, out)
	}
	code, out = captureStdout(t, func() int { return cmdPack([]string{"enable", "propose-work"}) })
	if code != 0 || !strings.Contains(out, "It has no schedule, so it runs when you ask: aeon run propose-work") {
		t.Fatalf("enable propose-work: exit %d\n%s", code, out)
	}
}

// pack enable web-pentest suggested a daily schedule for a skill its manifest
// says is never scheduled. A critical skill now gets the by-hand --confirm line.
func TestPackEnableCriticalSuggestsNoSchedule(t *testing.T) {
	isolateHome(t)
	dir := t.TempDir()
	if err := scaffold.Init(dir, false); err != nil {
		t.Fatal(err)
	}
	src, err := filepath.Abs(filepath.Join("..", "..", "examples", "security"))
	if err != nil {
		t.Fatal(err)
	}
	chdir(t, dir)
	if code, out := captureStdout(t, func() int { return cmdPack([]string{"install", src}) }); code != 0 {
		t.Fatalf("install: exit %d\n%s", code, out)
	}
	code, out := captureStdout(t, func() int { return cmdPack([]string{"enable", "web-pentest"}) })
	if code != 0 || !strings.Contains(out, "aeon run web-pentest --confirm") || strings.Contains(out, "add schedule") {
		t.Fatalf("enable web-pentest: exit %d\n%s", code, out)
	}
}

// auth providers listed omp's 80-odd ids in its own order; the common ones
// come first now.
func TestLoginCatalogCommonFirst(t *testing.T) {
	var b strings.Builder
	printLoginCatalog(&b, []auth.Provider{{ID: "abliteration", Name: "A"}, {ID: "xai-oauth", Name: "Grok"}, {ID: "anthropic", Name: "Claude"}, {ID: "umans", Name: "U"}})
	out := b.String()
	if !strings.HasPrefix(out, "Most used") || strings.Index(out, "anthropic") > strings.Index(out, "xai-oauth") || strings.Index(out, "xai-oauth") > strings.Index(out, "All others") || strings.Index(out, "abliteration") < strings.Index(out, "All others") {
		t.Fatalf("catalog order:\n%s", out)
	}
}

// With no GitHub repo, secrets listed REPO and WORKFLOW columns of "?" and
// rows only an Actions run needs (L7).
func TestSecretsTableLocalOnly(t *testing.T) {
	rows := []secrets.Row{
		{Item: secrets.Item{Name: "TELEGRAM_BOT_TOKEN", Secret: "TELEGRAM_BOT_TOKEN", Kind: secrets.KindChannel}, NeededBy: "telegram", LocalState: "unset", RepoState: "?", WorkflowState: "?"},
		{Item: secrets.Item{Name: "POSTHOG_KEY", Secret: "POSTHOG_KEY", Kind: secrets.KindSkill}, NeededBy: "kpi", LocalState: "-", RepoState: "?", WorkflowState: "?"},
		{Item: secrets.Item{Name: secrets.SourceToken, Secret: secrets.SourceToken, Kind: secrets.KindEngine, Optional: true}, NeededBy: "engine", LocalState: "unset", RepoState: "?", WorkflowState: "?"},
	}
	var b strings.Builder
	printSecretsTable(&b, rows, "", "no GitHub repo (pass --repo owner/name)", false, "aeonfun/aeon-next")
	out := b.String()
	if strings.Contains(out, "REPO") || strings.Contains(out, "WORKFLOW") || strings.Contains(out, "POSTHOG_KEY") || strings.Contains(out, secrets.SourceToken) {
		t.Fatalf("local table shows what does not apply:\n%s", out)
	}
	if !strings.Contains(out, "TELEGRAM_BOT_TOKEN") || !strings.Contains(out, "2 more only matter on GitHub Actions") || !strings.Contains(out, "fix: aeon secrets set TELEGRAM_BOT_TOKEN") {
		t.Fatalf("local table:\n%s", out)
	}
}
