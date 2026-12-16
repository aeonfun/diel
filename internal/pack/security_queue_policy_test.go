package pack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// bounty-radar writes each program's exact rule clauses into the queue row as
// `policy:` notes. sc-audit must find the row even for an explicit target (a
// delegated child never goes through `next`) and hand every clause verbatim
// to each verifier.
func TestScannersPassQueuePolicyClausesToVerifiers(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "examples", "crypto", "skills", "sc-audit", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	sc := string(raw)
	for _, want := range []string{
		"**Queue row for an explicit target:**",
		`opportunity_queue.py match --queue "$opportunity_queue"`,
		"the queue row's `policy:` clauses verbatim",
		"program_clause",
	} {
		if !strings.Contains(sc, want) {
			t.Errorf("sc-audit SKILL.md is missing %q", want)
		}
	}
	queue, err := os.ReadFile(filepath.Join("..", "..", "examples", "security", "skills", "bounty-radar", "opportunity_queue.py"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(queue), `sub.add_parser("match")`) {
		t.Error("opportunity_queue.py has no match command for an explicit target")
	}
}
