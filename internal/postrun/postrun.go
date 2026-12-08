// Package postrun validates durable state contracts after an agent exits but
// before Aeon Next accepts, delivers, or publishes its result.
package postrun

import (
	"errors"
	"fmt"
	"slices"
)

const VulnerabilityStateV1 = "vulnerability-state-v1"

// VulnerabilityEvidenceV1 holds a scanner skill's completed-pass evidence to a
// stricter contract than its cross-file state reconciliation: mandatory
// scanners have durable receipts, optional scanners say why they were skipped,
// and the trace contains a hunter batch followed by an independent review.
const VulnerabilityEvidenceV1 = "vulnerability-evidence-v1"

// IndependentReviewV1 holds an audit skill to its fresh-context contract: every
// coverage manifest the run wrote must name task sub-agents as its hunters and
// verifier, never a self-review.
const IndependentReviewV1 = "independent-review-v1"

type Context struct {
	Workspace string
	RunID     string
	Var       string
	// Skill names the skill the run ran. InterruptCoverage records it as the
	// owner of each manifest it rewrites; empty leaves the owner as written.
	Skill string
	// Changed lists the workspace-relative, slash-separated paths this run
	// created or modified and was allowed to.
	Changed []string
	// ToolCalls counts, per traced tool name, the calls the run completed
	// successfully: ended, not errored, not backgrounded. It counts calls, not
	// the sub-agents a batching call launched. nil means the caller has no trace
	// and the trace-based checks are skipped.
	ToolCalls map[string]int
	// TaskCalls is the ordered, successfully completed task work recovered from
	// the omp trace. The context labels are part of an audit skill's contract;
	// they keep a patch reviewer or an unrelated sub-agent from standing in for
	// the required hunter and verifier stages.
	TaskCalls []TaskCall
}

// TaskCall is one completed task call: Batch counts the children that
// completed successfully, Failed the ones that ended nonzero (a refusal, a
// crash). A call whose per-child results are missing is never a TaskCall.
type TaskCall struct {
	Context string
	Batch   int
	Failed  int
}

func Valid(name string) bool {
	return name == VulnerabilityStateV1 || name == VulnerabilityEvidenceV1 || name == IndependentReviewV1 || name == InvestigationReceiptV1 || name == PatternOutcomesV1
}

func Validate(names []string, ctx Context) error {
	for _, name := range names {
		switch name {
		case VulnerabilityStateV1:
			if err := validateVulnerabilityState(ctx); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		case VulnerabilityEvidenceV1:
			if err := validateVulnerabilityEvidence(ctx); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		case IndependentReviewV1:
			if err := validateIndependentReview(ctx); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		case InvestigationReceiptV1:
			if err := validateInvestigationReceipt(ctx); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		case PatternOutcomesV1:
			// Enforced by UnbackedPatternPaths as a per-path quarantine, so a bad
			// outcome log never rolls back the scan it rode on. Nothing to do here.
		default:
			return fmt.Errorf("unknown post-run check %q", name)
		}
	}
	return nil
}

// RequiredWritePaths returns the durable state a post-run contract must be
// able to inspect. The runner checks these paths before invoking omp. This is
// intentionally not an implicit grant: pack permissions remain operator-owned,
// but a stale or narrowed instance now fails before a scan instead of reverting
// its receipts after the work and leaving a misleading result behind.
func RequiredWritePaths(names []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(paths ...string) {
		for _, p := range paths {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	for _, name := range names {
		switch name {
		case VulnerabilityStateV1:
			add("memory/vuln-scanned.json", "memory/coverage", "memory/findings-ledger.json", "memory/pending-disclosures")
		case VulnerabilityEvidenceV1:
			add("memory/vuln-scanned.json", "memory/coverage", "memory/threat-models", "memory/findings-ledger.json", "memory/pending-disclosures")
		}
	}
	return out
}

// failedRunState reports whether a check's skill writes the audit state a
// failed run is checked for: disclosure drafts backed by the findings ledger,
// the scan history, and coverage manifests left "in-progress". A scanner skill
// declares vulnerability-state-v1; sc-audit declares only
// independent-review-v1 but writes the same files.
func failedRunState(name string) bool {
	return name == VulnerabilityStateV1 || name == IndependentReviewV1
}

// ValidateFailedRun is the reduced check for a run that failed or timed out
// before it could write its receipts. It does not require a history row or a
// manifest and it never asks for the run's state to be rolled back: it only
// names the disclosure drafts an audit run left active without a ledger row
// behind them, plus the scan-history file when the run changed it with no
// completed coverage manifest behind its row, as workspace-relative paths for
// the caller to quarantine one by one. It runs once per run, under the first
// check that names audit state. Both checks always run, and any problem either
// reports is joined into the error beside the paths.
func ValidateFailedRun(names []string, ctx Context) ([]string, error) {
	i := slices.IndexFunc(names, failedRunState)
	if i < 0 {
		return nil, nil
	}
	name := names[i]
	var out []string
	var errs []error
	// Paths come back even with an error (a ledger cut off mid-write), so the
	// drafts it could not back are still quarantined.
	paths, err := unbackedDrafts(ctx)
	out = append(out, paths...)
	if err != nil {
		errs = append(errs, fmt.Errorf("%s: %w", name, err))
	}
	paths, err = unbackedScanHistory(ctx)
	out = append(out, paths...)
	if err != nil {
		errs = append(errs, fmt.Errorf("%s: %w", name, err))
	}
	return out, errors.Join(errs...)
}

// ReceiptPaths lists the workspace-relative files that record actions the
// checks' skills cannot undo. A rollback after a failed check must leave them
// in place, or the next run would repeat the action. memory/vuln-scanned.json
// is deliberately not one: it is the scanner's own progress, not a receipt of
// an external action, and keeping it after a rolled-back run would mark a repo
// scanned whose findings were discarded, so it would never be rescanned. A
// rescan is cheaper than a missed finding.
func ReceiptPaths(names []string) []string {
	var out []string
	for _, name := range names {
		if name == VulnerabilityStateV1 {
			out = append(out, "memory/pvr-log.json", "memory/email-log.json")
		}
	}
	return out
}
