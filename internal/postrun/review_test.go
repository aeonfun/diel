package postrun

import (
	"strings"
	"testing"
)

const localManifest = "output/sc-audit/scratch/run_20261018T003340Z_sc-audit_5e2794/coverage.json"

func validateReview(root string, changed ...string) error {
	return Validate([]string{IndependentReviewV1}, Context{Workspace: root, RunID: "run_20261018T003340Z_sc-audit_5e2794", Changed: changed})
}

// sc-audit's fallback recorded `hunters: self` / `verifier: self` and finished
// as a complete audit (#380's sibling). Any manifest the run wrote that does
// not name task sub-agents for both, or leaves either out, fails the run.
func TestIndependentReviewRejectsSelfOrMissingReviewer(t *testing.T) {
	cases := map[string]struct{ body, want string }{
		"self hunters":     {`{"hunters":"self","verifier":"task"}`, `hunters "self"`},
		"self verifier":    {`{"hunters":"task","verifier":"self"}`, `verifier "self"`},
		"self-review text": {`{"hunters":"task","verifier":"Self-refuted, task unavailable"}`, "self-review is not an independent audit"},
		"both absent":      {`{"status":"complete"}`, "missing hunters"},
		"verifier absent":  {`{"hunters":"task"}`, "missing verifier"},
		"verifier null":    {`{"hunters":"task","verifier":null}`, "missing verifier"},
		"verifier blank":   {`{"hunters":"task","verifier":" "}`, "missing verifier"},
		"hunters non-name": {`{"hunters":["task"],"verifier":"task"}`, "missing hunters"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeFixture(t, root, localManifest, c.body)
			err := validateReview(root, localManifest)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Validate error = %v, want %q", err, c.want)
			}
		})
	}
}

func TestIndependentReviewAcceptsTaskReviewers(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/coverage/acme-vault-2026-10-07.json", `{"status":"complete","hunters":"task","verifier":"task"}`)
	writeFixture(t, root, localManifest, `{"hunters":"task (7 lenses)","verifier":"task"}`)
	if err := validateReview(root, "memory/coverage/acme-vault-2026-10-07.json", localManifest, "memory/logs/2026-10-07.md"); err != nil {
		t.Fatalf("Validate returned %v for manifests reviewed by task sub-agents", err)
	}
}

// A completed audit run hunted (required_tool_work proved it), so it must
// leave a manifest to hold up. Only manifest paths count: a coverage.json
// inside a copied target tree is the target's file, not the run's receipt.
func TestIndependentReviewRequiresAManifest(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "output/sc-audit/scratch/vault/coverage.json", `{"hunters":"self"}`)
	writeFixture(t, root, "memory/coverage/nested/old.json", `{"hunters":"self"}`)
	err := validateReview(root, "output/sc-audit/scratch/vault/coverage.json", "memory/coverage/nested/old.json", "output/sc-audit/latest.md")
	if err == nil || !strings.Contains(err.Error(), "wrote no coverage manifest") {
		t.Fatalf("Validate error = %v, want the missing manifest named", err)
	}
}

func TestIndependentReviewRejectsAnotherRunManifest(t *testing.T) {
	root := t.TempDir()
	old := "output/sc-audit/scratch/run_20261017T003340Z_sc-audit_abc123/coverage.json"
	writeFixture(t, root, old, `{"hunters":"task","verifier":"task"}`)
	if err := validateReview(root, old); err == nil || !strings.Contains(err.Error(), "wrote no coverage manifest") {
		t.Fatalf("Validate error = %v, want current-run manifest requirement", err)
	}
}

// Only what this run wrote is its claim. An earlier run's manifest on disk,
// even a degraded one, is not re-judged.
func TestIndependentReviewIgnoresManifestsTheRunDidNotWrite(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "memory/coverage/old-2026-09-01.json", `{"hunters":"self","verifier":"self"}`)
	writeFixture(t, root, "memory/coverage/new-2026-10-07.json", `{"hunters":"task","verifier":"task"}`)
	if err := validateReview(root, "memory/coverage/new-2026-10-07.json"); err != nil {
		t.Fatalf("Validate returned %v, judged a manifest this run did not write", err)
	}
}

func TestIndependentReviewIsAKnownCheck(t *testing.T) {
	if !Valid(IndependentReviewV1) {
		t.Fatalf("%s is not a valid post-run check", IndependentReviewV1)
	}
	// It needs no receipts kept, and a failed run that changed nothing has
	// nothing to pull back.
	if got := ReceiptPaths([]string{IndependentReviewV1}); len(got) != 0 {
		t.Fatalf("receipts = %v, want none", got)
	}
	if got, err := ValidateFailedRun([]string{IndependentReviewV1}, Context{}); err != nil || len(got) != 0 {
		t.Fatalf("failed-run check = %v, %v; want nothing", got, err)
	}
}
