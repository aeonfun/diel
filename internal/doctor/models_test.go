package doctor

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/pack"
)

// stubCatalog replaces the omp model catalog for one test, so the check never
// runs a host omp.
func stubCatalog(t *testing.T, models []auth.Model, err error) {
	t.Helper()
	prev := modelCatalog
	modelCatalog = func(*config.File) ([]auth.Model, error) { return models, err }
	t.Cleanup(func() { modelCatalog = prev })
}

func catalogOf(selectors ...string) []auth.Model {
	var out []auth.Model
	for _, s := range selectors {
		p := auth.SelectorProvider(s)
		out = append(out, auth.Model{Provider: p, ID: s[len(p)+1:], Selector: s})
	}
	return out
}

func TestModelFindingsCatalog(t *testing.T) {
	cat := catalogOf(
		"anthropic/claude-haiku-4-5",
		"anthropic/claude-sonnet-5-5",
		"anthropic/claude-opus-5-5",
		"zai/glm-5.3",
	)

	t.Run("listed pins pass", func(t *testing.T) {
		stubCatalog(t, cat, nil)
		cfg := loadWorkspace(t)
		cfg.Models.Top = "anthropic/claude-opus-5-5"
		cfg.Models.Standard = "anthropic/claude-sonnet-5-5"
		cfg.Models.Small = "anthropic/claude-haiku-4-5"
		f := modelFindings(cfg)
		if !has(f, "ok", "3 model pin(s) found in the omp catalog") {
			t.Fatalf("want every pin found:\n%s", msgs(f))
		}
		for _, x := range f {
			if x.Level == "warn" {
				t.Fatalf("unexpected warning:\n%s", msgs(f))
			}
		}
	})

	t.Run("missing pin names the fix", func(t *testing.T) {
		stubCatalog(t, cat, nil)
		cfg := loadWorkspace(t)
		cfg.Models.Small = "anthropic/claude-haiku-5-5"
		f := modelFindings(cfg)
		if !has(f, "warn", `[models] small = "anthropic/claude-haiku-5-5" is not in the omp`) ||
			!has(f, "warn", "newer than the pinned omp") ||
			!has(f, "warn", `Fix: [models] small = "anthropic/claude-haiku-4-5"`) {
			t.Fatalf("want a not-in-catalog warning with the fix line:\n%s", msgs(f))
		}
	})

	t.Run("scorer pin is checked", func(t *testing.T) {
		stubCatalog(t, cat, nil)
		cfg := loadWorkspace(t)
		cfg.Models.Scorer = "zai/glm-9"
		if f := modelFindings(cfg); !has(f, "warn", `[models] scorer = "zai/glm-9" is not in the omp`) {
			t.Fatalf("want the scorer pin checked:\n%s", msgs(f))
		}
	})

	t.Run("bare id warns", func(t *testing.T) {
		stubCatalog(t, cat, nil)
		cfg := loadWorkspace(t)
		cfg.Models.Standard = "claude-sonnet-5-5"
		f := modelFindings(cfg)
		if !has(f, "warn", `[models] standard = "claude-sonnet-5-5" is a bare model id`) ||
			!has(f, "warn", `Fix: [models] standard = "anthropic/claude-sonnet-5-5"`) {
			t.Fatalf("want a bare-id warning with the qualified fix:\n%s", msgs(f))
		}
	})

	t.Run("provider not listed", func(t *testing.T) {
		stubCatalog(t, cat, nil)
		cfg := loadWorkspace(t)
		cfg.Models.Top = "openai-codex/gpt-6-astra"
		if f := modelFindings(cfg); !has(f, "warn", "omp lists no openai-codex models") {
			t.Fatalf("want a provider-not-listed warning:\n%s", msgs(f))
		}
	})

	t.Run("provider not listed collapses", func(t *testing.T) {
		stubCatalog(t, cat, nil)
		cfg := loadWorkspace(t)
		cfg.Models.Top = "openai-codex/gpt-6-astra"
		cfg.Models.Standard = "openai-codex/gpt-6.1-sol"
		f := modelFindings(cfg)
		n := 0
		for _, x := range f {
			if strings.Contains(x.Msg, "omp lists no openai-codex models") {
				n++
			}
		}
		if n != 1 || !has(f, "warn", "2 pins ([models] top, [models] standard)") {
			t.Fatalf("want one warning naming both pins:\n%s", msgs(f))
		}
		hints := []modelPin{
			{tier: "standard", val: "openai-codex/gpt-6-sol", fix: "skills/a/skill.toml model_hints.openai-codex"},
			{tier: "standard", val: "openai-codex/gpt-6-sol", fix: "skills/b/skill.toml model_hints.openai-codex"},
		}
		if f := checkModels(cfg, hints, cat, nil); !has(f, "warn", "2 pins (a model_hints, b model_hints)") {
			t.Fatalf("want the skills named:\n%s", msgs(f))
		}
	})

	t.Run("per-skill pin", func(t *testing.T) {
		stubCatalog(t, cat, nil)
		cfg := loadWorkspace(t)
		sc := cfg.Skills["heartbeat"]
		sc.Model = "anthropic/claude-sonnet-4"
		cfg.Skills["heartbeat"] = sc
		f := modelFindings(cfg)
		if !has(f, "warn", `[skills.heartbeat] model = "anthropic/claude-sonnet-4" is not in the omp`) ||
			!has(f, "warn", `Fix: [skills.heartbeat] model = "anthropic/claude-sonnet-5-5"`) {
			t.Fatalf("want the per-skill pin checked:\n%s", msgs(f))
		}
	})

	t.Run("scorer equals worker", func(t *testing.T) {
		stubCatalog(t, cat, nil)
		cfg := loadWorkspace(t)
		cfg.Models.Standard = "anthropic/claude-sonnet-5-5"
		cfg.Models.Scorer = "anthropic/claude-sonnet-5-5"
		f := modelFindings(cfg)
		if !has(f, "warn", "scorer model anthropic/claude-sonnet-5-5 is also a worker model") ||
			!has(f, "warn", `Fix: [models] scorer = "`+config.DefaultModel("anthropic", "scorer")+`"`) {
			t.Fatalf("want a scorer == worker warning:\n%s", msgs(f))
		}
	})
}

