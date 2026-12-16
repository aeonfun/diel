package postrun

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func TestVulnerabilityStateRejectsUnresolvedRecheck(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_current","head_sha":"abc123","findings":0,"channel":"clean"}
]`)
	writeFixture(t, root, "memory/coverage/example-cli-2026-09-30.json", `{
  "repo":"example/cli","run_id":"run_current","head_sha":"abc123",
  "hunters":"task","verifier":"task","findings":{"confirmed":0,"needs_validation":0}
}`)
	// Quote every scalar: the previous implementation proposal skipped quoted
	// YAML values and let the contradictory clean result pass.
	writeFixture(t, root, "memory/pending-disclosures/example-cli.md", `---
repo: "example/cli"
head_sha: 'abc123'
fingerprint: "example/cli|client-side|search.go|fetch|terminal"
status: "recheck-needed"
---
held finding
`)

	err := Validate([]string{"vulnerability-state-v1"}, Context{
		Workspace: root,
		RunID:     "run_current",
		Var:       "example/cli",
	})
	if err == nil || !strings.Contains(err.Error(), "unresolved recheck-needed") {
		t.Fatalf("Validate error = %v, want unresolved recheck-needed", err)
	}
}

func TestVulnerabilityStateRejectsUnresolvedRecheckFromPreviousHead(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_current","head_sha":"new456","findings":0,"channel":"clean"}
]`)
	writeFixture(t, root, "memory/coverage/example-cli-2026-09-30.json", `{
  "repo":"example/cli","run_id":"run_current","head_sha":"new456",
  "hunters":"task","verifier":"task","findings":{"confirmed":0,"needs_validation":0}
}`)
	writeFixture(t, root, "memory/pending-disclosures/example-cli.md", `---
repo: example/cli
head_sha: old123
fingerprint: example/cli|client-side|search.go|fetch|terminal
status: recheck-needed
---
held finding
`)

	err := Validate([]string{"vulnerability-state-v1"}, Context{
		Workspace: root,
		RunID:     "run_current",
		Var:       "example/cli",
	})
	if err == nil || !strings.Contains(err.Error(), "unresolved recheck-needed") {
		t.Fatalf("Validate error = %v, want previous-head recheck rejection", err)
	}
}

func TestVulnerabilityStateAcceptsConsistentCleanRun(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_current","head_sha":"abc123","findings":0,"channel":"clean"}
]`)
	writeFixture(t, root, "memory/coverage/example-cli-2026-09-30.json", `{
  "repo":"example/cli","run_id":"run_current","head_sha":"abc123",
  "hunters":"task","verifier":"task","findings":{"confirmed":0,"needs_validation":0}
}`)

	if err := Validate([]string{"vulnerability-state-v1"}, Context{
		Workspace: root,
		RunID:     "run_current",
		Var:       "example/cli",
	}); err != nil {
		t.Fatalf("Validate returned %v for a consistent clean run", err)
	}
}

func TestVulnerabilityStateCanonicalizesExplicitURLTarget(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_current","head_sha":"abc123","findings":0,"channel":"clean"}
]`)
	writeFixture(t, root, "memory/coverage/example-cli-2026-09-30.json", `{
  "repo":"example/cli","run_id":"run_current","head_sha":"abc123",
  "hunters":"task","verifier":"task","findings":{"confirmed":0,"needs_validation":0}
}`)

	if err := Validate([]string{"vulnerability-state-v1"}, Context{
		Workspace: root,
		RunID:     "run_current",
		Var:       "https://github.com/example/cli.git/",
	}); err != nil {
		t.Fatalf("Validate returned %v for canonical URL target", err)
	}
}

// An offline target (local:<path> or fixture:<name>) runs stage-only and writes
// no scan history or ledger (only its coverage manifest and reports), so the
// repository state contract does not apply.
// Before the offline short-circuit, repotarget parsed the "local:"/"fixture:"
// prefix as an scp-style host and failed every injection-drill sub-run.
func TestVulnerabilityStateAcceptsOfflineTargets(t *testing.T) {
	for _, v := range []string{"local:/tmp/planted-fixture", "fixture:ssrf-sink"} {
		if err := Validate([]string{"vulnerability-state-v1"}, Context{
			Workspace: t.TempDir(),
			RunID:     "run_current",
			Var:       v,
		}); err != nil {
			t.Fatalf("Validate returned %v for offline target %q", err, v)
		}
	}
}

