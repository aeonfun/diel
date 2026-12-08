// Package pricing estimates the dollar cost of a model invocation from its token
// counts when the engine did not report a cost of its own. It is the fallback
// behind the scheduler's daily spend cap: omp only emits a cost for some
// providers, so without this the cap would read $0 and never fire.
//
// Rates are USD per million tokens and are necessarily approximate: provider
// prices change, so they are a conservative estimate, not billing truth.
// Apply is what the runner records, and it errs high for anything it cannot
// price exactly (an unknown model, or a run whose usage omp never reported), so
// the spend cap still sees the run. Rates
// below are the providers' public list prices as of 2026-10-07, taken from
// models.dev and cross-checked against OpenRouter's /api/v1/models (where the
// two differ, the higher rate is kept). Long-context surcharge tiers (above
// 100k-272k prompt tokens on some models) are not modeled. Keep them current.
package pricing

import (
	"strings"

	"github.com/aeonfun/aeon-next/internal/usage"
)

// rate is USD per one million tokens for each token class.
type rate struct {
	input      float64
	output     float64
	cacheRead  float64
	cacheWrite float64
}

// table maps a model-name substring to its rate. Model names and keys are
// compared with "." folded to "-", so "claude-opus-5.5" and "claude-opus-5-5"
// are one model. The longest matching key wins, so "claude-opus-5-5" is checked
// before the family-wide "claude-opus", and "gpt-5-4-mini" before "gpt-5-4"; the
// family keys ("claude-opus", "gpt-", "gemini", ...) price an unlisted member of
// a known family at that family's most expensive common tier. Order matters only
// to break a tie between two keys of the same length (the first one wins).
// Providers with no cache-write charge list their input rate, which errs high.
var table = []struct {
	match string
	rate  rate
}{
	// Anthropic. Cache writes are the 1-hour tier (2x input): omp writes
	// Anthropic prompt cache with a 1h TTL. The bare family names come before
	// "claude" so a name that matches both at equal length ("claude-3-sonnet")
	// prices as its family.
	{"claude-fable-5-1", rate{input: 10, output: 50, cacheRead: 0.25, cacheWrite: 20}},
	{"claude-opus-5-5", rate{input: 4, output: 20, cacheRead: 0.20, cacheWrite: 8}},
	{"claude-opus-4-1", rate{input: 15, output: 75, cacheRead: 1.5, cacheWrite: 30}},
	{"claude-sonnet-5-5", rate{input: 2, output: 10, cacheRead: 0.20, cacheWrite: 4}},
	{"claude-sonnet-5", rate{input: 2, output: 10, cacheRead: 0.20, cacheWrite: 4}},
	{"claude-haiku-5-5", rate{input: 0.10, output: 0.50, cacheRead: 0.01, cacheWrite: 0.2}},
	{"claude-fable", rate{input: 10, output: 50, cacheRead: 1, cacheWrite: 20}},
	{"claude-opus", rate{input: 5, output: 25, cacheRead: 0.50, cacheWrite: 10}},
	{"claude-sonnet", rate{input: 3, output: 15, cacheRead: 0.30, cacheWrite: 6}},
	{"claude-haiku", rate{input: 1, output: 5, cacheRead: 0.10, cacheWrite: 2}},
	{"fable", rate{input: 10, output: 50, cacheRead: 1, cacheWrite: 20}},
	{"opus", rate{input: 5, output: 25, cacheRead: 0.50, cacheWrite: 10}},
	{"sonnet", rate{input: 3, output: 15, cacheRead: 0.30, cacheWrite: 6}},
	{"haiku", rate{input: 1, output: 5, cacheRead: 0.10, cacheWrite: 2}},
	{"claude", rate{input: 10, output: 50, cacheRead: 1, cacheWrite: 20}},
	// OpenAI (ChatGPT / Codex subscription models).
	{"gpt-6-astra", rate{input: 10, output: 50, cacheRead: 1, cacheWrite: 12.5}},
	{"gpt-6-1-sol", rate{input: 2, output: 10, cacheRead: 0.10, cacheWrite: 2.5}},
	{"gpt-6-sol", rate{input: 2, output: 10, cacheRead: 0.20, cacheWrite: 2.5}},
	{"gpt-6-luna", rate{input: 0.10, output: 0.50, cacheRead: 0.01, cacheWrite: 0.125}},
	{"gpt-5-6-luna", rate{input: 0.20, output: 1.20, cacheRead: 0.02, cacheWrite: 0.20}},
	{"gpt-5-6-terra", rate{input: 2, output: 12, cacheRead: 0.20, cacheWrite: 2}},
	{"gpt-5-6", rate{input: 4, output: 20, cacheRead: 0.40, cacheWrite: 4}},
	{"gpt-5-5-pro", rate{input: 30, output: 180, cacheRead: 30, cacheWrite: 30}},
	{"gpt-5-5", rate{input: 5, output: 30, cacheRead: 0.50, cacheWrite: 5}},
	{"gpt-5-4-pro", rate{input: 30, output: 180, cacheRead: 30, cacheWrite: 30}},
	{"gpt-5-4-mini", rate{input: 0.75, output: 4.5, cacheRead: 0.075, cacheWrite: 0.75}},
	{"gpt-5-4", rate{input: 2.5, output: 15, cacheRead: 0.25, cacheWrite: 2.5}},
	{"gpt-5-3-codex", rate{input: 1.75, output: 14, cacheRead: 0.175, cacheWrite: 1.75}},
	{"gpt-5-2", rate{input: 1.75, output: 14, cacheRead: 0.175, cacheWrite: 1.75}},
	{"gpt-5-1", rate{input: 1.25, output: 10, cacheRead: 0.125, cacheWrite: 1.25}},
	{"gpt-5-mini", rate{input: 0.25, output: 2, cacheRead: 0.025, cacheWrite: 0.25}},
	{"gpt-5", rate{input: 1.25, output: 10, cacheRead: 0.125, cacheWrite: 1.25}},
	{"codex", rate{input: 1.75, output: 14, cacheRead: 0.175, cacheWrite: 1.75}},
	{"gpt-", rate{input: 5, output: 30, cacheRead: 0.50, cacheWrite: 5}},
	// Z.ai GLM.
	{"glm-5-3-flashx", rate{input: 0.37, output: 1.25, cacheRead: 0.09, cacheWrite: 0.37}},
	{"glm-5-3-flash", rate{input: 0.15, output: 0.50, cacheRead: 0.03, cacheWrite: 0.15}},
	{"glm-5-3", rate{input: 1.4, output: 4.4, cacheRead: 0.26, cacheWrite: 1.4}},
	{"glm-5", rate{input: 1.4, output: 4.4, cacheRead: 0.26, cacheWrite: 1.4}},
	{"glm-4", rate{input: 0.60, output: 2.2, cacheRead: 0.11, cacheWrite: 0.60}},
	{"glm", rate{input: 1.4, output: 4.4, cacheRead: 0.26, cacheWrite: 1.4}},
	// Moonshot Kimi.
	{"kimi-k3", rate{input: 3, output: 15, cacheRead: 0.43, cacheWrite: 3}},
	{"kimi-k2", rate{input: 0.95, output: 4, cacheRead: 0.19, cacheWrite: 0.95}},
	{"kimi", rate{input: 3, output: 15, cacheRead: 0.43, cacheWrite: 3}},
	// xAI Grok.
	{"grok-4-3", rate{input: 1.25, output: 2.5, cacheRead: 0.20, cacheWrite: 1.25}},
	{"grok-build", rate{input: 1, output: 2, cacheRead: 0.20, cacheWrite: 1}},
	{"grok", rate{input: 2, output: 6, cacheRead: 0.50, cacheWrite: 2}},
	// Google Gemini.
	{"gemini-2-5-flash", rate{input: 0.30, output: 2.5, cacheRead: 0.03, cacheWrite: 0.30}},
	{"gemini-2-5-pro", rate{input: 1.25, output: 10, cacheRead: 0.125, cacheWrite: 1.25}},
	{"gemini-3-5-flash", rate{input: 1.5, output: 9, cacheRead: 0.15, cacheWrite: 1.5}},
	{"gemini-3-8-flash", rate{input: 0.75, output: 3.75, cacheRead: 0.075, cacheWrite: 0.75}},
	{"gemini-flash", rate{input: 0.75, output: 3.75, cacheRead: 0.075, cacheWrite: 0.75}},
	{"gemini-3-1-pro", rate{input: 2, output: 12, cacheRead: 0.20, cacheWrite: 2}},
	{"gemini", rate{input: 2, output: 12, cacheRead: 0.20, cacheWrite: 2}},
}

