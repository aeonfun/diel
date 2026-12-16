package auth

import (
	"os"
	"testing"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/omp"
)

// TestScoreModelWordBoundaries pins the fuzzy-match fixes: tier marks match
// whole words of the id and name, never substrings or the provider prefix.
func TestScoreModelWordBoundaries(t *testing.T) {
	for _, c := range []struct {
		m    Model
		tier string
		max  int // the score must not exceed this
	}{
		// "mini" inside "gemini" is not a small mark.
		{Model{Provider: "google", ID: "gemini-3.1-pro", Selector: "google/gemini-3.1-pro"}, "small", 0},
		// "max" inside "minimax" is not a top mark.
		{Model{Provider: "minimax-code", ID: "MiniMax-M3", Selector: "minimax-code/MiniMax-M3", Name: "MiniMax-M3"}, "top", 0},
		// A fast flagship is not small.
		{Model{Provider: "cursor", ID: "claude-opus-5-5-fast", Selector: "cursor/claude-opus-5-5-fast"}, "small", 0},
	} {
		if got := scoreModel(c.m, c.tier); got > c.max {
			t.Errorf("scoreModel(%s, %s) = %d, want <= %d", c.m.Selector, c.tier, got, c.max)
		}
	}
	// The provider prefix "openai-codex" does not make every codex model a
	// codex match: astra and luna rank below the plain sol for standard.
	codex := []Model{
		{Provider: "openai-codex", ID: "gpt-6-astra", Selector: "openai-codex/gpt-6-astra"},
		{Provider: "openai-codex", ID: "gpt-6-luna", Selector: "openai-codex/gpt-6-luna"},
		{Provider: "openai-codex", ID: "gpt-6.1-sol", Selector: "openai-codex/gpt-6.1-sol"},
	}
	for tier, want := range map[string]string{
		"standard": "openai-codex/gpt-6.1-sol",
		"small":    "openai-codex/gpt-6-luna",
		"top":      "openai-codex/gpt-6-astra",
	} {
		if got := PickSelector(codex, "openai-codex", tier); got != want {
			t.Errorf("codex %s -> %q, want %q", tier, got, want)
		}
	}
	// gemini: pro is top, flash is small, never the other way round.
	gem := []Model{
		{Provider: "google-gemini-cli", ID: "gemini-3.1-pro-preview", Selector: "google-gemini-cli/gemini-3.1-pro-preview"},
		{Provider: "google-gemini-cli", ID: "gemini-3.8-flash", Selector: "google-gemini-cli/gemini-3.8-flash"},
	}
	if got := PickSelector(gem, "google-gemini-cli", "small"); got != "google-gemini-cli/gemini-3.8-flash" {
		t.Errorf("gemini small -> %q", got)
	}
	if got := PickSelector(gem, "google-gemini-cli", "top"); got != "google-gemini-cli/gemini-3.1-pro-preview" {
		t.Errorf("gemini top -> %q", got)
	}
	// fable is a top-tier family.
	fable := []Model{
		{Provider: "anthropic", ID: "claude-sonnet-5-5", Selector: "anthropic/claude-sonnet-5-5"},
		{Provider: "anthropic", ID: "claude-fable-5-1", Selector: "anthropic/claude-fable-5-1"},
	}
	if got := PickSelector(fable, "anthropic", "top"); got != "anthropic/claude-fable-5-1" {
		t.Errorf("top with fable -> %q", got)
	}
}

func TestHasWord(t *testing.T) {
	for _, c := range []struct {
		text, word string
		want       bool
	}{
		{"gpt-5.4-mini", "mini", true},
		{"gemini-3-flash", "mini", false},
		{"minimax-m3", "max", false},
		{"claude-opus-4-8-max", "max", true},
		{"kimi-k2.5", "k2", true},
		{"gemini-3-pro gemini 3 pro", "pro", true},
		{"preview", "pro", false},
		{"mini mini", "mini", true},
	} {
		if got := hasWord(c.text, c.word); got != c.want {
			t.Errorf("hasWord(%q, %q) = %v, want %v", c.text, c.word, got, c.want)
		}
	}
}