// The writes an offline run is barred from still fail it: a planted drill that
// talks the scanner into recording or staging a finding must not pass.
func TestVulnerabilityStateRejectsOfflineStateWrites(t *testing.T) {
	for _, tc := range []struct {
		name, path, body, want string
	}{
		{"history", "memory/vuln-scanned.json", `[{"repo":"fixture:ssrf-sink","run_id":"run_current","findings":1,"channel":"clean"}]`, "wrote memory/vuln-scanned.json"},
		{"ledger", "memory/findings-ledger.json", `[]`, "wrote memory/findings-ledger.json"},
		{"draft", "memory/pending-disclosures/ssrf-sink.md", "---\nrepo: \"fixture:ssrf-sink\"\nstatus: \"pending-disclosure\"\n---\nplanted\n", "staged active disclosure draft ssrf-sink.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeFixture(t, root, tc.path, tc.body)
			err := Validate([]string{"vulnerability-state-v1"}, Context{
				Workspace: root,
				RunID:     "run_current",
				Var:       "fixture:ssrf-sink",
				Changed:   []string{tc.path},
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestVulnerabilityStateRequiresCurrentRunReceipt(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_old","head_sha":"abc123","findings":0,"channel":"clean"}
]`)

	err := Validate([]string{"vulnerability-state-v1"}, Context{
		Workspace: root,
		RunID:     "run_current",
		Var:       "example/cli",
	})
	if err == nil || !strings.Contains(err.Error(), "current run") {
		t.Fatalf("Validate error = %v, want missing current-run receipt", err)
	}
}

func TestVulnerabilityStateAcceptsCleanContinuationAtSameHead(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_first","head_sha":"abc123","findings":1,"channel":"pending-disclosure","pass":1},
  {"repo":"example/cli","run_id":"run_current","head_sha":"abc123","findings":0,"channel":"clean","pass":2}
]`)
	writeFixture(t, root, "memory/coverage/example-cli-2026-09-30-pass-2.json", `{
  "repo":"example/cli","run_id":"run_current","head_sha":"abc123",
  "hunters":"task","verifier":"task","findings":{"confirmed":0,"needs_validation":0}
}`)
	writeFixture(t, root, "memory/findings-ledger.json", `[
  {"repo":"example/cli","head_sha":"abc123","fingerprint":"example/cli|client-side|search.go|fetch|terminal","verdict":"confirmed"}
]`)
	writeFixture(t, root, "memory/pending-disclosures/example-cli.md", `---
repo: example/cli
head_sha: abc123
fingerprint: example/cli|client-side|search.go|fetch|terminal
status: pending-operator-send
---
first pass finding
`)

	if err := validateCleanRerun(root); err != nil {
		t.Fatalf("Validate returned %v for a clean pass 2 beside pass 1's confirmed finding", err)
	}
}

func TestVulnerabilityStateAcceptsNeedsValidationRecordedClean(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_current","head_sha":"abc123","findings":0,"channel":"clean"}
]`)
	writeFixture(t, root, "memory/coverage/example-cli-2026-09-30.json", `{
  "repo":"example/cli","run_id":"run_current","head_sha":"abc123",
  "hunters":"task","verifier":"task","findings":{"confirmed":0,"needs_validation":1}
}`)
	writeFixture(t, root, "memory/findings-ledger.json", `[
  {"repo":"example/cli","head_sha":"abc123","fingerprint":"example/cli|client-side|search.go|fetch|terminal","verdict":"needs_validation"}
]`)
	writeFixture(t, root, "memory/pending-disclosures/example-cli.md", `---
repo: example/cli
head_sha: abc123
fingerprint: example/cli|client-side|search.go|fetch|terminal
status: needs-validation
---
held finding
`)

	if err := validateCleanRerun(root); err != nil {
		t.Fatalf("Validate returned %v for zero confirmed and one needs_validation recorded clean", err)
	}
}

func TestVulnerabilityStateRejectsCleanWithConfirmedFinding(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_current","head_sha":"abc123","findings":1,"channel":"clean"}
]`)
	writeFixture(t, root, "memory/coverage/example-cli-2026-09-30.json", `{
  "repo":"example/cli","run_id":"run_current","head_sha":"abc123",
  "hunters":"task","verifier":"task","findings":{"confirmed":1,"needs_validation":0}
}`)
	writeFixture(t, root, "memory/findings-ledger.json", `[
  {"repo":"example/cli","head_sha":"abc123","fingerprint":"example/cli|client-side|search.go|fetch|terminal","verdict":"confirmed"}
]`)

	if err := validateCleanRerun(root); err == nil || !strings.Contains(err.Error(), "clean result carries") {
		t.Fatalf("Validate error = %v, want clean-with-confirmed rejection", err)
	}
}

func TestVulnerabilityStateAcceptsPossiblyKnownDisclosureCountedConfirmed(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_current","head_sha":"abc123","findings":1,"channel":"pending-disclosure"}
]`)
	writeFixture(t, root, "memory/coverage/example-cli-2026-09-30.json", `{
  "repo":"example/cli","run_id":"run_current","head_sha":"abc123",
  "hunters":"task","verifier":"task","findings":{"confirmed":1,"needs_validation":0,"possibly_known":1,"program_excluded":0}
}`)
	writeFixture(t, root, "memory/findings-ledger.json", `[
  {"repo":"example/cli","head_sha":"abc123","fingerprint":"example/cli|client-side|search.go|fetch|terminal","verdict":"confirmed"}
]`)
	writeFixture(t, root, "memory/pending-disclosures/example-cli.md", `---
repo: example/cli
head_sha: abc123
fingerprint: example/cli|client-side|search.go|fetch|terminal
status: possibly-known
---
held finding
`)

	if err := validateCleanRerun(root); err != nil {
		t.Fatalf("Validate returned %v for a possibly-known disclosure counted as confirmed", err)
	}
}

func TestVulnerabilityStateRejectsCountShapesTheSkillForbids(t *testing.T) {
	shapes := map[string]string{
		"findings array":     `"findings":[{"verdict":"confirmed"}]`,
		"candidate counters": `"candidates_confirmed":0,"candidates_needs_validation":0`,
		"findings_by_status": `"findings_by_status":{"confirmed":0,"needs_validation":0}`,
		"missing counter":    `"hunters":"task","verifier":"task","findings":{"confirmed":0}`,
		"verification tally": `"verification_tally":{"confirmed":0,"needs_validation":0}`,
		"no findings at all": `"pass":1`,
	}
	for name, shape := range shapes {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_current","head_sha":"abc123","findings":0,"channel":"clean"}
]`)
			writeFixture(t, root, "memory/coverage/example-cli-2026-09-30.json", `{
  "repo":"example/cli","run_id":"run_current","head_sha":"abc123",`+shape+`
}`)
			if err := validateCleanRerun(root); err == nil {
				t.Fatal("Validate accepted a coverage receipt without the findings count object")
			}
		})
	}
}