// unknownRate prices tokens from a model the table does not know at all. It is
// the old Opus list price (1h cache writes), above every mainstream model's rate except the
// "pro" reasoning tiers, so an unlisted model never reads cheaper than it
// likely is without one stray selector tripping the daily cap on its own.
var unknownRate = rate{input: 15, output: 75, cacheRead: 1.5, cacheWrite: 30}

// PricedAs labels for the two conservative charges. A table-priced estimate is
// labeled with its table key.
const (
	UnknownModel = "unknown-model"
	FallbackRun  = "fallback-run"
)

// FallbackRunUSD is the charge for a run whose usage omp did not report at all:
// no cost and no token counts. It is deliberately high for a single run so a
// provider that hides usage still trips daily_cost_cap_usd instead of running
// for free.
const FallbackRunUSD = 1.00

// Apply returns u with the cost to record for one run filled in, marked
// Estimated when that figure is Aeon Next's estimate rather than a cost omp
// reported, and PricedAs naming the rate used (empty for a cost omp reported or
// a run that spent nothing). A reported cost is authoritative and kept as is.
// Otherwise token counts are priced at the model's rate, or, for a model with
// no rate, at unknownRate so an unlisted model never reads cheaper than it
// likely is. A run whose usage is unknown (omp reported neither cost nor
// tokens) is charged FallbackRunUSD. A run with known usage and no tokens
// (nothing was spent) costs 0.
func Apply(model string, u usage.Usage) usage.Usage {
	u.Estimated = false
	u.PricedAs = ""
	if u.CostUSD > 0 {
		return u
	}
	u.CostUSD = 0
	switch {
	case u.InputTokens+u.OutputTokens+u.CacheRead+u.CacheCreate > 0:
		r, key, ok := rateFor(model)
		if !ok {
			r, key = unknownRate, UnknownModel
		}
		u.CostUSD, u.Estimated, u.PricedAs = price(r, u), true, key
	case u.Unknown:
		u.CostUSD, u.Estimated, u.PricedAs = FallbackRunUSD, true, FallbackRun
	}
	return u
}

func price(r rate, u usage.Usage) float64 {
	perMil := func(tokens int, ratePerMil float64) float64 {
		return float64(tokens) * ratePerMil / 1_000_000
	}
	return perMil(u.InputTokens, r.input) +
		perMil(u.OutputTokens, r.output) +
		perMil(u.CacheRead, r.cacheRead) +
		perMil(u.CacheCreate, r.cacheWrite)
}

// rateFor returns the rate for model and the table key it matched: the longest
// key contained in the normalized name.
func rateFor(model string) (rate, string, bool) {
	m := normalize(model)
	if m == "" {
		return rate{}, "", false
	}
	best := -1
	for i, e := range table {
		if strings.Contains(m, e.match) && (best < 0 || len(e.match) > len(table[best].match)) {
			best = i
		}
	}
	if best < 0 {
		return rate{}, "", false
	}
	return table[best].rate, table[best].match, true
}

// normalize lower-cases a model name and folds "." to "-", the form the table
// keys are written in.
func normalize(model string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(model)), ".", "-")
}