// TestModelFindingsWithoutOMP: CI has no omp. The catalog check is skipped with
// a note instead of failing or warning on every pin.
func TestModelFindingsWithoutOMP(t *testing.T) {
	stubCatalog(t, nil, errors.New("omp not found"))
	cfg := loadWorkspace(t)
	cfg.Models.Standard = "anthropic/claude-sonnet-5-5"
	f := modelFindings(cfg)
	if !has(f, "ok", "model ids not checked against the omp catalog (omp not found)") {
		t.Fatalf("want a skip note:\n%s", msgs(f))
	}
	for _, x := range f {
		if x.Level == "error" {
			t.Fatalf("a missing omp must not be an error here:\n%s", msgs(f))
		}
	}
}

// TestUnpinnedTiersOnACoveredProvider: a provider the default table covers runs
// unset tiers on its defaults, so doctor reports them instead of warning.
func TestUnpinnedTiersOnACoveredProvider(t *testing.T) {
	stubCatalog(t, nil, errors.New("omp not found"))
	cfg := loadWorkspace(t)
	cfg.OMP.Provider = "anthropic"
	f := modelFindings(cfg)
	if has(f, "warn", "model tiers unpinned") {
		t.Fatalf("a covered provider should not warn:\n%s", msgs(f))
	}
	if !has(f, "ok", "standard="+config.DefaultModel("anthropic", "standard")) {
		t.Fatalf("want the defaults named:\n%s", msgs(f))
	}
	cfg.OMP.Provider = "mistral"
	if f := modelFindings(cfg); !has(f, "warn", "provider mistral has no default") {
		t.Fatalf("an uncovered provider should warn:\n%s", msgs(f))
	}
}