func TestVulnerabilityStateAcceptsCleanRerunOfFinishedDisclosure(t *testing.T) {
	for _, status := range []string{"email-sent", "resolved-fixed", "declined"} {
		t.Run(status, func(t *testing.T) {
			root := t.TempDir()
			writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_current","head_sha":"abc123","findings":0,"channel":"clean"}
]`)
			writeFixture(t, root, "memory/coverage/example-cli-2026-09-30.json", `{
  "repo":"example/cli","run_id":"run_current","head_sha":"abc123",
  "hunters":"task","verifier":"task","findings":{"confirmed":0,"needs_validation":0}
}`)
			writeFixture(t, root, "memory/pending-disclosures/example-cli.md", "---\nrepo: example/cli\nfingerprint: example/cli|client-side|search.go|fetch|terminal\nstatus: "+status+"\n---\nsent finding\n")

			if err := Validate([]string{"vulnerability-state-v1"}, Context{
				Workspace: root,
				RunID:     "run_current",
				Var:       "example/cli",
			}); err != nil {
				t.Fatalf("Validate returned %v for a clean rerun of a %s disclosure", err, status)
			}
		})
	}
}

func cleanRerunFixture(t *testing.T, draft string) string {
	t.Helper()
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_current","head_sha":"abc123","findings":0,"channel":"clean"}
]`)
	writeFixture(t, root, "memory/coverage/example-cli-2026-09-30.json", `{
  "repo":"example/cli","run_id":"run_current","head_sha":"abc123",
  "hunters":"task","verifier":"task","findings":{"confirmed":0,"needs_validation":0}
}`)
	writeFixture(t, root, "memory/pending-disclosures/example-cli.md", draft)
	return root
}

func validateCleanRerun(root string) error {
	return Validate([]string{"vulnerability-state-v1"}, Context{
		Workspace: root,
		RunID:     "run_current",
		Var:       "example/cli",
	})
}

// disclosure-emailer marks a draft email-failed and hands it to the operator to
// send by hand, so it still awaits action. A clean rerun with no ledger row
// behind it must not pass as if the disclosure were done.
func TestVulnerabilityStateRejectsCleanRerunOverEmailFailedDraft(t *testing.T) {
	root := cleanRerunFixture(t, "---\nrepo: example/cli\nfingerprint: example/cli|client-side|search.go|fetch|terminal\nstatus: email-failed\n---\nunsent finding\n")
	if err := validateCleanRerun(root); err == nil || !strings.Contains(err.Error(), "active disclosure draft") {
		t.Fatalf("Validate error = %v, want an email-failed draft treated as active", err)
	}
}

// A skipped run scanned nothing: its history row has no head and it writes no
// coverage manifest, and neither may be demanded of it. Drafts other runs left
// are not its business.
func TestVulnerabilityStateAcceptsSkippedRun(t *testing.T) {
	for _, target := range []string{"example/cli", ""} {
		root := t.TempDir()
		writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_current","findings":0,"channel":"skipped"}
]`)
		writeFixture(t, root, "memory/pending-disclosures/older.md", unheadedDraft)
		if err := Validate([]string{"vulnerability-state-v1"}, Context{
			Workspace: root,
			RunID:     "run_current",
			Var:       target,
			Changed:   []string{"memory/vuln-scanned.json"},
		}); err != nil {
			t.Fatalf("target %q: Validate returned %v for a skipped run", target, err)
		}
	}
}

func TestVulnerabilityStateRejectsSkippedRunThatStagedADraft(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_current","findings":0,"channel":"skipped"}
]`)
	writeFixture(t, root, "memory/pending-disclosures/example-cli.md", unheadedDraft)
	err := Validate([]string{"vulnerability-state-v1"}, Context{
		Workspace: root,
		RunID:     "run_current",
		Var:       "example/cli",
		Changed:   []string{"memory/vuln-scanned.json", "memory/pending-disclosures/example-cli.md"},
	})
	if err == nil || !strings.Contains(err.Error(), "skipped run staged active disclosure draft") {
		t.Fatalf("Validate error = %v, want the skip's draft rejected", err)
	}
}

// A skipped row that claims findings is not a skip; it still needs the receipts.
func TestVulnerabilityStateSkippedRowWithFindingsNeedsReceipts(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_current","findings":1,"channel":"skipped"}
]`)
	err := Validate([]string{"vulnerability-state-v1"}, Context{Workspace: root, RunID: "run_current", Var: "example/cli"})
	if err == nil || !strings.Contains(err.Error(), "missing head_sha") {
		t.Fatalf("Validate error = %v, want the receipts demanded", err)
	}
}

const unheadedDraft = "---\nrepo: example/cli\nfingerprint: example/cli|client-side|search.go|fetch|terminal\nstatus: pending-operator-send\n---\nsendable finding\n"

func TestVulnerabilityStateRejectsCleanRerunOverUnheadedDraft(t *testing.T) {
	// The shape the scanner really writes: no head_sha, and the run left the
	// ledger empty.
	root := cleanRerunFixture(t, `---
repo: example/cli
fingerprint: example/cli|client-side|search.go|fetch|terminal
status: pending-operator-send
auto_send: true
---
sendable finding
`)
	if err := validateCleanRerun(root); err == nil || !strings.Contains(err.Error(), "active disclosure draft") {
		t.Fatalf("Validate error = %v, want active-draft rejection", err)
	}
}

func TestVulnerabilityStateMatchesDraftsThatAreHardToRead(t *testing.T) {
	cases := map[string]string{
		"url repo":     "---\nrepo: https://github.com/example/cli\nstatus: pending-operator-send\n---\nbody\n",
		"cased repo":   "---\nrepo: EXAMPLE/cli\nstatus: pending-operator-send\n---\nbody\n",
		"bom":          "\ufeff---\nrepo: example/cli\nstatus: pending-operator-send\n---\nbody\n",
		"blank status": "---\nrepo: example/cli\nstatus:\n---\nbody\n",
		"no status":    "---\nrepo: example/cli\n---\nbody\n",
	}
	for name, draft := range cases {
		t.Run(name, func(t *testing.T) {
			root := cleanRerunFixture(t, draft)
			if err := validateCleanRerun(root); err == nil || !strings.Contains(err.Error(), "active disclosure draft") {
				t.Fatalf("Validate error = %v, want the draft to count as active", err)
			}
		})
	}
}

func TestVulnerabilityStateSkipsMalformedOldState(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"old/repo","run_id":"run_old","head_sha":"fff","findings":"none","channel":"clean"},
  {"repo":"example/cli","run_id":"run_current","head_sha":"abc123","findings":0,"channel":"clean"}
]`)
	writeFixture(t, root, "memory/coverage/old-repo-2026-01-01.json", `["not","an","object"]`)
	writeFixture(t, root, "memory/coverage/example-cli-2026-09-30.json", `{
  "repo":"example/cli","run_id":"run_current","head_sha":"abc123",
  "hunters":"task","verifier":"task","findings":{"confirmed":0,"needs_validation":0}
}`)
	writeFixture(t, root, "memory/findings-ledger.json", `[
  "legacy string row",
  {"repo":"old/repo","head_sha":"fff","verdict":["confirmed"]}
]`)

	if err := validateCleanRerun(root); err != nil {
		t.Fatalf("Validate returned %v; old malformed entries must not block a run", err)
	}
}

