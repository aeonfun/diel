package config

import "strings"

// TierModels is one provider's default model per capability tier. Every value
// is a provider-qualified omp selector ("provider/model"), so it is passed to
// omp verbatim and never fuzzy-matched.
type TierModels struct {
	Top      string
	Standard string
	Small    string
	Scorer   string
}

// DefaultModels is the single source of truth for the model a tier runs on when
// [models] leaves it unset: the run's provider's current flagship (top), mid
// (standard) and fast (small, scorer) model. Keys are canonical omp provider
// ids. The scaffold, `diel init`, doctor, docs/models.md and the CI workflows'
// DIEL_LIVE_MODEL all follow it; TestWorkflowModelsMatchDefaults keeps the
// workflows from drifting.
//
// Checked 2026-10-07 against the pinned omp (v18.8.3) `omp models --json`
// catalog, cross-checked with models.dev and OpenRouter's /api/v1/models. Every
// id is in the pinned catalog (internal/config/testdata/omp-models.txt). An id
// the pinned omp does not list is a wrong model, not an error: v18.6.3 ran
// claude-haiku-4-5 when asked for claude-haiku-5-5, so the resolver only uses a
// default the catalog lists (auth.DefaultFor) and a run records the swap.
// The snapshot is omp's fetched catalog, not the one bundled into the binary:
// `omp models` fetches before it lists, while a print-mode run resolves --model
// against the cache, which on a fresh HOME is the bundled catalog. v18.8.3's
// bundled OpenRouter catalog lacks claude-haiku-5.5, so the engine refreshes
// the OpenRouter catalog before an OpenRouter run (omp.refreshCatalog) and live
// A25 runs the OpenRouter default from a fresh HOME.
// Do not pin an OpenAI id through openrouter: omp sends it to /v1/responses.
var DefaultModels = map[string]TierModels{
	"anthropic": {
		Top:      "anthropic/claude-opus-5-5",
		Standard: "anthropic/claude-sonnet-5-5",
		Small:    "anthropic/claude-haiku-5-5",
		Scorer:   "anthropic/claude-haiku-5-5",
	},
	"openai-codex": {
		Top:      "openai-codex/gpt-6-astra",
		Standard: "openai-codex/gpt-6.1-sol",
		Small:    "openai-codex/gpt-6-luna",
		Scorer:   "openai-codex/gpt-6-luna",
	},
	"cursor": {
		Top:      "cursor/claude-opus-5-5",
		Standard: "cursor/claude-sonnet-5-5",
		Small:    "cursor/composer-2.5-fast",
		Scorer:   "cursor/composer-2.5-fast",
	},
	"kimi-code": {
		Top:      "kimi-code/k3",
		Standard: "kimi-code/kimi-for-coding",
		Small:    "kimi-code/kimi-for-coding-highspeed",
		Scorer:   "kimi-code/kimi-for-coding-highspeed",
	},
	"zai": {
		Top:      "zai/glm-5.3",
		Standard: "zai/glm-5-turbo",
		Small:    "zai/glm-5.3-flash",
		Scorer:   "zai/glm-5.3-flash",
	},
	"xai-oauth": {
		Top:      "xai-oauth/grok-4.7",
		Standard: "xai-oauth/grok-4.6",
		Small:    "xai-oauth/grok-4.20-0309-non-reasoning",
		Scorer:   "xai-oauth/grok-4.20-0309-non-reasoning",
	},
	"openrouter": {
		Top:      "openrouter/anthropic/claude-opus-5.5",
		Standard: "openrouter/anthropic/claude-sonnet-5.5",
		Small:    "openrouter/anthropic/claude-haiku-5.5",
		Scorer:   "openrouter/anthropic/claude-haiku-5.5",
	},
	"bankr": {
		Top:      "bankr/claude-opus-5.5",
		Standard: "bankr/claude-sonnet-5.5",
		Small:    "bankr/claude-haiku-5.5",
		Scorer:   "bankr/claude-haiku-5.5",
	},
	"github-copilot": {
		Top:      "github-copilot/claude-opus-5.5",
		Standard: "github-copilot/claude-sonnet-5.5",
		Small:    "github-copilot/claude-haiku-4.5",
		Scorer:   "github-copilot/claude-haiku-4.5",
	},
	"moonshot": {
		Top:      "moonshot/kimi-k3",
		Standard: "moonshot/kimi-k2.7-code",
		Small:    "moonshot/kimi-k2.7-code-highspeed",
		Scorer:   "moonshot/kimi-k2.7-code-highspeed",
	},
	"deepseek": {
		Top:      "deepseek/deepseek-v4-pro",
		Standard: "deepseek/deepseek-v4-pro",
		Small:    "deepseek/deepseek-v4-flash",
		Scorer:   "deepseek/deepseek-v4-flash",
	},
}

// DefaultModel returns provider's default selector for tier, or "" when the
// provider has no entry (auto, or one the table does not cover) or the tier is
// not a capability tier. provider must be a canonical omp id. The tier aliases
// omp accepts (smol, slow) and the baseline words ("", auto) map onto the four
// tiers.
func DefaultModel(provider, tier string) string {
	d, ok := DefaultModels[strings.ToLower(strings.TrimSpace(provider))]
	if !ok {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case "", "auto", "standard":
		return d.Standard
	case "small", "smol":
		return d.Small
	case "top", "slow":
		return d.Top
	case "scorer":
		return d.Scorer
	}
	return ""
}
