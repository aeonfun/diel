package runner

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// TestScorerModelNeverATierWord: the scorer used to fall back to the run's
// requested model, a bare tier word omp reads as a model id. It now follows
// [models].scorer, [models].small, the scorer default of the provider the run
// ended on, the model the run used, and finally "" (omp picks).
func TestScorerModelNeverATierWord(t *testing.T) {
	// The bare-pin branch asks the catalog; keep it off any host omp.
	t.Setenv(omp.PathEnv, "/nonexistent/aeon-omp-scorer-test")
	cases := []struct {
		name     string
		scorer   string
		small    string
		provider string
		actual   string
		want     string
	}{
		{name: "scorer pin", scorer: "anthropic/claude-haiku-4-5", small: "anthropic/claude-sonnet-5-5", provider: "openai-codex", want: "anthropic/claude-haiku-4-5"},
		{name: "small pin covers scorer", small: "zai/glm-5.3-flash", provider: "anthropic", want: "zai/glm-5.3-flash"},
		{name: "small pin equal to the run model is not a self-judge", small: "openrouter/google/gemini-3.7-flash", provider: "openrouter", actual: "openrouter/google/gemini-3.7-flash", want: config.DefaultModel("openrouter", "scorer")},
		{name: "scorer pin equal to the run model is kept", scorer: "openrouter/google/gemini-3.7-flash", provider: "openrouter", actual: "openrouter/google/gemini-3.7-flash", want: "openrouter/google/gemini-3.7-flash"},
		{name: "self-judge kept when the default is the run model", small: "anthropic/claude-haiku-5-5", provider: "anthropic", actual: "anthropic/claude-haiku-5-5", want: "anthropic/claude-haiku-5-5"},
		{name: "cascaded provider default", provider: "openai-codex", actual: "openai-codex/gpt-6.1-sol", want: config.DefaultModel("openai-codex", "scorer")},
		{name: "provider from the actual model", actual: "cursor/claude-sonnet-5-5", want: config.DefaultModel("cursor", "scorer")},
		{name: "uncovered provider uses the actual model", provider: "mistral", actual: "mistral/mistral-medium-latest", want: "mistral/mistral-medium-latest"},
		{name: "tier word actual model is dropped", actual: "standard", want: ""},
		{name: "nothing known", want: ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := &config.File{}
			cfg.OMP.Binary = "/nonexistent/aeon-omp-scorer-test"
			cfg.Models.Scorer, cfg.Models.Small = c.scorer, c.small
			rec := &ledger.Record{Provider: c.provider, ActualModel: c.actual, RequestedModel: "standard"}
			got := scorerModel(cfg, rec)
			if got != c.want {
				t.Fatalf("scorerModel = %q, want %q", got, c.want)
			}
			if auth.IsTierKeyword(got) && got != "" {
				t.Fatalf("scorer model is a bare tier word %q", got)
			}
		})
	}
}

// TestFallbackSelectorUsesItsOwnDefault: a cascade fallback runs the tier on
// its own provider's default, not a fuzzy pick and not the failed provider's
// pin; a pin that names the fallback provider is kept.
func TestFallbackSelectorUsesItsOwnDefault(t *testing.T) {
	t.Parallel()
	models := []auth.Model{
		{Provider: "openai-codex", ID: "gpt-6-astra", Selector: "openai-codex/gpt-6-astra"},
		{Provider: "openai-codex", ID: "gpt-6-luna", Selector: "openai-codex/gpt-6-luna"},
		{Provider: "openai-codex", ID: "gpt-6.1-sol", Selector: "openai-codex/gpt-6.1-sol"},
		{Provider: "cursor", ID: "composer-2.5", Selector: "cursor/composer-2.5"},
	}
	cfg := &config.File{}
	cfg.Models.Standard = "anthropic/claude-sonnet-5-5"
	cfg.Models.Small = "openai-codex/gpt-6-astra"
	for _, c := range []struct{ provider, tier, want string }{
		{"openai-codex", "standard", "openai-codex/gpt-6.1-sol"},
		{"openai-codex", "", "openai-codex/gpt-6.1-sol"},
		{"openai-codex", "top", "openai-codex/gpt-6-astra"},
		// The small pin names this provider, so it wins over the default.
		{"openai-codex", "small", "openai-codex/gpt-6-astra"},
		// cursor's default is not in this catalog: fall back to the fuzzy pick.
		{"cursor", "standard", "cursor/composer-2.5"},
		// A concrete id still needs an exact catalog match.
		{"openai-codex", "claude-sonnet-5-5", ""},
	} {
		if got := fallbackSelector(cfg, models, c.provider, c.tier); got != c.want {
			t.Errorf("fallbackSelector(%s, %q) = %q, want %q", c.provider, c.tier, got, c.want)
		}
	}
}

