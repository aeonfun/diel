package pack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sc-audit clones repo, onchain and fixture targets too and must not use a
// workspace-local .scan/ directory.
func TestSecurityPacksKeepScratchOutOfWorkspace(t *testing.T) {
	t.Parallel()
	for _, rel := range []string{
		filepath.Join("examples", "crypto", "skills", "sc-audit", "SKILL.md"),
	} {
		raw, err := os.ReadFile(filepath.Join("..", "..", rel))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "`.scan/") {
			t.Errorf("%s still writes scratch under a workspace-local .scan/ directory", rel)
		}
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "examples", "crypto", "skills", "sc-audit", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Aeon Next provisioned in `$AEON_SCAN_DIR`", "literal directory named `AEON_SCAN_DIR`"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("sc-audit contract is missing %q", want)
		}
	}
	for _, rel := range []string{
		filepath.Join("examples", "crypto", "skills", "sc-audit", "skill.toml"),
	} {
		raw, err := os.ReadFile(filepath.Join("..", "..", rel))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "external_scratch = true") {
			t.Errorf("%s does not request runner-provisioned scratch", rel)
		}
	}
}

// sc-audit must not finish a real audit as a self-review (#380's sibling). The
// manifest makes the lens batch and the reviewer fields engine-checked, and
// the skill text routes every no-hunt exit to the declared skip row.
func TestSCAuditRequiresIndependentReview(t *testing.T) {
	t.Parallel()
	toml, err := os.ReadFile(filepath.Join("..", "..", "examples", "crypto", "skills", "sc-audit", "skill.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"required_tool_work = { task = 2 }",
		`violation_keep = ["memory/sc-audit/skipped.json"]`,
		`post_run_checks = ["independent-review-v1"]`,
	} {
		if !strings.Contains(string(toml), want) {
			t.Errorf("sc-audit skill.toml is missing %s", want)
		}
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "examples", "crypto", "skills", "sc-audit", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, gone := range []string{"hunters: self", "verifier: self", "task|self", "exit clean"} {
		if strings.Contains(body, gone) {
			t.Errorf("sc-audit still allows a self-review or silent exit: %q", gone)
		}
	}
	for _, want := range []string{"memory/sc-audit/skipped.json", "`follow-up-round`", "`time-budget`", "`hunters: task`, `verifier: task`"} {
		if !strings.Contains(body, want) {
			t.Errorf("sc-audit contract is missing %q", want)
		}
	}
}
