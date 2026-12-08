package pricing

import (
	"math"
	"testing"

	"github.com/aeonfun/aeon-next/internal/usage"
)

func approx(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// rated prices u at model's own rate, 0 for a model with no rate.
func rated(model string, u usage.Usage) float64 {
	r, _, ok := rateFor(model)
	if !ok {
		return 0
	}
	return price(r, u)
}

// known reports whether model has a rate of its own.
func known(model string) bool {
	_, _, ok := rateFor(model)
	return ok
}

// TestCostUSDKnownModels: token counts price against the per-model rate table,
// summing input, output, and both cache classes.
func TestCostUSDKnownModels(t *testing.T) {
	// 1M input + 1M output on sonnet 5 = $2 + $10 = $12.
	u := usage.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000}
	if got := rated("anthropic/claude-sonnet-5", u); !approx(got, 12) {
		t.Fatalf("sonnet cost = %v, want 12", got)
	}
	// Cache tokens are priced at their own rates: 1M cache-read + 1M cache-write
	// (omp's 1h tier, 2x input) on sonnet 5 = $0.20 + $4 = $4.20.
	uc := usage.Usage{CacheRead: 1_000_000, CacheCreate: 1_000_000}
	if got := rated("claude-sonnet-5", uc); !approx(got, 4.2) {
		t.Fatalf("sonnet cache cost = %v, want 4.2", got)
	}
	// A real omp turn on claude-haiku-4-5 (1h cache write) reported $0.0253594;
	// the estimate from its token counts matches it.
	real := usage.Usage{InputTokens: 10, OutputTokens: 447, CacheRead: 15404, CacheCreate: 10787}
	if got := rated("claude-haiku-4-5", real); math.Abs(got-0.0253594) > 1e-7 {
		t.Fatalf("haiku turn = %v, want omp's 0.0253594", got)
	}
	// A versioned haiku row beats the bare "haiku" fallback (longest match), in
	// both the Anthropic id and the OpenRouter slug form. 1M input + 1M output on
	// haiku 5.5 = $0.10 + $0.50 = $0.60; on haiku 4.5 = $1 + $5 = $6. Its cache:
	// 1M read + 1M write (1h tier) = $0.01 + $0.20 = $0.21.
	for _, m := range []string{"anthropic/claude-haiku-5-5", "openrouter/anthropic/claude-haiku-5.5"} {
		if got := rated(m, u); !approx(got, 0.60) {
			t.Fatalf("%s cost = %v, want 0.60", m, got)
		}
		if got := rated(m, uc); !approx(got, 0.21) {
			t.Fatalf("%s cache cost = %v, want 0.21", m, got)
		}
	}
	for _, m := range []string{"anthropic/claude-haiku-4-5", "claude-haiku-4-5-20251001", "openrouter/anthropic/claude-haiku-4.5"} {
		if got := rated(m, u); !approx(got, 6) {
			t.Fatalf("%s cost = %v, want 6", m, got)
		}
	}
	// Opus is priced higher than sonnet for the same usage.
	if rated("claude-opus-5", u) <= rated("claude-sonnet-5", u) {
		t.Fatal("opus should cost more than sonnet for equal usage")
	}
}

// TestLongestMatchWins: a specific model key beats its family key, whatever
// the table order, and a dotted selector prices as its dashed key.
func TestLongestMatchWins(t *testing.T) {
	u := usage.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000}
	cases := []struct {
		model string
		want  float64
		key   string
	}{
		{"claude-opus-5-5", 24, "claude-opus-5-5"},
		{"anthropic/claude-opus-5.5", 24, "claude-opus-5-5"},
		{"claude-opus-4-8", 30, "claude-opus"},
		{"claude-opus-4-1", 90, "claude-opus-4-1"},
		{"claude-haiku-5-5", 0.6, "claude-haiku-5-5"},
		{"anthropic/claude-haiku-4-5", 6, "claude-haiku"},
		{"claude-3-5-sonnet-latest", 18, "sonnet"},
		{"claude-mystery-9", 60, "claude"},
		{"claude-fable-5-1", 60, "claude-fable-5-1"},
		{"openai-codex/gpt-5.3-codex", 15.75, "gpt-5-3-codex"},
		{"openai-codex/gpt-5.4-mini", 5.25, "gpt-5-4-mini"},
		{"openai-codex/gpt-5.4", 17.5, "gpt-5-4"},
		{"zai/glm-5.3-flash", 0.65, "glm-5-3-flash"},
		{"kimi-code/kimi-k2.7-code", 4.95, "kimi-k2"},
		{"xai-oauth/grok-4.7", 8, "grok"},
		{"google-gemini-cli/gemini-3.1-pro-preview", 14, "gemini-3-1-pro"},
	}
	for _, c := range cases {
		got := Apply(c.model, u)
		if !approx(got.CostUSD, c.want) || got.PricedAs != c.key || !got.Estimated {
			t.Errorf("%s = $%v as %q (est %v), want $%v as %q", c.model, got.CostUSD, got.PricedAs, got.Estimated, c.want, c.key)
		}
	}
}

