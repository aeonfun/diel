package postrun

import (
	"strings"
	"testing"
)

const evidenceRun = "run_20261015T070301Z_vuln-scanner_f48718"

func evidenceFixture(t *testing.T, manifest string) (string, []string) {
	t.Helper()
	root := t.TempDir()
	changed := []string{"memory/coverage/acme-repo.json"}
	for _, scanner := range mandatoryScannerEvidence {
		rel := "output/vuln-scanner/evidence/" + evidenceRun + "/" + scanner + ".json"
		writeFixture(t, root, rel, `{"scanner":"`+scanner+`","repo":"acme/repo","head_sha":"abc","status":"ran","exit_code":0,"output_valid":true,"vulnerabilities":0,"findings":0}`)
		changed = append(changed, rel)
	}
	writeFixture(t, root, "memory/coverage/acme-repo.json", manifest)
	return root, changed
}

func validEvidenceManifest() string {
	return `{
  "repo":"acme/repo","run_id":"` + evidenceRun + `","head_sha":"abc","status":"complete",
  "tools_results":{
    "semgrep":{"status":"ran","evidence_path":"output/vuln-scanner/evidence/` + evidenceRun + `/semgrep.json"},
    "trufflehog_filesystem":{"status":"ran","evidence_path":"output/vuln-scanner/evidence/` + evidenceRun + `/trufflehog_filesystem.json"},
    "trufflehog_git":{"status":"ran","evidence_path":"output/vuln-scanner/evidence/` + evidenceRun + `/trufflehog_git.json"},
    "osv_scanner":{"status":"ran","evidence_path":"output/vuln-scanner/evidence/` + evidenceRun + `/osv_scanner.json"},
    "deepsec":{"status":"skipped","reason":"binary not installed"}
  },
  "verification":{"methodology":"fresh task reviewer challenged scanner conclusions and coverage","hardening_claims":[
    {"claim":"deserializer rejects foreign globals","code_evidence":"src/load.py:41-58","verdict":"supported"}
  ]}
}`
}

func validTaskStages() []TaskCall {
	return []TaskCall{{Context: "vuln-scanner:hunt\ntarget=acme/repo head=abc", Batch: 3}, {Context: "vuln-scanner:verify\ntarget=acme/repo head=abc", Batch: 1}}
}

func TestVulnerabilityEvidenceRejectsReceiptForDifferentTarget(t *testing.T) {
	root, changed := evidenceFixture(t, validEvidenceManifest())
	path := "output/vuln-scanner/evidence/" + evidenceRun + "/osv_scanner.json"
	writeFixture(t, root, path, `{"scanner":"osv_scanner","repo":"other/repo","head_sha":"def","status":"ran","exit_code":0,"output_valid":true,"vulnerabilities":0,"findings":0}`)
	err := Validate([]string{VulnerabilityEvidenceV1}, Context{Workspace: root, RunID: evidenceRun, Changed: changed, TaskCalls: validTaskStages()})
	if err == nil || !strings.Contains(err.Error(), "bound to repo") {
		t.Fatalf("Validate error = %v", err)
	}
}

func TestVulnerabilityEvidenceRequiresDispositionForScannerFindings(t *testing.T) {
	root, changed := evidenceFixture(t, validEvidenceManifest())
	path := "output/vuln-scanner/evidence/" + evidenceRun + "/osv_scanner.json"
	writeFixture(t, root, path, `{"scanner":"osv_scanner","repo":"acme/repo","head_sha":"abc","status":"ran","exit_code":1,"output_valid":true,"vulnerabilities":1,"findings":1}`)
	err := Validate([]string{VulnerabilityEvidenceV1}, Context{Workspace: root, RunID: evidenceRun, Changed: changed, TaskCalls: validTaskStages()})
	if err == nil || !strings.Contains(err.Error(), "lacks a triaged disposition") {
		t.Fatalf("Validate error = %v", err)
	}

	manifest := strings.Replace(validEvidenceManifest(), `"osv_scanner":{"status":"ran",`, `"osv_scanner":{"status":"ran","disposition":"triaged-rejected","reason":"not reachable",`, 1)
	writeFixture(t, root, "memory/coverage/acme-repo.json", manifest)
	if err := Validate([]string{VulnerabilityEvidenceV1}, Context{Workspace: root, RunID: evidenceRun, Changed: changed, TaskCalls: validTaskStages()}); err != nil {
		t.Fatalf("Validate with disposition returned %v", err)
	}
}

