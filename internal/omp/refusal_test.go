package omp

import (
	"fmt"
	"testing"
)

// TestClassifyRefusal: a model declining the work under its usage policy is
// its own class, read before anything the refused text quotes. The first case
// is the error a real vuln-scanner run on Opus ended with.
func TestClassifyRefusal(t *testing.T) {
	t.Parallel()
	const real = "Refusal (cyber): This request triggered restrictions on violative cyber content and was blocked under Anthropic's Usage Policy. To learn more, see https://platform.claude.com/docs/en/build-with-claude/refusals-and-fallback."
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"run error, partial kept", &RunError{ExitCode: 1, Partial: true, Cause: real}, "refusal"},
		{"as text", fmt.Errorf("omp exit 1 (partial result kept): %s", real), "refusal"},
		{"quotes a timeout", fmt.Errorf("Refusal (cyber): blocked under Anthropic's Usage Policy while reading a 429 timeout handler"), "refusal"},
		{"codex cyber policy", fmt.Errorf("Codex error event: This content was flagged (code=cyber_policy)"), "refusal"},
		{"stderr only mentions it", &RunError{ExitCode: 1, Cause: "429 rate limit", Stderr: real}, "rate_limited"},
		{"ordinary text", fmt.Errorf("the skill wrote a refusals report and stopped"), "error"},
	} {
		if got := Classify(c.err); got != c.want {
			t.Errorf("%s: classified %s, want %s", c.name, got, c.want)
		}
	}
	if Family(ClassRefusal) != ClassRefusal {
		t.Fatalf("refusal is in no other family: %s", Family(ClassRefusal))
	}
}