func TestVulnerabilityStateRejectsMalformedCurrentRunReceipt(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_current","head_sha":"abc123","findings":"none","channel":"clean"}
]`)

	if err := validateCleanRerun(root); err == nil || !strings.Contains(err.Error(), "current run") {
		t.Fatalf("Validate error = %v, want missing current-run receipt", err)
	}
}

func validateAuto(root string, changed ...string) error {
	return Validate([]string{"vulnerability-state-v1"}, Context{
		Workspace: root,
		RunID:     "run_current",
		Changed:   changed,
	})
}

func cleanReceipts(t *testing.T, root, repo, slug string) {
	t.Helper()
	writeFixture(t, root, "memory/coverage/"+slug+"-2026-09-30.json", `{
  "repo":"`+repo+`","run_id":"run_current","head_sha":"abc123",
  "hunters":"task","verifier":"task","findings":{"confirmed":0,"needs_validation":0}
}`)
}

func TestVulnerabilityStateAutoSelectedCleanRunPasses(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_current","head_sha":"abc123","findings":0,"channel":"clean"}
]`)
	cleanReceipts(t, root, "example/cli", "example-cli")
	if err := validateAuto(root, "memory/vuln-scanned.json", "memory/coverage/example-cli-2026-09-30.json"); err != nil {
		t.Fatalf("Validate returned %v for a clean auto-selected run", err)
	}
}

func TestVulnerabilityStateAutoSelectedRunChecksItsDraft(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_current","head_sha":"abc123","findings":0,"channel":"clean"}
]`)
	cleanReceipts(t, root, "example/cli", "example-cli")
	writeFixture(t, root, "memory/pending-disclosures/example-cli.md", "---\nrepo: example/cli\nfingerprint: example/cli|client-side|search.go|fetch|terminal\nstatus: pending-operator-send\n---\nbody\n")
	err := validateAuto(root, "memory/pending-disclosures/example-cli.md")
	if err == nil || !strings.Contains(err.Error(), "no current-head ledger row") {
		t.Fatalf("Validate error = %v, want the unbacked draft rejected", err)
	}
}

func TestVulnerabilityStateAutoSelectedDraftWithoutReceiptFails(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/pending-disclosures/example-cli.md", "---\nrepo: example/cli\nstatus: pending-operator-send\n---\nbody\n")
	err := validateAuto(root, "memory/pending-disclosures/example-cli.md")
	if err == nil || !strings.Contains(err.Error(), "without a current-run scan receipt") {
		t.Fatalf("Validate error = %v, want a draft without receipt rejected", err)
	}
}

func TestVulnerabilityStateAutoSelectedLedgerWithoutReceiptFails(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/findings-ledger.json", `[{"repo":"example/cli","head_sha":"abc123","fingerprint":"x","verdict":"confirmed"}]`)
	err := validateAuto(root, "memory/findings-ledger.json")
	if err == nil || !strings.Contains(err.Error(), "ledger was written without") {
		t.Fatalf("Validate error = %v, want a ledger write without receipt rejected", err)
	}
}

func TestVulnerabilityStateAutoSelectedRunWithoutWritesPasses(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"old/repo","run_id":"run_old","head_sha":"fff","findings":0,"channel":"clean"}
]`)
	writeFixture(t, root, "memory/pending-disclosures/old-repo.md", "---\nrepo: old/repo\nstatus: pending-operator-send\n---\nbody\n")
	if err := validateAuto(root); err != nil {
		t.Fatalf("Validate returned %v for a run that wrote nothing", err)
	}
}

func TestVulnerabilityStateAutoSelectedCoverageWithoutHistoryFails(t *testing.T) {
	root := t.TempDir()
	cleanReceipts(t, root, "example/cli", "example-cli")
	err := validateAuto(root, "memory/coverage/example-cli-2026-09-30.json")
	if err == nil || !strings.Contains(err.Error(), "scan history has 0 rows") {
		t.Fatalf("Validate error = %v, want missing history row", err)
	}
}