// TestPinnedModelRecordsItsProvider: with [omp] provider = "auto", a pinned
// "provider/model" id used to leave rec.Provider unset, so a rate limit paused
// nothing and the cascade could retry the same provider. The run now records
// the provider the pin names.
func TestPinnedModelRecordsItsProvider(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-pinned-provider-test")
	t.Setenv(omp.PathEnv, "/nonexistent/aeon-omp-downgrade-test")
	root := t.TempDir()
	writeDowngradeInstanceFor(t, root, "auto", "anthropic/claude-sonnet-5-5", false)
	rec, got, err := runDowngrade(t, root)
	if err != nil {
		t.Fatal(err)
	}
	if rec.lastModel != "anthropic/claude-sonnet-5-5" {
		t.Fatalf("model = %q, want the pin verbatim", rec.lastModel)
	}
	if got.Provider != "anthropic" {
		t.Fatalf("provider = %q, want anthropic (from the pin)", got.Provider)
	}
}

// swapOMP answers like omp v18.6.3 asked for a model it does not list: the run
// succeeds, but the stream names the near match it really used.
type swapOMP struct{ recordingOMP }

func (s *swapOMP) Run(ctx context.Context, req omp.Request) (omp.Result, error) {
	res, err := s.recordingOMP.Run(ctx, req)
	res.ActualModel = "anthropic/claude-haiku-4-5"
	return res, err
}

// TestSilentModelSwapIsRecorded: a pinned model omp quietly replaced is put on
// the run record (ModelSwap) and ActualModel names the model that really ran.
func TestSilentModelSwapIsRecorded(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-model-swap-test")
	t.Setenv(omp.PathEnv, "/nonexistent/aeon-omp-downgrade-test")
	root := t.TempDir()
	writeDowngradeInstanceFor(t, root, "anthropic", "anthropic/claude-haiku-5-5", false)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	inv := &swapOMP{}
	got, err := Run(context.Background(), cfg,
		Options{Skill: "dg", NoGit: true, NoScore: true, NoNotify: true},
		Deps{OMP: inv, Git: noopGit{}, Notify: skipNotify{},
			Now: func() time.Time { return time.Date(2026, 10, 7, 8, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	if inv.lastModel != "anthropic/claude-haiku-5-5" {
		t.Fatalf("omp was asked for %q, want the pin", inv.lastModel)
	}
	if got.ActualModel != "anthropic/claude-haiku-4-5" {
		t.Fatalf("ActualModel = %q, want the model omp really ran", got.ActualModel)
	}
	if !strings.Contains(got.ModelSwap, "omp ran anthropic/claude-haiku-4-5 for --model anthropic/claude-haiku-5-5") {
		t.Fatalf("ModelSwap = %q", got.ModelSwap)
	}
}

type catalogNoteOMP struct{ recordingOMP }

func (s *catalogNoteOMP) Run(ctx context.Context, req omp.Request) (omp.Result, error) {
	res, err := s.recordingOMP.Run(ctx, req)
	res.CatalogRefresh = "openrouter catalog refresh failed: timed out after 20s"
	return res, err
}

// TestCatalogRefreshFailureIsRecorded: a failed OpenRouter catalog refresh does
// not stop the run but lands on the attempt, so a 404 on a new model id that
// follows is explained in the record.
func TestCatalogRefreshFailureIsRecorded(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-catalog-note-test")
	t.Setenv(omp.PathEnv, "/nonexistent/aeon-omp-catalog-test")
	root := t.TempDir()
	writeDowngradeInstanceFor(t, root, "anthropic", "anthropic/claude-haiku-5-5", false)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Run(context.Background(), cfg,
		Options{Skill: "dg", NoGit: true, NoScore: true, NoNotify: true},
		Deps{OMP: &catalogNoteOMP{}, Git: noopGit{}, Notify: skipNotify{},
			Now: func() time.Time { return time.Date(2026, 10, 8, 8, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != ledger.StatusCompleted || len(got.AttemptLog) != 1 {
		t.Fatalf("status %q attempts %+v, want one completed attempt", got.Status, got.AttemptLog)
	}
	if !strings.Contains(got.AttemptLog[0].CatalogRefresh, "timed out") {
		t.Fatalf("attempt CatalogRefresh = %q", got.AttemptLog[0].CatalogRefresh)
	}
}