// TestModelSwapFindings: runs where omp answered on another model than the
// pinned one are reported once per pair; old runs are not.
func TestModelSwapFindings(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	swap := omp.ModelSwap("anthropic/claude-haiku-5-5", "anthropic/claude-haiku-4-5")
	recs := []*ledger.Record{
		{ID: "run_a", CreatedAt: now.Add(-time.Hour), ModelSwap: swap},
		{ID: "run_b", CreatedAt: now.Add(-2 * time.Hour), ModelSwap: swap},
		{ID: "run_old", CreatedAt: now.Add(-30 * 24 * time.Hour), ModelSwap: swap},
		{ID: "run_ok", CreatedAt: now.Add(-time.Hour)},
	}
	f := modelSwapFindings(recs, now)
	if len(f) != 1 || !has(f, "warn", "omp ran anthropic/claude-haiku-4-5 for --model anthropic/claude-haiku-5-5") || !has(f, "warn", "in 2 run(s)") || !has(f, "warn", "latest run_a") {
		t.Fatalf("want one swap finding over the two recent runs:\n%s", msgs(f))
	}
	if f := modelSwapFindings(recs[2:], now); len(f) != 0 {
		t.Fatalf("old or clean runs should not warn:\n%s", msgs(f))
	}
}

// writeSecuritySkill adds a skill to cfg's workspace: one that scans outside
// the workspace when scratch is set, else a plain one recorded in the lock as
// installed from the security pack when fromPack is set.
func writeSecuritySkill(t *testing.T, cfg *config.File, name, model string, scratch, fromPack bool) {
	t.Helper()
	dir := filepath.Join(cfg.WorkspaceDir, "skills", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	man := fmt.Sprintf("name = %q\nmodel = %q\nexternal_scratch = %v\n", name, model, scratch)
	if err := os.WriteFile(filepath.Join(dir, "skill.toml"), []byte(man), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# "+name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if fromPack {
		lock := pack.Lock{Packs: []pack.Entry{{Name: "security", Skills: []string{name}}}}
		raw, _ := json.Marshal(lock)
		if err := os.MkdirAll(filepath.Dir(pack.LockPath(cfg.WorkspaceDir)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pack.LockPath(cfg.WorkspaceDir), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func stubCyberAccess(t *testing.T, access map[string][]string, err error) *int {
	t.Helper()
	calls := 0
	prev := cyberAccess
	cyberAccess = func(*config.File) (map[string][]string, error) { calls++; return access, err }
	t.Cleanup(func() { cyberAccess = prev })
	return &calls
}

// TestCyberFindings covers codex refusing every security skill on the default
// models (extras report item 6): gpt-6-astra and gpt-6.1-sol list only the
// "standard" cyber program, so omp never asks for daybreak_blue and codex
// answers code=cyber_policy.
func TestCyberFindings(t *testing.T) {
	cat := catalogOf(
		"openai-codex/gpt-6-astra",
		"openai-codex/gpt-6.1-sol",
		"openai-codex/gpt-6-sol",
		"openai-codex/gpt-6-luna",
	)
	access := map[string][]string{
		"openai-codex/gpt-6-astra": {"standard"},
		"openai-codex/gpt-6.1-sol": {"standard"},
		"openai-codex/gpt-6-sol":   {"daybreak_blue", "standard"},
		"openai-codex/gpt-6-luna":  {"daybreak_blue", "standard"},
	}
	codex := func(t *testing.T) *config.File {
		cfg := loadWorkspace(t)
		cfg.OMP.Provider = "openai-codex"
		cfg.Models = config.Models{}
		return cfg
	}

	t.Run("default codex model warns with a daybreak fix", func(t *testing.T) {
		stubCatalog(t, cat, nil)
		stubCyberAccess(t, access, nil)
		cfg := codex(t)
		writeSecuritySkill(t, cfg, "vuln-scanner", "standard", true, false)
		writeSecuritySkill(t, cfg, "pvr-triage", "top", false, true)
		f := modelFindings(cfg)
		if !has(f, "warn", "skill vuln-scanner runs on openai-codex/gpt-6.1-sol, which lists no daybreak_blue") ||
			!has(f, "warn", `Fix: [skills.vuln-scanner] model = "openai-codex/gpt-6-sol"`) {
			t.Fatalf("want the scratch skill flagged with a daybreak fix:\n%s", msgs(f))
		}
		if !has(f, "warn", "skill pvr-triage runs on openai-codex/gpt-6-astra") {
			t.Fatalf("want the security pack skill flagged:\n%s", msgs(f))
		}
	})

	t.Run("daybreak model passes", func(t *testing.T) {
		stubCatalog(t, cat, nil)
		stubCyberAccess(t, access, nil)
		cfg := codex(t)
		writeSecuritySkill(t, cfg, "vuln-scanner", "small", true, false)
		if f := modelFindings(cfg); has(f, "warn", "cyber") {
			t.Fatalf("gpt-6-luna lists daybreak_blue, want no warning:\n%s", msgs(f))
		}
	})

	t.Run("model hint replaces the codex default", func(t *testing.T) {
		stubCatalog(t, cat, nil)
		stubCyberAccess(t, access, nil)
		cfg := codex(t)
		writeSecuritySkill(t, cfg, "vuln-scanner", "standard", true, false)
		man := filepath.Join(cfg.WorkspaceDir, "skills", "vuln-scanner", "skill.toml")
		raw, _ := os.ReadFile(man)
		hinted := append(raw, "[model_hints]\nopenai-codex = \"openai-codex/gpt-6-sol\"\n"...)
		if err := os.WriteFile(man, hinted, 0o644); err != nil {
			t.Fatal(err)
		}
		cfg.Models.Standard = config.DefaultModel("openai-codex", "standard") // as init writes it
		if f := modelFindings(cfg); has(f, "warn", "cyber") {
			t.Fatalf("the hinted model lists daybreak_blue, want no warning:\n%s", msgs(f))
		}
		stale := append(raw, "[model_hints]\nopenai-codex = \"openai-codex/gpt-5-gone\"\n"...)
		if err := os.WriteFile(man, stale, 0o644); err != nil {
			t.Fatal(err)
		}
		if f := modelFindings(cfg); !has(f, "warn", `skills/vuln-scanner/skill.toml model_hints.openai-codex = "openai-codex/gpt-5-gone" is not in the omp`) {
			t.Fatalf("want a stale hint checked against the catalog:\n%s", msgs(f))
		}
	})

	t.Run("hint for a provider the instance never runs on is not a pin", func(t *testing.T) {
		stubCatalog(t, cat, nil)
		stubCyberAccess(t, access, nil)
		cfg := loadWorkspace(t)
		cfg.OMP.Provider = "openrouter"
		writeSecuritySkill(t, cfg, "vuln-scanner", "standard", true, false)
		man := filepath.Join(cfg.WorkspaceDir, "skills", "vuln-scanner", "skill.toml")
		raw, _ := os.ReadFile(man)
		stale := append(raw, "[model_hints]\nopenai-codex = \"openai-codex/gpt-5-gone\"\n"...)
		if err := os.WriteFile(man, stale, 0o644); err != nil {
			t.Fatal(err)
		}
		if f := modelFindings(cfg); has(f, "warn", "model_hints.openai-codex") {
			t.Fatalf("an openrouter instance never runs the codex hint, want no finding:\n%s", msgs(f))
		}
		cfg.Cascade.Order = []string{"openrouter", "openai-codex"}
		if f := modelFindings(cfg); !has(f, "warn", "model_hints.openai-codex") {
			t.Fatalf("codex in [cascade].order runs the hint, want it checked:\n%s", msgs(f))
		}
	})

	t.Run("other skills and providers are not checked", func(t *testing.T) {
		stubCatalog(t, cat, nil)
		calls := stubCyberAccess(t, access, nil)
		cfg := codex(t)
		writeSecuritySkill(t, cfg, "notes", "standard", false, false)
		modelFindings(cfg)
		cfg = loadWorkspace(t)
		cfg.OMP.Provider = "anthropic"
		writeSecuritySkill(t, cfg, "vuln-scanner", "standard", true, false)
		modelFindings(cfg)
		if *calls != 0 {
			t.Fatalf("cyber access read %d time(s), want none", *calls)
		}
	})

	t.Run("unreadable cache is noted", func(t *testing.T) {
		stubCatalog(t, cat, nil)
		stubCyberAccess(t, nil, errors.New("no omp model cache"))
		cfg := codex(t)
		writeSecuritySkill(t, cfg, "vuln-scanner", "standard", true, false)
		if f := modelFindings(cfg); !has(f, "ok", "codex cyber access of security skills' models not checked (no omp model cache)") {
			t.Fatalf("want an unchecked note:\n%s", msgs(f))
		}
	})
}