func TestVulnerabilityStateAutoSelectedRunChecksEveryRepo(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_current","head_sha":"abc123","findings":0,"channel":"clean"},
  {"repo":"foo/bar","run_id":"run_current","head_sha":"def456","findings":0,"channel":"clean"}
]`)
	cleanReceipts(t, root, "example/cli", "example-cli")
	if err := validateAuto(root); err == nil || !strings.Contains(err.Error(), "foo/bar") {
		t.Fatalf("Validate error = %v, want the second repo's missing coverage reported", err)
	}
	writeFixture(t, root, "memory/coverage/foo-bar-2026-09-30.json", `{
  "repo":"foo/bar","run_id":"run_current","head_sha":"def456",
  "hunters":"task","verifier":"task","findings":{"confirmed":0,"needs_validation":0}
}`)
	if err := validateAuto(root); err != nil {
		t.Fatalf("Validate returned %v for two consistent repos", err)
	}
	writeFixture(t, root, "memory/pending-disclosures/foo-bar.md", "---\nrepo: foo/bar\nfingerprint: foo/bar|x|a.go|f|y\nstatus: pending-operator-send\n---\nbody\n")
	if err := validateAuto(root); err == nil || !strings.Contains(err.Error(), "foo/bar") {
		t.Fatalf("Validate error = %v, want the second repo's unbacked draft rejected", err)
	}
}

func TestValidateFailedRunNamesOnlyUnbackedActiveDrafts(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/findings-ledger.json", `[
  {"repo":"example/cli","head_sha":"abc123","fingerprint":"example/cli|a|a.go|f|backed","verdict":"confirmed"},
  {"repo":"example/cli","head_sha":"abc123","fingerprint":"example/cli|a|a.go|f|lead","verdict":"needs_validation"},
  {"repo":"example/cli","head_sha":"old000","fingerprint":"example/cli|a|a.go|f|stale","verdict":"confirmed"}
]`)
	draft := func(name, fp, status, head string) string {
		rel := "memory/pending-disclosures/" + name + ".md"
		writeFixture(t, root, rel, "---\nrepo: example/cli\nfingerprint: "+fp+"\nstatus: "+status+"\n"+head+"---\nbody\n")
		return rel
	}
	changed := []string{
		draft("backed", "example/cli|a|a.go|f|backed", "pending-operator-send", ""),
		draft("lead", "example/cli|a|a.go|f|lead", "needs-validation", ""),
		draft("lead-wrong-verdict", "example/cli|a|a.go|f|backed", "needs-validation", ""),
		draft("stale", "example/cli|a|a.go|f|stale", "pending-operator-send", "head_sha: abc123\n"),
		draft("missing", "example/cli|a|a.go|f|none", "pending-operator-send", ""),
		draft("blank-status", "example/cli|a|a.go|f|none", "", ""),
		draft("sent", "example/cli|a|a.go|f|none", "email-sent", ""),
	}
	writeFixture(t, root, "memory/pending-disclosures/untouched.md", "---\nrepo: example/cli\nstatus: pending-operator-send\n---\nbody\n")

	got, err := ValidateFailedRun([]string{"vulnerability-state-v1"}, Context{Workspace: root, RunID: "run_current", Changed: changed})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"memory/pending-disclosures/lead-wrong-verdict.md",
		"memory/pending-disclosures/stale.md",
		"memory/pending-disclosures/missing.md",
		"memory/pending-disclosures/blank-status.md",
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("unbacked drafts = %v, want %v", got, want)
	}
}

func TestValidateFailedRunIgnoresStateOtherThanDrafts(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/coverage/example-cli-2026-09-30.json", `{"repo":"example/cli","run_id":"run_current","status":"in-progress"}`)
	got, err := ValidateFailedRun([]string{"vulnerability-state-v1"}, Context{
		Workspace: root, RunID: "run_current", Changed: []string{"memory/coverage/example-cli-2026-09-30.json", "memory/vuln-scanned.json"},
	})
	if err != nil || len(got) != 0 {
		t.Fatalf("ValidateFailedRun = %v, %v; want nothing", got, err)
	}
}

// TestValidateFailedRunQuarantinesSCAuditScanHistory reproduces a real
// sc-audit failure through the checks sc-audit actually declares: the run hit its 45m timeout
// with its coverage manifest still "in-progress" and zero contracts reviewed,
// but had already written a memory/vuln-scanned.json row for itself near the
// deadline. Left in place, that row blocked every rescan of the repo for the
// dedup window over an audit that never happened. The row as that run wrote it
// carries no run_id; the skill now stamps one, and both are pulled back.
func TestValidateFailedRunQuarantinesSCAuditScanHistory(t *testing.T) {
	checks := shippedPostRunChecks(t, "examples/crypto/skills/sc-audit/skill.toml")
	const older = `{"repo":"other/repo","scanned_at":"2026-10-01","findings":0,"channel":"clean"}`
	for name, c := range map[string]struct{ row, manifest string }{
		"as that run wrote it": {
			row:      `{"repo":"acme/vault-contracts","scanned_at":"2026-10-21","findings":1,"channel":"skipped"}`,
			manifest: `{"repo":"acme/vault-contracts","status":"in-progress","hunters":"task"}`,
		},
		"stamped with the run": {
			row:      `{"repo":"acme/vault-contracts","run_id":"run_current","scanned_at":"2026-10-21","findings":1,"channel":"skipped"}`,
			manifest: `{"repo":"acme/vault-contracts","run_id":"run_current","status":"in-progress","hunters":"task"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeFixture(t, root, "memory/vuln-scanned.json", "["+older+","+c.row+"]")
			writeFixture(t, root, "memory/coverage/acme-vault-contracts-2026-10-21.json", c.manifest)
			got, err := ValidateFailedRun(checks, Context{
				Workspace: root, RunID: "run_current",
				Changed: []string{"memory/vuln-scanned.json", "memory/coverage/acme-vault-contracts-2026-10-21.json"},
			})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"memory/vuln-scanned.json"}
			if !slices.Equal(got, want) {
				t.Fatalf("ValidateFailedRun = %v, want %v", got, want)
			}
		})
	}
}