func TestVulnerabilityEvidenceRequiresDispositionForSemgrepAndTruffleHogFindings(t *testing.T) {
	for _, scanner := range []string{"semgrep", "trufflehog_filesystem", "trufflehog_git"} {
		t.Run(scanner, func(t *testing.T) {
			root, changed := evidenceFixture(t, validEvidenceManifest())
			path := "output/vuln-scanner/evidence/" + evidenceRun + "/" + scanner + ".json"
			writeFixture(t, root, path, `{"scanner":"`+scanner+`","repo":"acme/repo","head_sha":"abc","status":"ran","exit_code":0,"output_valid":true,"vulnerabilities":0,"findings":1}`)
			err := Validate([]string{VulnerabilityEvidenceV1}, Context{Workspace: root, RunID: evidenceRun, Changed: changed, TaskCalls: validTaskStages()})
			if err == nil || !strings.Contains(err.Error(), "lacks a triaged disposition") {
				t.Fatalf("Validate error = %v", err)
			}
		})
	}
}

func TestVulnerabilityEvidenceRequiresScannerSpecificFindingCount(t *testing.T) {
	for _, tc := range []struct {
		scanner string
		body    string
	}{
		{"semgrep", `{"scanner":"semgrep","repo":"acme/repo","head_sha":"abc","status":"ran","exit_code":0,"output_valid":true,"vulnerabilities":0}`},
		{"osv_scanner", `{"scanner":"osv_scanner","repo":"acme/repo","head_sha":"abc","status":"ran","exit_code":0,"output_valid":true,"findings":0}`},
	} {
		t.Run(tc.scanner, func(t *testing.T) {
			root, changed := evidenceFixture(t, validEvidenceManifest())
			path := "output/vuln-scanner/evidence/" + evidenceRun + "/" + tc.scanner + ".json"
			writeFixture(t, root, path, tc.body)
			err := Validate([]string{VulnerabilityEvidenceV1}, Context{Workspace: root, RunID: evidenceRun, Changed: changed, TaskCalls: validTaskStages()})
			if err == nil || !strings.Contains(err.Error(), "missing a valid parsed finding count") {
				t.Fatalf("Validate error = %v", err)
			}
		})
	}
}

func TestVulnerabilityEvidenceRequiresExplicitHardeningReview(t *testing.T) {
	manifest := strings.Replace(validEvidenceManifest(), `,"hardening_claims":[`, `,"omitted_hardening_claims":[`, 1)
	root, changed := evidenceFixture(t, manifest)
	err := Validate([]string{VulnerabilityEvidenceV1}, Context{Workspace: root, RunID: evidenceRun, Changed: changed, TaskCalls: validTaskStages()})
	if err == nil || !strings.Contains(err.Error(), "hardening_claims review is missing") {
		t.Fatalf("Validate error = %v", err)
	}
}

func TestVulnerabilityEvidenceAcceptsDurableReviewedPass(t *testing.T) {
	root, changed := evidenceFixture(t, validEvidenceManifest())
	if err := Validate([]string{VulnerabilityEvidenceV1}, Context{Workspace: root, RunID: evidenceRun, Changed: changed, TaskCalls: validTaskStages()}); err != nil {
		t.Fatalf("Validate returned %v", err)
	}
}

// An offline target runs stage-only on a trivial fixture and is never trusted
// as an audit, so it need not complete the mandatory-scanner and
// independent-verifier evidence cycle. Before the exemption this failed on the
// missing coverage manifest, blocking every injection-drill offline sub-run.
func TestVulnerabilityEvidenceAcceptsOfflineTargets(t *testing.T) {
	for _, v := range []string{"local:/tmp/planted-fixture", "fixture:ssrf-sink"} {
		if err := Validate([]string{VulnerabilityEvidenceV1}, Context{Workspace: t.TempDir(), RunID: evidenceRun, Var: v}); err != nil {
			t.Fatalf("Validate returned %v for offline target %q", err, v)
		}
	}
}

