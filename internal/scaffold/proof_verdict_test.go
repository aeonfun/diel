package scaffold

import (
	"strings"
	"testing"
)

// The ledger derives proof success from an exact parseable verdict line in the
// canonical result. A Markdown heading such as "## Verdict: ACCEPTED" fails
// closed even when the substantive review accepted the evidence packet.
func TestProofRequiresCanonicalVerdictLine(t *testing.T) {
	raw, err := templates.ReadFile("templates/skills/proof/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, want := range []string{
		"canonical final message",
		"verdict: ACCEPTED",
		"verdict: REJECTED",
		"must not use a Markdown heading",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("proof output contract is missing %q", want)
		}
	}
}