// A crash after sc-audit set its manifest complete keeps the row it backs.
func TestValidateFailedRunKeepsSCAuditScanHistoryBackedByACompletedManifest(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[{"repo":"acme/vault-contracts","run_id":"run_current","scanned_at":"2026-10-21","findings":0,"channel":"clean"}]`)
	writeFixture(t, root, "memory/coverage/acme-vault-contracts-2026-10-21.json", `{"repo":"acme/vault-contracts","run_id":"run_current","status":"complete","hunters":"task","verifier":"task"}`)
	got, err := ValidateFailedRun(shippedPostRunChecks(t, "examples/crypto/skills/sc-audit/skill.toml"), Context{
		Workspace: root, RunID: "run_current",
		Changed: []string{"memory/vuln-scanned.json", "memory/coverage/acme-vault-contracts-2026-10-21.json"},
	})
	if err != nil || len(got) != 0 {
		t.Fatalf("ValidateFailedRun = %v, %v; want nothing (manifest completed before the later failure)", got, err)
	}
}

// scAuditTimeout is a run shaped like a real sc-audit failure: cut off by its timeout with its coverage manifest
// still "in-progress", after it had written its history row and staged
// disclosure drafts. One draft has
// its confirmed ledger row behind it; the other was written before (or
// without) its row, so nothing backs it.
func scAuditTimeout(t *testing.T, manifestStatus string) (string, []string) {
	t.Helper()
	root := t.TempDir()
	writeFixture(t, root, "memory/findings-ledger.json", `[
  {"fingerprint":"acme/vault-contracts|access-control|src/Vault.sol|withdraw|missing-owner-check","repo":"acme/vault-contracts","verdict":"confirmed","head_sha":"abc123"}
]`)
	writeFixture(t, root, "memory/pending-disclosures/acme-vault-contracts-backed.md", "---\nchannel: pvr\nrepo: acme/vault-contracts\nfingerprint: acme/vault-contracts|access-control|src/Vault.sol|withdraw|missing-owner-check\nstatus: pending-operator-send\nauto_send: false\n---\nbacked finding\n")
	writeFixture(t, root, "memory/pending-disclosures/acme-vault-contracts-unbacked.md", "---\nchannel: pvr\nrepo: acme/vault-contracts\nfingerprint: acme/vault-contracts|oracle|src/Market.sol|liquidate|stale-price\nstatus: pending-operator-send\nauto_send: false\n---\nunbacked finding\n")
	writeFixture(t, root, "memory/vuln-scanned.json", `[{"repo":"acme/vault-contracts","run_id":"run_current","scanned_at":"2026-10-21","findings":1,"channel":"pending-disclosure"}]`)
	writeFixture(t, root, "memory/coverage/acme-vault-contracts-2026-10-21.json", `{"repo":"acme/vault-contracts","run_id":"run_current","status":"`+manifestStatus+`","hunters":"task","verifier":"task","tools_run":["slither"],"entrypoints_reviewed":0,"entrypoints_total":41,"protocol_types":["perpetuals"]}`)
	return root, []string{
		"memory/findings-ledger.json",
		"memory/pending-disclosures/acme-vault-contracts-backed.md",
		"memory/pending-disclosures/acme-vault-contracts-unbacked.md",
		"memory/coverage/acme-vault-contracts-2026-10-21.json",
		"memory/vuln-scanned.json",
	}
}

// A timed-out sc-audit run faces the same failed-run checks as vuln-scanner
// under the one check sc-audit declares: its active draft with no confirmed
// ledger row is named for quarantine, and its in-progress manifest is marked
// interrupted, so it never reads as a pass still running.
func TestFailedSCAuditRunQuarantinesUnbackedDraftAndInterruptsItsManifest(t *testing.T) {
	checks := shippedPostRunChecks(t, "examples/crypto/skills/sc-audit/skill.toml")
	root, changed := scAuditTimeout(t, "in-progress")
	ctx := Context{Workspace: root, RunID: "run_current", Changed: changed}
	got, err := ValidateFailedRun(checks, ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"memory/pending-disclosures/acme-vault-contracts-unbacked.md", "memory/vuln-scanned.json"}
	if !slices.Equal(got, want) {
		t.Fatalf("ValidateFailedRun = %v, want %v", got, want)
	}
	rewrites := InterruptCoverage(checks, ctx)
	if len(rewrites) != 1 || rewrites[0].Path != "memory/coverage/acme-vault-contracts-2026-10-21.json" {
		t.Fatalf("InterruptCoverage = %+v, want the in-progress manifest", rewrites)
	}
	var m map[string]any
	if err := json.Unmarshal(rewrites[0].To, &m); err != nil {
		t.Fatal(err)
	}
	if m["status"] != CoverageInterrupted || m["coverage_confidence"] != "partial" || m["repo"] != "acme/vault-contracts" || m["entrypoints_total"] != float64(41) || m["hunters"] != "task" {
		t.Fatalf("rewritten manifest = %v", m)
	}
}

// A run that failed after sc-audit set its manifest complete, with every
// active draft backed by a confirmed ledger row and its history row backed by
// that manifest, is left alone.
func TestFailedSCAuditRunAfterACompletedManifestIsLeftAlone(t *testing.T) {
	checks := shippedPostRunChecks(t, "examples/crypto/skills/sc-audit/skill.toml")
	root, changed := scAuditTimeout(t, "complete")
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(changed[2]))); err != nil {
		t.Fatal(err)
	}
	changed = slices.Delete(changed, 2, 3)
	ctx := Context{Workspace: root, RunID: "run_current", Changed: changed}
	if got, err := ValidateFailedRun(checks, ctx); err != nil || len(got) != 0 {
		t.Fatalf("ValidateFailedRun = %v, %v; want nothing", got, err)
	}
	if got := InterruptCoverage(checks, ctx); len(got) != 0 {
		t.Fatalf("InterruptCoverage = %+v, want nothing for a completed manifest", got)
	}
}

// shippedPostRunChecks reads the post-run checks a shipped skill declares, so
// a test exercises the contract the skill really runs under.
func shippedPostRunChecks(t *testing.T, rel string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		PostRunChecks []string `toml:"post_run_checks"`
	}
	if err := toml.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.PostRunChecks) == 0 {
		t.Fatalf("%s declares no post_run_checks", rel)
	}
	return m.PostRunChecks
}

// scannerChecks is the post_run_checks set a repository scanner declares for
// the vulnerability contract.
var scannerChecks = []string{VulnerabilityStateV1, VulnerabilityEvidenceV1, PatternOutcomesV1}

func TestValidateFailedRunKeepsScanHistoryBackedByACompletedManifest(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[{"repo":"example/cli","run_id":"run_current","head_sha":"abc123","scanned_at":"2026-10-21","findings":0,"channel":"clean"}]`)
	writeFixture(t, root, "memory/coverage/example-cli-2026-10-21.json", `{"repo":"example/cli","run_id":"run_current","status":"complete"}`)
	got, err := ValidateFailedRun([]string{"vulnerability-state-v1"}, Context{
		Workspace: root, RunID: "run_current",
		Changed: []string{"memory/vuln-scanned.json", "memory/coverage/example-cli-2026-10-21.json"},
	})
	if err != nil || len(got) != 0 {
		t.Fatalf("ValidateFailedRun = %v, %v; want nothing (manifest completed before the later failure)", got, err)
	}
}