// TestCostUSDUnknownModelIsZero: an unrecognized model prices at 0 rather than a
// wrong guess, and rateFor reports it as unknown.
func TestCostUSDUnknownModelIsZero(t *testing.T) {
	u := usage.Usage{InputTokens: 5_000_000, OutputTokens: 5_000_000}
	if got := rated("some-unlisted-model", u); got != 0 {
		t.Fatalf("unknown model cost = %v, want 0", got)
	}
	if known("some-unlisted-model") {
		t.Fatal("unlisted model must be unknown")
	}
	if !known("anthropic/claude-haiku-4-5") {
		t.Fatal("haiku should be known")
	}
	if !known("anthropic/claude-haiku-5-5") || !known("openrouter/anthropic/claude-haiku-5.5") {
		t.Fatal("haiku 5.5 should be known in both id forms")
	}
	if got := rated("", u); got != 0 {
		t.Fatalf("empty model cost = %v, want 0", got)
	}
}

// TestEstimateFallbacks: a reported cost wins and is not an estimate; token
// counts on a known model price at its rate; an unlisted model prices at the
// conservative unknown rate; unknown usage is the fixed per-run charge; and a
// run with known zero usage costs nothing.
func TestEstimateFallbacks(t *testing.T) {
	u := usage.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000}
	if p := Apply("claude-sonnet-5", usage.Usage{InputTokens: 9, CostUSD: 0.5}); p.CostUSD != 0.5 || p.Estimated {
		t.Fatalf("reported cost = %v est=%v, want 0.5 not estimated", p.CostUSD, p.Estimated)
	}
	if p := Apply("claude-sonnet-5", u); !approx(p.CostUSD, 12) || !p.Estimated {
		t.Fatalf("sonnet estimate = %v est=%v, want 12 estimated", p.CostUSD, p.Estimated)
	}
	if p := Apply("some-unlisted-model", u); !approx(p.CostUSD, 90) || !p.Estimated || p.PricedAs != UnknownModel {
		t.Fatalf("unlisted model = %+v, want $90 estimated as %s", p, UnknownModel)
	}
	if p := Apply("", usage.Usage{Unknown: true}); p.CostUSD != FallbackRunUSD || !p.Estimated || p.PricedAs != FallbackRun {
		t.Fatalf("unknown usage = %+v, want the fixed fallback", p)
	}
	if p := Apply("claude-opus-5", usage.Usage{}); p.CostUSD != 0 || p.Estimated {
		t.Fatalf("zero known usage = %v est=%v, want 0", p.CostUSD, p.Estimated)
	}
}

// TestUnknownRateAboveMainstream: the conservative unknown-model price is never
// below a listed mainstream (non "pro") model's, so an unlisted model does not
// read cheaper than the models the cascade actually uses.
func TestUnknownRateAboveMainstream(t *testing.T) {
	for _, e := range table {
		if e.match == "gpt-5-5-pro" || e.match == "gpt-5-4-pro" {
			continue
		}
		if e.rate.input > unknownRate.input || e.rate.output > unknownRate.output {
			t.Errorf("%s (%v/%v) is priced above the unknown-model rate", e.match, e.rate.input, e.rate.output)
		}
	}
}
