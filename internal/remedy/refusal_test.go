package remedy

import (
	"strings"
	"testing"
)

// A refusal is not a provider fault: no pause, no credential to fix, and the
// way to move refused work to another provider is named.
func TestForRefusal(t *testing.T) {
	got := For(Failure{Class: "refusal", Provider: "anthropic"}, env(false, nil))
	for _, want := range []string{"anthropic refused the work under its usage policy", "anthropic is not paused", `"refusal" to [cascade] on`} {
		if !strings.Contains(got, want) {
			t.Errorf("remedy %q, want it to contain %q", got, want)
		}
	}
	if Actionable("refusal") {
		t.Error("a refusal is not a provider alert")
	}
	if got := For(Failure{Class: "refusal", Provider: "auto"}, env(false, nil)); !strings.HasPrefix(got, "the provider refused") {
		t.Errorf("auto: %q", got)
	}
}