// A hunter the provider refused leaves its class unhunted but does not void
// the siblings that completed (e.g. 5 of 7 completed).
func TestVulnerabilityEvidenceAcceptsRefusedHunters(t *testing.T) {
	root, changed := evidenceFixture(t, validEvidenceManifest())
	calls := []TaskCall{
		{Context: "vuln-scanner:hunt\ntarget=acme/repo head=abc", Batch: 5, Failed: 2},
		{Context: "vuln-scanner:verify\ntarget=acme/repo head=abc", Batch: 9, Failed: 4},
		{Context: "vuln-scanner:verify\ntarget=acme/repo head=abc", Batch: 3},
	}
	if err := Validate([]string{VulnerabilityEvidenceV1}, Context{Workspace: root, RunID: evidenceRun, Changed: changed, TaskCalls: calls}); err != nil {
		t.Fatalf("Validate error = %v", err)
	}
}

func TestVulnerabilityEvidenceRejectsSkippedHuntersAndVerifier(t *testing.T) {
	root, changed := evidenceFixture(t, validEvidenceManifest())
	for _, tc := range []struct {
		name  string
		calls []TaskCall
		want  string
	}{
		{"no hunters", []TaskCall{{Context: "vuln-scanner:verify", Batch: 1}}, "missing completed hunter"},
		{"unlabelled hunters", []TaskCall{{Context: "hunt", Batch: 3}, {Context: "vuln-scanner:verify", Batch: 1}}, "missing completed hunter"},
		{"no verifier", []TaskCall{{Context: "vuln-scanner:hunt", Batch: 3}}, "missing completed independent verifier"},
		{"verifier before hunters", []TaskCall{{Context: "vuln-scanner:verify", Batch: 1}, {Context: "vuln-scanner:hunt", Batch: 3}}, "missing completed independent verifier"},
		{"one hunter completed", []TaskCall{{Context: "vuln-scanner:hunt", Batch: 1, Failed: 6}, {Context: "vuln-scanner:verify", Batch: 1}}, "completed 1 of 7 sub-agents (6 failed or refused)"},
		{"verifier child refused", []TaskCall{{Context: "vuln-scanner:hunt", Batch: 3}, {Context: "vuln-scanner:verify", Batch: 2, Failed: 1}}, "missing completed independent verifier"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate([]string{VulnerabilityEvidenceV1}, Context{Workspace: root, RunID: evidenceRun, Changed: changed, TaskCalls: tc.calls})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestVulnerabilityEvidenceRejectsMissingMethodology(t *testing.T) {
	manifest := strings.Replace(validEvidenceManifest(), "fresh task reviewer challenged scanner conclusions and coverage", "", 1)
	root, changed := evidenceFixture(t, manifest)
	err := Validate([]string{VulnerabilityEvidenceV1}, Context{Workspace: root, RunID: evidenceRun, Changed: changed, TaskCalls: validTaskStages()})
	if err == nil || !strings.Contains(err.Error(), "methodology is missing") {
		t.Fatalf("Validate error = %v", err)
	}
}

func TestVulnerabilityEvidenceRejectsUnreviewedHardeningClaim(t *testing.T) {
	manifest := strings.Replace(validEvidenceManifest(), `"code_evidence":"src/load.py:41-58"`, `"code_evidence":""`, 1)
	root, changed := evidenceFixture(t, manifest)
	err := Validate([]string{VulnerabilityEvidenceV1}, Context{Workspace: root, RunID: evidenceRun, Changed: changed, TaskCalls: validTaskStages()})
	if err == nil || !strings.Contains(err.Error(), "hardening claim") {
		t.Fatalf("Validate error = %v", err)
	}
}

func TestVulnerabilityEvidenceRejectsUnavailableMandatoryTool(t *testing.T) {
	manifest := strings.Replace(validEvidenceManifest(), `"osv_scanner":{"status":"ran"`, `"osv_scanner":{"status":"failed"`, 1)
	root, changed := evidenceFixture(t, manifest)
	err := Validate([]string{VulnerabilityEvidenceV1}, Context{Workspace: root, RunID: evidenceRun, Changed: changed, TaskCalls: validTaskStages()})
	if err == nil || !strings.Contains(err.Error(), "mandatory scanner osv_scanner status") {
		t.Fatalf("Validate error = %v", err)
	}
}

func TestVulnerabilityEvidenceRequiresDeepSecSkipReason(t *testing.T) {
	manifest := strings.Replace(validEvidenceManifest(), `"reason":"binary not installed"`, `"reason":""`, 1)
	root, changed := evidenceFixture(t, manifest)
	err := Validate([]string{VulnerabilityEvidenceV1}, Context{Workspace: root, RunID: evidenceRun, Changed: changed, TaskCalls: validTaskStages()})
	if err == nil || !strings.Contains(err.Error(), "missing a reason") {
		t.Fatalf("Validate error = %v", err)
	}
}

func TestVulnerabilityEvidenceRejectsMalformedOrEphemeralReceipt(t *testing.T) {
	for _, tc := range []struct {
		name, old, new, want string
	}{
		{"scratch path", `output/vuln-scanner/evidence/` + evidenceRun + `/osv_scanner.json`, `/tmp/results/osv.json`, "must be under"},
		{"old receipt", `output/vuln-scanner/evidence/` + evidenceRun + `/osv_scanner.json`, `output/vuln-scanner/evidence/run_old/osv.json`, "must be under"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifest := strings.Replace(validEvidenceManifest(), tc.old, tc.new, 1)
			root, changed := evidenceFixture(t, manifest)
			err := Validate([]string{VulnerabilityEvidenceV1}, Context{Workspace: root, RunID: evidenceRun, Changed: changed, TaskCalls: validTaskStages()})
			if err == nil || !strings.Contains(err.Error(), "must be under") {
				t.Fatalf("Validate error = %v", err)
			}
		})
	}

	root, changed := evidenceFixture(t, validEvidenceManifest())
	writeFixture(t, root, "output/vuln-scanner/evidence/"+evidenceRun+"/osv_scanner.json", "diagnostic\n{}")
	err := Validate([]string{VulnerabilityEvidenceV1}, Context{Workspace: root, RunID: evidenceRun, Changed: changed, TaskCalls: validTaskStages()})
	if err == nil || !strings.Contains(err.Error(), "is not JSON") {
		t.Fatalf("Validate error = %v", err)
	}
}

func TestVulnerabilityEvidenceAcceptsOSVNoPackages(t *testing.T) {
	root, changed := evidenceFixture(t, validEvidenceManifest())
	path := "output/vuln-scanner/evidence/" + evidenceRun + "/osv_scanner.json"
	writeFixture(t, root, path, `{"scanner":"osv_scanner","repo":"acme/repo","head_sha":"abc","status":"ran","exit_code":128,"output_valid":true,"vulnerabilities":0,"findings":0,"no_packages":true}`)
	ctx := Context{Workspace: root, RunID: evidenceRun, Changed: changed, TaskCalls: validTaskStages()}
	if err := Validate([]string{VulnerabilityEvidenceV1}, ctx); err != nil {
		t.Fatalf("Validate returned %v", err)
	}

	writeFixture(t, root, path, `{"scanner":"osv_scanner","repo":"acme/repo","head_sha":"abc","status":"ran","exit_code":128,"output_valid":true,"vulnerabilities":0,"findings":0}`)
	err := Validate([]string{VulnerabilityEvidenceV1}, ctx)
	if err == nil || !strings.Contains(err.Error(), "unsupported exit 128") {
		t.Fatalf("Validate error = %v", err)
	}
}

func TestVulnerabilityEvidenceDeepSecRan(t *testing.T) {
	rel := "output/vuln-scanner/evidence/" + evidenceRun + "/deepsec.json"
	manifest := strings.Replace(validEvidenceManifest(), `"deepsec":{"status":"skipped","reason":"binary not installed"}`, `"deepsec":{"status":"ran","evidence_path":"`+rel+`"}`, 1)
	root, changed := evidenceFixture(t, manifest)
	ctx := Context{Workspace: root, RunID: evidenceRun, Changed: changed, TaskCalls: validTaskStages()}
	err := Validate([]string{VulnerabilityEvidenceV1}, ctx)
	if err == nil || !strings.Contains(err.Error(), "scanner deepsec evidence") {
		t.Fatalf("Validate without a deepsec receipt = %v", err)
	}

	writeFixture(t, root, rel, `{"scanner":"deepsec","repo":"acme/repo","head_sha":"abc","status":"ran","exit_code":0,"output_valid":true,"vulnerabilities":0,"findings":2}`)
	ctx.Changed = append(ctx.Changed, rel)
	if err := Validate([]string{VulnerabilityEvidenceV1}, ctx); err != nil {
		t.Fatalf("Validate with a deepsec receipt returned %v", err)
	}
}

// TestVulnerabilityEvidenceDeepSecSiblingFallback reproduces the shape an
// openai-codex run wrote on 2026-10-20 (run_20261020T224646Z_vuln-scanner_8d4010,
// LayerZero-Labs/devtools): a correctly reasoned deepsec skip, but recorded as
// a manifest-level sibling of tools_results alongside hunters/verifier,
// instead of nested at tools_results.deepsec like the mandatory scanners. That
// run's otherwise-complete, fully triaged evidence was rejected and reverted
// over the misplaced key alone.
func TestVulnerabilityEvidenceDeepSecSiblingFallback(t *testing.T) {
	const nested = `,
    "deepsec":{"status":"skipped","reason":"binary not installed"}
  },`
	const sibling = `
  },
  "deepsec":{"status":"skipped","reason":"binary not installed"},`
	manifest := strings.Replace(validEvidenceManifest(), nested, sibling, 1)
	if manifest == validEvidenceManifest() {
		t.Fatal("fixture setup: nested deepsec block not found to relocate")
	}
	root, changed := evidenceFixture(t, manifest)
	err := Validate([]string{VulnerabilityEvidenceV1}, Context{Workspace: root, RunID: evidenceRun, Changed: changed, TaskCalls: validTaskStages()})
	if err != nil {
		t.Fatalf("Validate rejected a sibling deepsec skip record: %v", err)
	}
}

func TestVulnerabilityEvidenceDeepSecSiblingFallbackRequiresReason(t *testing.T) {
	const nested = `,
    "deepsec":{"status":"skipped","reason":"binary not installed"}
  },`
	const sibling = `
  },
  "deepsec":{"status":"skipped"},`
	manifest := strings.Replace(validEvidenceManifest(), nested, sibling, 1)
	root, changed := evidenceFixture(t, manifest)
	err := Validate([]string{VulnerabilityEvidenceV1}, Context{Workspace: root, RunID: evidenceRun, Changed: changed, TaskCalls: validTaskStages()})
	if err == nil || !strings.Contains(err.Error(), "missing a reason") {
		t.Fatalf("Validate error = %v, want missing a reason", err)
	}
}

func TestVulnerabilityEvidenceManifestShapes(t *testing.T) {
	deepsec := `"deepsec":{"status":"skipped","reason":"binary not installed"}`
	for _, tc := range []struct {
		name, old, new, want string
	}{
		{"deepsec skip string", deepsec, `"deepsec":"skipped (credential refused in info)"`, ""},
		{"deepsec partial string", deepsec, `"deepsec":"partial (info failed: x; scan + process fallback)"`, ""},
		{"deepsec skip string without reason", deepsec, `"deepsec":"skipped"`, "missing a reason"},
		{"tool not an object", deepsec, `"deepsec":3`, "tools_results.deepsec is neither an object nor a status string"},
		{"tools_results not an object", `"tools_results":{`, `"tools_results":"all ran","old_tools":{`, "tools_results is not an object"},
		{"verification string", `"verification":{`, `"verification":"fresh task","old_verification":{`, "verification is not an object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifest := strings.Replace(validEvidenceManifest(), tc.old, tc.new, 1)
			root, changed := evidenceFixture(t, manifest)
			err := Validate([]string{VulnerabilityEvidenceV1}, Context{Workspace: root, RunID: evidenceRun, Changed: changed, TaskCalls: validTaskStages()})
			if tc.want == "" && err != nil {
				t.Fatalf("Validate returned %v", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("Validate error = %v, want %q", err, tc.want)
			}
		})
	}
}
