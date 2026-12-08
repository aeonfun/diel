// Package usage defines the token and cost accounting shared between the omp
// invocation layer (which produces it by parsing omp output) and the ledger
// (which persists it in run records). It is a leaf package so both callers can
// depend on it without an import cycle.
package usage

import (
	"fmt"
	"strings"
)

// Usage is the resource accounting for a single model invocation. The JSON tags
// are the on-disk ledger wire format and must stay stable: ledger records are
// persisted to disk and re-read across runs. The omp layer produces this value
// but never marshals it, so it carries no additional wire constraint.
type Usage struct {
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	CacheRead    int     `json:"cache_read_input_tokens"`
	CacheCreate  int     `json:"cache_creation_input_tokens"`
	CostUSD      float64 `json:"cost_usd,omitempty"`
	Unknown      bool    `json:"unknown,omitempty"`
	// Estimated marks CostUSD as Aeon Next's own estimate (priced from token
	// counts or a fixed per-run charge) rather than a cost omp reported.
	Estimated bool `json:"cost_estimated,omitempty"`
	// PricedAs names the rate an estimate used: a pricing table key, or
	// "unknown-model" / "fallback-run" for the conservative charges. A sum of
	// several invocations lists each distinct rate, comma-separated.
	PricedAs string `json:"priced_as,omitempty"`
}

// Prompt is every input token the model read: fresh input plus cache reads
// and writes.
func (u Usage) Prompt() int {
	return u.InputTokens + u.CacheRead + u.CacheCreate
}

// CacheHitPct is the share of prompt tokens served from the prompt cache, and
// false when no prompt tokens were recorded.
func (u Usage) CacheHitPct() (float64, bool) {
	p := u.Prompt()
	if p == 0 {
		return 0, false
	}
	return float64(u.CacheRead) * 100 / float64(p), true
}

// Sum totals several invocations into one: tokens and cost add, the total is
// estimated when any part was, unknown only when every part was, and PricedAs
// lists each distinct rate once. No parts is unknown usage.
func Sum(parts []Usage) Usage {
	out := Usage{Unknown: true}
	var priced []string
	for _, p := range parts {
		out.InputTokens += p.InputTokens
		out.OutputTokens += p.OutputTokens
		out.CacheRead += p.CacheRead
		out.CacheCreate += p.CacheCreate
		out.CostUSD += p.CostUSD
		out.Unknown = out.Unknown && p.Unknown
		out.Estimated = out.Estimated || p.Estimated
		for _, k := range strings.Split(p.PricedAs, ",") {
			if k != "" && !contains(priced, k) {
				priced = append(priced, k)
			}
		}
	}
	out.PricedAs = strings.Join(priced, ",")
	return out
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// Turn is one model turn of a run: what it read and wrote, what it cost, and
// the tools it called. The runner keeps a run's turns in the gitignored
// .aeon/<run-id>/turns.json so `aeon trace --report` can show how the
// context grew turn by turn. Attempt is the run's cascade attempt (1-based) the
// turn belongs to. Model and Provider are what omp says answered the turn;
// TTFTMs is its time to first token and DurationMs its generation time, both in
// milliseconds and 0 when omp did not report them.
type Turn struct {
	Attempt     int      `json:"attempt,omitempty"`
	N           int      `json:"n"`
	Model       string   `json:"model,omitempty"`
	Provider    string   `json:"provider,omitempty"`
	TTFTMs      int      `json:"ttft_ms,omitempty"`
	DurationMs  int      `json:"duration_ms,omitempty"`
	In          int      `json:"in"`
	Out         int      `json:"out"`
	CacheRead   int      `json:"cache_read,omitempty"`
	CacheCreate int      `json:"cache_write,omitempty"`
	CostUSD     float64  `json:"cost_usd,omitempty"`
	Estimated   bool     `json:"cost_estimated,omitempty"`
	Tools       []string `json:"tools,omitempty"`
}

// Usage returns the turn's token counts and cost as a Usage.
func (t Turn) Usage() Usage {
	return Usage{InputTokens: t.In, OutputTokens: t.Out, CacheRead: t.CacheRead, CacheCreate: t.CacheCreate, CostUSD: t.CostUSD, Estimated: t.Estimated}
}

// FormatTokens renders a token count compactly: 950, 12.3k or 1.2M.
func FormatTokens(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	}
	return fmt.Sprintf("%d", n)
}