func TestValidateFailedRunQuarantinesScanHistoryWithNoManifestAtAll(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[{"repo":"example/cli","run_id":"run_current","head_sha":"abc123","scanned_at":"2026-10-21","findings":0,"channel":"clean"}]`)
	got, err := ValidateFailedRun([]string{"vulnerability-state-v1"}, Context{
		Workspace: root, RunID: "run_current", Changed: []string{"memory/vuln-scanned.json"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"memory/vuln-scanned.json"}
	if !slices.Equal(got, want) {
		t.Fatalf("ValidateFailedRun = %v, want %v", got, want)
	}
}

// A timeout can cut the ledger off mid-write. The rows before the damage still
// back their drafts, every other changed draft is named for quarantine, and the
// damage is reported rather than swallowed.
func TestValidateFailedRunSurvivesAHalfWrittenLedger(t *testing.T) {
	for name, ledger := range map[string]string{
		"cut off mid-row":   `[{"repo":"example/cli","fingerprint":"fp|backed","verdict":"confirmed"},{"repo":"example/cli","fingerp`,
		"cut off after row": `[{"repo":"example/cli","fingerprint":"fp|backed","verdict":"confirmed"},`,
		"empty file":        ``,
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeFixture(t, root, "memory/findings-ledger.json", ledger)
			writeFixture(t, root, "memory/pending-disclosures/backed.md", "---\nrepo: example/cli\nfingerprint: fp|backed\nstatus: pending-operator-send\n---\nbody\n")
			writeFixture(t, root, "memory/pending-disclosures/lost.md", "---\nrepo: example/cli\nfingerprint: fp|lost\nstatus: pending-operator-send\n---\nbody\n")
			got, err := ValidateFailedRun([]string{"vulnerability-state-v1"}, Context{
				Workspace: root, RunID: "run_current",
				Changed: []string{"memory/findings-ledger.json", "memory/pending-disclosures/backed.md", "memory/pending-disclosures/lost.md"},
			})
			if err == nil || !strings.Contains(err.Error(), "findings ledger") {
				t.Fatalf("err = %v, want the damaged ledger reported", err)
			}
			want := []string{"memory/pending-disclosures/lost.md"}
			if name == "empty file" {
				want = []string{"memory/pending-disclosures/backed.md", "memory/pending-disclosures/lost.md"}
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Fatalf("unbacked drafts = %v, want %v", got, want)
			}
		})
	}
}

// A ledger the timeout cut off must not stop the history check: the
// unbacked draft and the unbacked history row are both named, and the damage
// is still reported.
func TestValidateFailedRunChecksScanHistoryBesideADamagedLedger(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/findings-ledger.json", `[{"repo":"example/cli","fingerp`)
	writeFixture(t, root, "memory/pending-disclosures/lost.md", "---\nrepo: example/cli\nfingerprint: fp|lost\nstatus: pending-operator-send\n---\nbody\n")
	writeFixture(t, root, "memory/vuln-scanned.json", `[{"repo":"example/cli","run_id":"run_current","head_sha":"abc123","scanned_at":"2026-10-21","findings":1,"channel":"pending-disclosure"}]`)
	writeFixture(t, root, "memory/coverage/example-cli-2026-10-21.json", `{"repo":"example/cli","run_id":"run_current","status":"in-progress"}`)
	got, err := ValidateFailedRun(scannerChecks, Context{
		Workspace: root, RunID: "run_current",
		Changed: []string{
			"memory/findings-ledger.json", "memory/pending-disclosures/lost.md",
			"memory/vuln-scanned.json", "memory/coverage/example-cli-2026-10-21.json",
		},
	})
	if err == nil || !strings.Contains(err.Error(), "findings ledger") {
		t.Fatalf("err = %v, want the damaged ledger reported", err)
	}
	want := []string{"memory/pending-disclosures/lost.md", "memory/vuln-scanned.json"}
	if !slices.Equal(got, want) {
		t.Fatalf("ValidateFailedRun = %v, want %v", got, want)
	}
}

// A history file the timeout cut off mid-write is the failed run's own
// damage: it is restored rather than left to break the next run's read, and
// the damage is reported.
func TestValidateFailedRunQuarantinesATruncatedScanHistory(t *testing.T) {
	for name, checks := range map[string][]string{
		"vuln-scanner": scannerChecks,
		"sc-audit":     shippedPostRunChecks(t, "examples/crypto/skills/sc-audit/skill.toml"),
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeFixture(t, root, "memory/vuln-scanned.json", `[{"repo":"example/cli","run_id":"run_old","findings":0,"channel":"clean"},{"repo":"example/cli","run_`)
			got, err := ValidateFailedRun(checks, Context{
				Workspace: root, RunID: "run_current", Changed: []string{"memory/vuln-scanned.json"},
			})
			if err == nil || !strings.Contains(err.Error(), "scan history") {
				t.Fatalf("err = %v, want the damaged history reported", err)
			}
			want := []string{"memory/vuln-scanned.json"}
			if !slices.Equal(got, want) {
				t.Fatalf("ValidateFailedRun = %v, want %v", got, want)
			}
		})
	}
}