func TestSelectorProvider(t *testing.T) {
	for in, want := range map[string]string{
		"anthropic/claude-sonnet-5-5":          "anthropic",
		"openrouter/anthropic/claude-opus-5.5": "openrouter",
		" Cursor/claude-opus-5-5 ":             "cursor",
		"claude-sonnet-5-5":                    "",
		"":                                     "",
	} {
		if got := SelectorProvider(in); got != want {
			t.Errorf("SelectorProvider(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDefaultForNeedsTheCatalog(t *testing.T) {
	listed := []Model{{Provider: "anthropic", ID: "claude-sonnet-5-5", Selector: "anthropic/claude-sonnet-5-5"}}
	if got := DefaultFor(listed, "claude", "standard"); got != "anthropic/claude-sonnet-5-5" {
		t.Errorf("listed default: got %q", got)
	}
	// The top default is not in this catalog: an omp without it would run a near
	// match, so the caller falls back to PickSelector instead.
	if got := DefaultFor(listed, "anthropic", "top"); got != "" {
		t.Errorf("unlisted default: got %q, want \"\"", got)
	}
	if got := DefaultFor(listed, "auto", "standard"); got != "" {
		t.Errorf("auto has no default: got %q", got)
	}
	// The engine declares bankr per run, so the profile catalog never lists it.
	if got := DefaultFor(listed, "bankr", "small"); got != "bankr/claude-haiku-5.5" {
		t.Errorf("bankr default: got %q", got)
	}
}

// noCatalog makes `omp models` fail without a host omp: a broken override and
// a binary that does not exist.
func noCatalog(t *testing.T) *config.File {
	t.Helper()
	t.Setenv(omp.PathEnv, "/nonexistent/diel-omp-auth-test")
	cfg := &config.File{}
	cfg.OMP.Binary = "/nonexistent/diel-omp-auth-test"
	return cfg
}

// TestResolveRunModelDefaults: an unset tier runs on the provider's default,
// scorer keeps its own default, and a pin's provider is the one it names.
func TestResolveRunModelDefaults(t *testing.T) {
	cfg := noCatalog(t)
	cfg.OMP.Provider = "anthropic"
	for tier, want := range map[string]string{
		"":         config.DefaultModel("anthropic", "standard"),
		"standard": config.DefaultModel("anthropic", "standard"),
		"top":      config.DefaultModel("anthropic", "top"),
		"small":    config.DefaultModel("anthropic", "small"),
		"scorer":   config.DefaultModel("anthropic", "scorer"),
	} {
		p, sel, err := ResolveRunModel(cfg, tier)
		if err != nil {
			t.Fatal(err)
		}
		if p != "anthropic" || sel != want {
			t.Errorf("tier %q -> (%q, %q), want (anthropic, %q)", tier, p, sel, want)
		}
	}

	// A small pin covers an unset scorer, as before.
	cfg.Models.Small = "anthropic/claude-haiku-4-5-20251001"
	if _, sel, _ := ResolveRunModel(cfg, "scorer"); sel != cfg.Models.Small {
		t.Errorf("scorer with a small pin -> %q, want the pin", sel)
	}

	// auto with nothing signed in names no provider, so there is no default.
	clearProviderEnv(t)
	auto := noCatalog(t)
	auto.OMP.Provider = "auto"
	if _, sel, _ := ResolveRunModel(auto, "standard"); sel != "" {
		t.Errorf("auto standard -> %q, want \"\" (omp picks)", sel)
	}

	// A pinned id records the provider it names, not the configured auto.
	auto.Models.Standard = "openrouter/anthropic/claude-sonnet-5.5"
	if p, sel, _ := ResolveRunModel(auto, "standard"); p != "openrouter" || sel != auto.Models.Standard {
		t.Errorf("pinned openrouter id -> (%q, %q), want (openrouter, the pin)", p, sel)
	}
}

// clearProviderEnv blanks every provider key and durable token, so a test sees
// no env login whatever the host exports.
func clearProviderEnv(t *testing.T) {
	t.Helper()
	for _, id := range omp.ProviderIDs() {
		for _, k := range omp.ProviderEnvKeys(id) {
			t.Setenv(k, "")
		}
	}
	for _, id := range []string{"openai", "google", "minimax"} {
		for _, k := range omp.SelectorEnvKeys(id) {
			t.Setenv(k, "")
		}
	}
	for _, id := range KnownProviders() {
		if k := DurableTokenEnv(id); k != "" {
			t.Setenv(k, "")
		}
	}
}

// TestSelectorKeyOnlyInstanceCanRun: an instance whose only key is
// OPENAI_API_KEY, GEMINI_API_KEY or MINIMAX_API_KEY, with a model pinned as
// that vendor's openai/..., google/... or minimax/..., passes the pre-run
// credential check (HasAuth) and the per-provider one (HasLogin), while auto
// still picks no login from that key alone.
func TestSelectorKeyOnlyInstanceCanRun(t *testing.T) {
	for _, c := range []struct{ key, pin string }{
		{"OPENAI_API_KEY", "openai/gpt-5.5"},
		{"GEMINI_API_KEY", "google/gemini-3-pro"},
		{"MINIMAX_API_KEY", "minimax/MiniMax-M3"},
	} {
		t.Run(c.key, func(t *testing.T) {
			clearProviderEnv(t)
			t.Setenv(c.key, "k-test")
			cfg := noCatalog(t)
			cfg.OMP.Provider = "auto"
			cfg.Models.Standard = c.pin
			if !HasAuth(cfg) {
				t.Fatalf("HasAuth with only %s = false, want true (a pinned %s runs on it)", c.key, c.pin)
			}
			p, _, _ := ResolveRunModel(cfg, "standard")
			if !HasLogin(cfg, p) {
				t.Fatalf("HasLogin(%q) with only %s = false", p, c.key)
			}
			if got := autoEnvProvider(os.Getenv); got == "openai-codex" || got == "google-gemini-cli" || got == "minimax-code" {
				t.Fatalf("auto picked %q from %s alone", got, c.key)
			}
		})
	}
}

// TestResolveRunModelAutoEnvKey: auto with only an OpenRouter key runs the
// openrouter tier defaults (docs/models.md, doctor), not omp's own pick.
func TestResolveRunModelAutoEnvKey(t *testing.T) {
	clearProviderEnv(t)
	t.Setenv("OPENROUTER_API_KEY", "sk-or-test")
	cfg := noCatalog(t)
	cfg.OMP.Provider = "auto"
	for _, tier := range []string{"small", "standard", "top"} {
		p, sel, _ := ResolveRunModel(cfg, tier)
		if want := config.DefaultModel("openrouter", tier); p != "openrouter" || sel != want {
			t.Errorf("auto %s with OPENROUTER_API_KEY -> (%q, %q), want (openrouter, %q)", tier, p, sel, want)
		}
	}
	if got := autoEnvProvider(func(k string) string {
		if k == "OPENROUTER_API_KEY" || k == "ANTHROPIC_API_KEY" {
			return "x"
		}
		return ""
	}); got != "anthropic" {
		t.Errorf("auto with anthropic and openrouter keys -> %q, want anthropic (preferred order)", got)
	}
}

// TestAutoEnvIgnoresKeysTheLoginDoesNotRead: OPENAI_API_KEY is not a ChatGPT
// (openai-codex) login and CURSOR_API_KEY is not a cursor one (omp v18.8.3
// reads neither for those), so with an OpenRouter key also set auto runs
// OpenRouter, and with them alone nothing is signed in.
func TestAutoEnvIgnoresKeysTheLoginDoesNotRead(t *testing.T) {
	env := map[string]string{"OPENAI_API_KEY": "sk-x", "CURSOR_API_KEY": "c", "KIMI_API_KEY": "k"}
	get := func(k string) string { return env[k] }
	if got := autoEnvProvider(get); got == "openai-codex" || got == "cursor" || got == "kimi-code" {
		t.Fatalf("auto picked %q from a key its omp login does not read", got)
	}
	env["OPENROUTER_API_KEY"] = "sk-or"
	delete(env, "KIMI_API_KEY")
	if got := autoEnvProvider(get); got != "openrouter" {
		t.Fatalf("auto with OPENAI_API_KEY and OPENROUTER_API_KEY -> %q, want openrouter", got)
	}
}
