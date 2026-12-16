package omp

import (
	"strings"
	"testing"
)

// The shape omp v18.6.3 emitted when asked for anthropic/claude-haiku-5-5:
// Parse reports the near match it really ran.
const swapStream = `{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-4-5","api":"anthropic-messages","content":[{"type":"text","text":"ok"}]}}
`

func TestModelSwapFromStream(t *testing.T) {
	t.Parallel()
	res, _ := Parse([]byte(swapStream))
	if s := ModelSwap("anthropic/claude-haiku-5-5", res.ActualModel); s == "" {
		t.Fatalf("no swap seen for ActualModel %q", res.ActualModel)
	}
}

func TestModelSwap(t *testing.T) {
	t.Parallel()
	if s := ModelSwap("anthropic/claude-haiku-5-5", "anthropic/claude-haiku-4-5"); !strings.Contains(s, "omp ran anthropic/claude-haiku-4-5 for --model anthropic/claude-haiku-5-5") {
		t.Fatalf("swap not described: %q", s)
	}
	for _, c := range [][2]string{
		{"anthropic/claude-sonnet-5-5", "anthropic/claude-sonnet-5-5"},
		{"Anthropic/claude-sonnet-5-5", "anthropic/claude-sonnet-5-5"},
		{"", "anthropic/claude-sonnet-5-5"},         // omp picked; nothing was asked
		{"standard", "anthropic/claude-sonnet-5-5"}, // a tier word is not a pin
		{"anthropic/claude-sonnet-5-5", ""},         // stream named no model
	} {
		if s := ModelSwap(c[0], c[1]); s != "" {
			t.Errorf("ModelSwap(%q, %q) = %q, want none", c[0], c[1], s)
		}
	}
}
