package postrun

import (
	"strings"
	"testing"
)

func TestShadowRunMayWriteOnlyItsReport(t *testing.T) {
	ctx := Context{Skill: "vuln-scanner", Var: "shadow:owner/repo", Changed: []string{"output/vuln-scanner/shadow-run.md"}}
	if err := Validate([]string{VulnerabilityStateV1}, ctx); err != nil {
		t.Fatalf("a shadow report was rejected: %v", err)
	}
}

func TestShadowRunRefusesWritesThatLaterRunsSend(t *testing.T) {
	for _, path := range []string{
		ScanHistoryPath,
		ledgerPath,
		"memory/pending-disclosures/acme-2026-11-01.md",
		"memory/pvr-log.json",
		"memory/email-log.json",
	} {
		ctx := Context{Skill: "vuln-scanner", Var: "shadow:owner/repo", Changed: []string{path}}
		err := Validate([]string{VulnerabilityStateV1}, ctx)
		if err == nil || !strings.Contains(err.Error(), "shadow run wrote "+path) {
			t.Fatalf("a shadow run wrote %s and was not refused: %v", path, err)
		}
	}
}

func TestShadowTargetStillMustBeOneRepository(t *testing.T) {
	ctx := Context{Skill: "vuln-scanner", Var: "shadow:owner/repo:22"}
	err := Validate([]string{VulnerabilityStateV1}, ctx)
	if err == nil || !strings.Contains(err.Error(), "shadow target") {
		t.Fatalf("a shadow target with a port was accepted: %v", err)
	}
}

func TestShadowEvidenceNeedsAReport(t *testing.T) {
	ok := Context{Skill: "vuln-scanner", RunID: "run_1", Var: "shadow:owner/repo", Changed: []string{"output/vuln-scanner/shadow-run.md"}}
	if err := Validate([]string{VulnerabilityStateV1, VulnerabilityEvidenceV1}, ok); err != nil {
		t.Fatalf("a shadow run with a report failed the real checks: %v", err)
	}
	none := Context{Skill: "vuln-scanner", RunID: "run_1", Var: "shadow:owner/repo", Changed: []string{"output/vuln-scanner/latest.md"}}
	err := Validate([]string{VulnerabilityStateV1, VulnerabilityEvidenceV1}, none)
	if err == nil || !strings.Contains(err.Error(), "shadow-*.md") {
		t.Fatalf("a shadow run with no report was accepted by evidence-v1: %v", err)
	}
}

func TestShadowRunRecordsNoPatternOutput(t *testing.T) {
	log := "output/vuln-scanner/security-patterns/run_1/outcomes.jsonl"
	rec := "output/vuln-scanner/security-patterns/run_1/sp-x.json"
	ctx := Context{Skill: "vuln-scanner", RunID: "run_1", Var: "shadow:owner/repo", Changed: []string{log, rec, "output/vuln-scanner/shadow-run.md"}}
	got, err := UnbackedPatternPaths([]string{PatternOutcomesV1}, ctx)
	if err == nil || !strings.Contains(err.Error(), "shadow run records no pattern outcomes") {
		t.Fatalf("error = %v, want the shadow contract named", err)
	}
	if len(got) != 2 || got[0] != log || got[1] != rec {
		t.Fatalf("unbacked = %v, want the log and the candidate record, not the report", got)
	}
	if got, err := UnbackedPatternPaths([]string{PatternOutcomesV1}, Context{Skill: "vuln-scanner", RunID: "run_1", Var: "shadow:owner/repo", Changed: []string{"output/vuln-scanner/shadow-run.md"}}); got != nil || err != nil {
		t.Fatalf("a shadow run with no pattern output was flagged: %v %v", got, err)
	}
}

// The evidence check reads the run's own skill directory, not a fixed name.
func TestShadowEvidenceFollowsTheSkillName(t *testing.T) {
	t.Parallel()
	ok := Context{Skill: "repo-scanner", RunID: "run_1", Var: "shadow:owner/repo", Changed: []string{"output/repo-scanner/shadow-run.md"}}
	if err := Validate([]string{VulnerabilityEvidenceV1}, ok); err != nil {
		t.Fatalf("report under the skill's own output rejected: %v", err)
	}
	other := Context{Skill: "repo-scanner", RunID: "run_1", Var: "shadow:owner/repo", Changed: []string{"output/vuln-scanner/shadow-run.md"}}
	if err := Validate([]string{VulnerabilityEvidenceV1}, other); err == nil {
		t.Fatal("a report under another skill's output was accepted")
	}
}
