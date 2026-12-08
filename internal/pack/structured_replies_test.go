package pack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The scanner's sub-agents reply in JSON the parent parses; omp checks each
// reply against the task item's outputSchema when schemaMode is strict, so a
// malformed verdict fails in the child instead of being misread.
func TestScannerSubagentsUseStrictOutputSchema(t *testing.T) {
	t.Parallel()
	for _, rel := range []string{
		filepath.Join("crypto", "skills", "sc-audit", "SKILL.md"),
	} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "examples", rel))
		if err != nil {
			t.Fatal(err)
		}
		body := string(raw)
		for _, want := range []string{"`outputSchema`", "`schemaMode: \"strict\"`", "`verdict`", "`candidates`"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s does not ask task items for %s", rel, want)
			}
		}
	}
}
