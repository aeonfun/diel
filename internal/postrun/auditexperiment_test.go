package postrun

import (
	"strings"
	"testing"
)

func auditExperimentState(t *testing.T, repo string) string {
	t.Helper()
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"`+repo+`","run_id":"run_current","head_sha":"abc123","findings":0,"channel":"clean"}
]`)
	writeFixture(t, root, "memory/coverage/current.json", `{
  "repo":"`+repo+`","run_id":"run_current","head_sha":"abc123",
  "hunters":"task","verifier":"task","findings":{"confirmed":0,"needs_validation":0}
}`)
	return root
}

func TestVulnerabilityStateAuditExperimentKeepsExplicitIdentity(t *testing.T) {
	for _, target := range []string{
		"example/cli audit_experiment=baseline",
		"audit_experiment=generic https://github.com/example/cli.git/",
		"example/cli audit_experiment=relationships",
		"example/cli audit_experiment=test-lifecycle",
		"example/cli audit_experiment=riva",
	} {
		t.Run(target, func(t *testing.T) {
			root := auditExperimentState(t, "example/cli")
			if err := Validate([]string{VulnerabilityStateV1}, Context{
				Workspace: root, RunID: "run_current", Var: target,
			}); err != nil {
				t.Fatalf("valid experiment rejected: %v", err)
			}
		})
	}

	root := auditExperimentState(t, "other/repo")
	err := Validate([]string{VulnerabilityStateV1}, Context{
		Workspace: root, RunID: "run_current", Var: "example/cli audit_experiment=relationships",
	})
	if err == nil || !strings.Contains(err.Error(), "does not match explicit target") {
		t.Fatalf("target substitution accepted: %v", err)
	}
}

func TestVulnerabilityStateAuditExperimentRejectsAmbiguousOptions(t *testing.T) {
	for _, target := range []string{
		"example/cli audit_experiment=unknown",
		"example/cli audit_experiment=",
		"example/cli audit_experiment=relationships audit_experiment=generic",
		"example/cli audit_experiment=relationships other/repo",
		"example/cli audit_experiment=relationships ref=abc123",
	} {
		t.Run(target, func(t *testing.T) {
			root := auditExperimentState(t, "example/cli")
			if err := Validate([]string{VulnerabilityStateV1}, Context{
				Workspace: root, RunID: "run_current", Var: target,
			}); err == nil {
				t.Fatal("ambiguous experiment options accepted")
			}
		})
	}
}

func TestVulnerabilityStateExperimentOnlyStillChecksAutoSelectedReceipts(t *testing.T) {
	root := auditExperimentState(t, "example/cli")
	writeFixture(t, root, "memory/coverage/current.json", `{
  "repo":"example/cli","run_id":"run_current","head_sha":"different",
  "hunters":"task","verifier":"task","findings":{"confirmed":0,"needs_validation":0}
}`)
	err := Validate([]string{VulnerabilityStateV1}, Context{
		Workspace: root, RunID: "run_current", Var: "audit_experiment=relationships",
	})
	if err == nil || !strings.Contains(err.Error(), "does not match scan history head") {
		t.Fatalf("auto-selected receipt mismatch accepted: %v", err)
	}
}
