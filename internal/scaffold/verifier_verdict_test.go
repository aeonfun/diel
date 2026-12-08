package scaffold

import (
	"strings"
	"testing"
)

// The ledger derives verifier success from the LAST parseable verdict line in
// the canonical result. A prose summary such as "PASSED." fails closed even
// when a separate evidence file contains the structured block, and a pasted
// excerpt inside the evidence block can carry its own status line, so the
// prompt must require the message to END with exactly one verdict line.
func TestVerifyRequiresCanonicalVerdictLine(t *testing.T) {
	raw, err := templates.ReadFile("templates/skills/verify/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, want := range []string{
		"canonical final message must end with exactly one parser-compatible line",
		"status: PASSED",
		"status: FAILED",
		"status: INCONCLUSIVE",
		"reads the last `status:` line",
		"must not paraphrase",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("verify output contract is missing %q", want)
		}
	}
}
