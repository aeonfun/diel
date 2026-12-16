package postrun

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestInterruptCoverage: a failed run's own "in-progress" manifest is marked
// interrupted and partial with every other field kept; another run's manifest,
// a finished one, and a path outside memory/coverage/ are left alone.
func TestInterruptCoverage(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/coverage/workflows-2026-10-09.json", `{"repo":"acme/workflows","run_id":"run_f","status":"in-progress","pass":1,"tools":{"deepsec":"skipped (<none>)"},"unreviewed_entrypoints":[]}`)
	writeFixture(t, root, "memory/coverage/low-2026-10-09.json", `{"repo":"a/low","run_id":"run_f","status":"in-progress","coverage_confidence":"low"}`)
	writeFixture(t, root, "memory/coverage/other-2026-10-08.json", `{"repo":"a/other","run_id":"run_old","status":"in-progress"}`)
	writeFixture(t, root, "memory/coverage/done-2026-10-09.json", `{"repo":"a/done","run_id":"run_f","status":"complete","coverage_confidence":"high"}`)
	writeFixture(t, root, "output/vuln-scanner/scratch/coverage.json", `{"repo":"a/scratch","run_id":"run_f","status":"in-progress"}`)
	ctx := Context{Workspace: root, RunID: "run_f", Changed: []string{
		"memory/coverage/workflows-2026-10-09.json", "memory/coverage/low-2026-10-09.json",
		"memory/coverage/other-2026-10-08.json", "memory/coverage/done-2026-10-09.json",
		"output/vuln-scanner/scratch/coverage.json",
	}}
	if got := InterruptCoverage([]string{VulnerabilityEvidenceV1}, ctx); len(got) != 0 {
		t.Fatalf("rewrote under a check whose skill keeps no audit state: %v", got)
	}
	// vuln-scanner's checks, then sc-audit's: one rewrite per manifest each.
	if got := InterruptCoverage([]string{IndependentReviewV1}, ctx); len(got) != 2 {
		t.Fatalf("sc-audit's check rewrote %d manifests, want 2", len(got))
	}
	got := InterruptCoverage([]string{VulnerabilityStateV1, VulnerabilityEvidenceV1}, ctx)
	if len(got) != 2 || got[0].Path != "memory/coverage/workflows-2026-10-09.json" || got[1].Path != "memory/coverage/low-2026-10-09.json" {
		t.Fatalf("rewrites = %+v", got)
	}
	var m map[string]any
	if err := json.Unmarshal(got[0].To, &m); err != nil {
		t.Fatal(err)
	}
	if m["status"] != CoverageInterrupted || m["coverage_confidence"] != "partial" || m["pass"] != float64(1) || m["repo"] != "acme/workflows" {
		t.Fatalf("argo = %v", m)
	}
	if !strings.Contains(string(got[0].To), `"deepsec": "skipped (<none>)"`) {
		t.Fatalf("a kept field was escaped or dropped:\n%s", got[0].To)
	}
	if err := json.Unmarshal(got[1].To, &m); err != nil || m["coverage_confidence"] != "low" {
		t.Fatalf("low confidence raised: %v %v", m, err)
	}
}

// TestInterruptCoverageNamesOwner: vuln-scanner and sc-audit share
// memory/coverage/ and the same <slug>-<date> names, and vuln-scanner resumes
// only its own interrupted passes. The rewrite records the skill that ran as
// the manifest's owner, over a missing or wrong one; with no skill known the
// manifest keeps whatever owner it wrote.
func TestInterruptCoverageNamesOwner(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/coverage/acme-vault-contracts-2026-10-21.json", `{"repo":"acme/vault-contracts","run_id":"run_sc","status":"in-progress"}`)
	writeFixture(t, root, "memory/coverage/sc-audit-a-b-2026-10-21.json", `{"repo":"a/b","run_id":"run_sc","status":"in-progress","skill":"vuln-scanner"}`)
	writeFixture(t, root, "memory/coverage/a-c-2026-10-21.json", `{"repo":"a/c","run_id":"run_sc","status":"in-progress","skill":"sc-audit"}`)
	changed := []string{"memory/coverage/acme-vault-contracts-2026-10-21.json", "memory/coverage/sc-audit-a-b-2026-10-21.json", "memory/coverage/a-c-2026-10-21.json"}
	owner := func(rw Rewrite) any {
		var m map[string]any
		if err := json.Unmarshal(rw.To, &m); err != nil {
			t.Fatal(err)
		}
		return m["skill"]
	}

	got := InterruptCoverage([]string{IndependentReviewV1}, Context{Workspace: root, RunID: "run_sc", Skill: "sc-audit", Changed: changed})
	if len(got) != 3 {
		t.Fatalf("rewrites = %+v, want 3", got)
	}
	for _, rw := range got {
		if owner(rw) != "sc-audit" {
			t.Fatalf("%s owner = %v, want sc-audit", rw.Path, owner(rw))
		}
	}

	got = InterruptCoverage([]string{VulnerabilityStateV1}, Context{Workspace: root, RunID: "run_sc", Changed: changed})
	if len(got) != 3 || owner(got[0]) != nil || owner(got[1]) != "vuln-scanner" || owner(got[2]) != "sc-audit" {
		t.Fatalf("with no skill known the written owner must stay: %+v", got)
	}
}