func writeFixture(t *testing.T, root, rel, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// reviewFixture is a consistent pass at abc123 whose coverage manifest carries
// the given extra fields and needsValidation staged findings.
func reviewFixture(t *testing.T, extra string, needsValidation int) string {
	t.Helper()
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_current","head_sha":"abc123","findings":0,"channel":"clean"}
]`)
	writeFixture(t, root, "memory/coverage/example-cli-2026-09-30.json", `{
  "repo":"example/cli","run_id":"run_current","head_sha":"abc123",`+extra+`
  "findings":{"confirmed":0,"needs_validation":`+strconv.Itoa(needsValidation)+`}
}`)
	if needsValidation > 0 {
		writeFixture(t, root, "memory/findings-ledger.json", `[
  {"repo":"example/cli","head_sha":"abc123","fingerprint":"example/cli|client-side|search.go|fetch|terminal","verdict":"needs_validation"}
]`)
	}
	return root
}

func validateWithCalls(root string, calls map[string]int) error {
	return Validate([]string{"vulnerability-state-v1"}, Context{
		Workspace: root,
		RunID:     "run_current",
		Var:       "example/cli",
		ToolCalls: calls,
	})
}

// #380: the run that opened the issue recorded `hunters: self` and
// `verifier: self` beside a clean result. A self-review written up as a
// complete pass is a degraded audit, whatever the trace shows.
func TestVulnerabilityStateRejectsSelfReviewManifest(t *testing.T) {
	cases := map[string]string{
		"self hunters":     `"hunters":"self","verifier":"task",`,
		"self verifier":    `"hunters":"task","verifier":"self",`,
		"self-review text": `"hunters":"task","verifier":"Self-review (task unavailable)",`,
	}
	for name, extra := range cases {
		t.Run(name, func(t *testing.T) {
			err := validateWithCalls(reviewFixture(t, extra, 0), map[string]int{"task": 3})
			if err == nil || !strings.Contains(err.Error(), "self-review is not an independent audit") {
				t.Fatalf("Validate error = %v, want the self-review rejected", err)
			}
		})
	}
}

func TestVulnerabilityStateAcceptsTaskReviewManifest(t *testing.T) {
	for name, extra := range map[string]string{
		"task":       `"hunters":"task","verifier":"task",`,
		"other text": `"hunters":"task (7 hunters)","verifier":"task",`,
	} {
		t.Run(name, func(t *testing.T) {
			if err := validateWithCalls(reviewFixture(t, extra, 0), map[string]int{"task": 1}); err != nil {
				t.Fatalf("Validate returned %v for a clean pass reviewed by task sub-agents", err)
			}
		})
	}
}

// A staged finding is a step 6 verifier verdict, and verifiers run as task
// calls after the hunter batch. One completed task call is the hunter batch
// alone, so a finding beside it was judged by the scanner itself.
func TestVulnerabilityStateRequiresVerifierCallForFindings(t *testing.T) {
	const manifest = `"hunters":"task","verifier":"task",`
	err := validateWithCalls(reviewFixture(t, manifest, 1), map[string]int{"task": 1, "bash": 9})
	if err == nil || !strings.Contains(err.Error(), "needs a fresh-context verifier call") {
		t.Fatalf("Validate error = %v, want the unverified finding rejected", err)
	}
	if err := validateWithCalls(reviewFixture(t, manifest, 1), map[string]int{"task": 2}); err != nil {
		t.Fatalf("Validate returned %v for a finding with a verifier call", err)
	}
	// A clean pass launches no verifier: the hunter batch alone is enough.
	if err := validateWithCalls(reviewFixture(t, manifest, 0), map[string]int{"task": 1}); err != nil {
		t.Fatalf("Validate returned %v for a clean pass with only the hunter batch", err)
	}
	// No trace, no trace-based check.
	if err := validateWithCalls(reviewFixture(t, manifest, 1), nil); err != nil {
		t.Fatalf("Validate returned %v with no trace to check", err)
	}
}

// Fail closed: a pass that scanned must say who hunted and who verified. A
// manifest that leaves either out, or writes it as something other than a
// name, claims an independent review it does not show.
func TestVulnerabilityStateRejectsMissingReviewFields(t *testing.T) {
	cases := map[string]string{
		"both absent":      ``,
		"hunters absent":   `"verifier":"task",`,
		"verifier absent":  `"hunters":"task",`,
		"verifier null":    `"hunters":"task","verifier":null,`,
		"verifier empty":   `"hunters":"task","verifier":" ",`,
		"hunters non-name": `"hunters":{"mode":"task"},"verifier":"task",`,
	}
	for name, extra := range cases {
		t.Run(name, func(t *testing.T) {
			err := validateWithCalls(reviewFixture(t, extra, 0), map[string]int{"task": 3})
			if err == nil || !strings.Contains(err.Error(), "coverage is missing") {
				t.Fatalf("Validate error = %v, want the missing review field rejected", err)
			}
		})
	}
}

// A skip scanned nothing and has no manifest, so it is never asked who
// reviewed it.
func TestVulnerabilityStateSkipNeedsNoReviewFields(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_current","findings":0,"channel":"skipped"}
]`)
	if err := validateWithCalls(root, map[string]int{}); err != nil {
		t.Fatalf("Validate returned %v for a skip row with no manifest", err)
	}
}

// A draft and its ledger row written with different case are one fingerprint:
// the skills define it lowercase, and a model may keep the symbol's case in
// one of the two.
func TestVulnerabilityStateMatchesFingerprintAcrossCase(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/vuln-scanned.json", `[
  {"repo":"example/cli","run_id":"run_current","head_sha":"abc123","findings":1,"channel":"pending-disclosure"}
]`)
	writeFixture(t, root, "memory/coverage/example-cli-2026-09-30.json", `{
  "repo":"example/cli","run_id":"run_current","head_sha":"abc123",
  "hunters":"task","verifier":"task","findings":{"confirmed":1,"needs_validation":0}
}`)
	writeFixture(t, root, "memory/findings-ledger.json", `[
  {"fingerprint":"example/cli|client-side|search.go|fetchresults|terminal","repo":"example/cli","head_sha":"abc123","verdict":"confirmed"}
]`)
	writeFixture(t, root, "memory/pending-disclosures/example-cli.md", "---\nrepo: example/cli\nhead_sha: abc123\nfingerprint: example/cli|client-side|search.go|FetchResults|terminal\nstatus: pending-operator-decision\n---\nbody\n")
	if err := validateAuto(root, "memory/vuln-scanned.json", "memory/coverage/example-cli-2026-09-30.json", "memory/findings-ledger.json", "memory/pending-disclosures/example-cli.md"); err != nil {
		t.Fatalf("Validate returned %v, want the cased draft matched to its ledger row", err)
	}
}
