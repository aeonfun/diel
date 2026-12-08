package postrun

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

type scannerEvidence struct {
	Status       string `json:"status"`
	Reason       string `json:"reason"`
	EvidencePath string `json:"evidence_path"`
	Disposition  string `json:"disposition"`
}

type verificationEvidence struct {
	Methodology     string             `json:"methodology"`
	HardeningClaims *[]hardeningReview `json:"hardening_claims"`
}

type hardeningReview struct {
	Claim        string `json:"claim"`
	CodeEvidence string `json:"code_evidence"`
	Verdict      string `json:"verdict"`
}

type durableScannerReceipt struct {
	Scanner         string `json:"scanner"`
	Repo            string `json:"repo"`
	HeadSHA         string `json:"head_sha"`
	Status          string `json:"status"`
	ExitCode        *int   `json:"exit_code"`
	OutputValid     *bool  `json:"output_valid"`
	Vulnerabilities *int   `json:"vulnerabilities"`
	Findings        *int   `json:"findings"`
	NoPackages      bool   `json:"no_packages"`
}

var mandatoryScannerEvidence = []string{"semgrep", "trufflehog_filesystem", "trufflehog_git", "osv_scanner"}

// validateShadowEvidence holds a shadow run to the one artifact it is meant to
// leave: a shadow-*.md comparison report under the skill's output. A shadow run
// keeps no coverage manifest, history or ledger, so that report is its evidence.
func validateShadowEvidence(ctx Context, skill string) error {
	prefix := "output/" + skill + "/shadow-"
	for _, p := range ctx.Changed {
		if strings.HasPrefix(p, prefix) && strings.HasSuffix(p, ".md") {
			return nil
		}
	}
	return fmt.Errorf("shadow run wrote no %s*.md comparison report", prefix)
}

func validateVulnerabilityEvidence(ctx Context) error {
	if ctx.RunID == "" {
		return errors.New("current run id is empty")
	}
	// Receipts, the shadow report and the task labels are all keyed on the
	// skill's own name: output/<skill>/... and <skill>:hunt / <skill>:verify.
	skill, err := runSkill(ctx)
	if err != nil {
		return err
	}
	// An offline target (local:<path> or fixture:<name>) is a drill or a bundled
	// regression fixture: it runs stage-only on a trivial planted tree, often
	// timeboxed, so it does not complete the full mandatory-scanner and
	// independent-verifier evidence cycle - and its result is never disclosed or
	// trusted as an audit, so that evidence is not required. Exempt it, matching
	// validateVulnerabilityState's offline short-circuit.
	if rawTarget, err := vulnerabilityTarget(ctx.Var); err == nil {
		if isOfflineTarget(rawTarget) {
			return nil
		}
		// A shadow run disables every write a real pass records its evidence
		// through (the coverage manifest included), and keeps only its private
		// comparison report. Hold it to that report instead of the scanner and
		// verifier cycle, so the evidence check does not fail the run and bury the
		// report in the rollback.
		if strings.HasPrefix(rawTarget, shadowPrefix) {
			return validateShadowEvidence(ctx, skill)
		}
	}
	coverage, err := readRunCoverage(ctx.Workspace, ctx.RunID)
	if err != nil {
		return err
	}
	if len(coverage) == 0 {
		return errors.New("the run wrote no current-run coverage manifest")
	}
	for _, record := range coverage {
		if err := validateCoverageEvidence(ctx, record); err != nil {
			return fmt.Errorf("coverage for %s: %w", record.Repo, err)
		}
	}
	return validateAuditTaskStages(skill, ctx.TaskCalls)
}

func validateCoverageEvidence(ctx Context, record coverageRecord) error {
	if record.Status != "complete" {
		return fmt.Errorf("status is %q, want complete", record.Status)
	}
	tools, err := decodeToolsResults(record.ToolsResults)
	if err != nil {
		return err
	}
	for _, name := range mandatoryScannerEvidence {
		tool, ok := tools[name]
		if !ok {
			return fmt.Errorf("missing mandatory scanner result %s", name)
		}
		if tool.Status != "ran" {
			return fmt.Errorf("mandatory scanner %s status is %q: a failed or unavailable required scanner cannot support a successful audit", name, tool.Status)
		}
		receipt, err := validateDurableScannerReceipt(ctx, name, tool.EvidencePath, record.Repo, record.HeadSHA)
		if err != nil {
			return err
		}
		count, err := mandatoryScannerFindingCount(name, receipt)
		if err != nil {
			return err
		}
		if count > 0 && (!validScannerDisposition(tool.Disposition) || strings.TrimSpace(tool.Reason) == "") {
			return fmt.Errorf("mandatory scanner %s found %d item(s) but lacks a triaged disposition and reason", name, count)
		}
	}
	deepsec, ok := tools["deepsec"]
	if !ok && len(record.Deepsec) > 0 {
		fallback, err := decodeToolEntry(record.Deepsec)
		if err != nil {
			return fmt.Errorf("deepsec recorded outside tools_results: %w", err)
		}
		deepsec, ok = fallback, true
	}
	if !ok {
		return errors.New("missing deepsec result; unavailable optional tools must be recorded explicitly")
	}
	switch deepsec.Status {
	case "ran":
		if _, err := validateDurableScannerReceipt(ctx, "deepsec", deepsec.EvidencePath, record.Repo, record.HeadSHA); err != nil {
			return err
		}
	case "partial", "skipped":
		if strings.TrimSpace(deepsec.Reason) == "" {
			return fmt.Errorf("deepsec status %q is missing a reason", deepsec.Status)
		}
	default:
		return fmt.Errorf("deepsec status %q is not ran, partial, or skipped", deepsec.Status)
	}
	var verification verificationEvidence
	if len(record.Verification) > 0 && json.Unmarshal(record.Verification, &verification) != nil {
		return errors.New("verification is not an object with methodology and hardening_claims")
	}
	if strings.TrimSpace(verification.Methodology) == "" {
		return errors.New("independent verifier methodology is missing")
	}
	if verification.HardeningClaims == nil {
		return errors.New("independent verifier hardening_claims review is missing")
	}
	for i, claim := range *verification.HardeningClaims {
		if strings.TrimSpace(claim.Claim) == "" || strings.TrimSpace(claim.CodeEvidence) == "" {
			return fmt.Errorf("hardening claim %d is missing the claim or code evidence", i+1)
		}
		if claim.Verdict != "supported" && claim.Verdict != "rejected" {
			return fmt.Errorf("hardening claim %d verdict is %q, want supported or rejected", i+1, claim.Verdict)
		}
	}
	return nil
}

// decodeToolsResults reads tools_results one tool at a time so a bad entry is
// named. A string entry is the older one-line form the skill wrote, such as
// "skipped (no credentials)": its first word is the status and the rest, less
// the parentheses, the reason.
func decodeToolsResults(raw json.RawMessage) (map[string]scannerEvidence, error) {
	var fields map[string]json.RawMessage
	if len(raw) > 0 && json.Unmarshal(raw, &fields) != nil {
		return nil, errors.New("tools_results is not an object keyed by tool name")
	}
	tools := make(map[string]scannerEvidence, len(fields))
	for name, value := range fields {
		tool, err := decodeToolEntry(value)
		if err != nil {
			return nil, fmt.Errorf("tools_results.%s %w", name, err)
		}
		tools[name] = tool
	}
	return tools, nil
}

// decodeToolEntry decodes one tools_results value, object or legacy status
// string alike. Shared by decodeToolsResults and the deepsec sibling
// fallback, so both read the same two shapes the same way.
func decodeToolEntry(value json.RawMessage) (scannerEvidence, error) {
	var tool scannerEvidence
	var line string
	if json.Unmarshal(value, &line) == nil {
		status, reason, _ := strings.Cut(strings.TrimSpace(line), " ")
		reason = strings.TrimSpace(reason)
		if strings.HasPrefix(reason, "(") && strings.HasSuffix(reason, ")") {
			reason = reason[1 : len(reason)-1]
		}
		return scannerEvidence{Status: status, Reason: reason}, nil
	}
	if json.Unmarshal(value, &tool) != nil {
		return tool, errors.New("is neither an object nor a status string")
	}
	return tool, nil
}

func mandatoryScannerFindingCount(scanner string, receipt durableScannerReceipt) (int, error) {
	var count *int
	if scanner == "osv_scanner" {
		count = receipt.Vulnerabilities
	} else {
		count = receipt.Findings
	}
	if count == nil || *count < 0 {
		return 0, fmt.Errorf("scanner %s evidence is missing a valid parsed finding count", scanner)
	}
	return *count, nil
}

func validScannerDisposition(disposition string) bool {
	switch disposition {
	case "triaged-confirmed", "triaged-rejected", "triaged-known", "triaged-excluded":
		return true
	default:
		return false
	}
}

// validateAuditTaskStages needs a hunter batch in which at least two hunters
// completed (a refused or failed hunter leaves its class unhunted, which the
// coverage manifest records) and, after it, a verifier call whose every child
// completed.
func validateAuditTaskStages(skill string, calls []TaskCall) error {
	hunt, verify := skill+":hunt", skill+":verify"
	hunter := -1
	var short *TaskCall
	for i, call := range calls {
		if !taskStage(call.Context, hunt) {
			continue
		}
		if call.Batch >= 2 {
			hunter = i
			break
		}
		if short == nil {
			short = &calls[i]
		}
	}
	if hunter < 0 {
		if short != nil && short.Failed > 0 {
			return fmt.Errorf("hunter task context %q completed %d of %d sub-agents (%d failed or refused); at least two must complete", hunt, short.Batch, short.Batch+short.Failed, short.Failed)
		}
		return fmt.Errorf("missing completed hunter task context %q with at least two sub-agents", hunt)
	}
	for _, call := range calls[hunter+1:] {
		if taskStage(call.Context, verify) && call.Batch >= 1 && call.Failed == 0 {
			return nil
		}
	}
	return fmt.Errorf("missing completed independent verifier task context %q after the hunter batch", verify)
}

func taskStage(context, stage string) bool {
	context = strings.TrimSpace(context)
	return context == stage || strings.HasPrefix(context, stage+"\n") || strings.HasPrefix(context, stage+"\r\n")
}

func validateDurableScannerReceipt(ctx Context, scanner, rel, repo, headSHA string) (durableScannerReceipt, error) {
	var receipt durableScannerReceipt
	rel = strings.TrimSpace(filepath.ToSlash(rel))
	skill, err := runSkill(ctx)
	if err != nil {
		return receipt, err
	}
	prefix := "output/" + skill + "/evidence/" + ctx.RunID + "/"
	if rel == "" || path.Clean(rel) != rel || !strings.HasPrefix(rel, prefix) {
		return receipt, fmt.Errorf("scanner %s evidence_path %q must be under %s", scanner, rel, prefix)
	}
	if !slices.Contains(ctx.Changed, rel) {
		return receipt, fmt.Errorf("scanner %s evidence %s was not written by this run", scanner, rel)
	}
	b, info, err := readRegular(filepath.Join(ctx.Workspace, filepath.FromSlash(rel)))
	if err != nil {
		return receipt, fmt.Errorf("scanner %s evidence %s: %w", scanner, rel, err)
	}
	if info.Size() > 1<<20 {
		return receipt, fmt.Errorf("scanner %s evidence %s exceeds 1 MiB", scanner, rel)
	}
	if err := json.Unmarshal(b, &receipt); err != nil {
		return receipt, fmt.Errorf("scanner %s evidence %s is not JSON: %w", scanner, rel, err)
	}
	if receipt.Scanner != scanner || receipt.Status != "ran" {
		return receipt, fmt.Errorf("scanner %s evidence says scanner=%q status=%q", scanner, receipt.Scanner, receipt.Status)
	}
	if receipt.Repo != repo || receipt.HeadSHA != headSHA || strings.TrimSpace(repo) == "" || strings.TrimSpace(headSHA) == "" {
		return receipt, fmt.Errorf("scanner %s evidence is bound to repo=%q head_sha=%q, want repo=%q head_sha=%q", scanner, receipt.Repo, receipt.HeadSHA, repo, headSHA)
	}
	if receipt.ExitCode == nil || receipt.OutputValid == nil || !*receipt.OutputValid {
		return receipt, fmt.Errorf("scanner %s evidence is missing a successful exit/output validation", scanner)
	}
	if scanner == "osv_scanner" {
		// osv-scanner exits 1 when it found vulnerabilities and 128 when the
		// repo has no packages to scan, which is a clean result.
		code, vulns := *receipt.ExitCode, receipt.Vulnerabilities
		found := code == 1 && vulns != nil && *vulns > 0
		noPackages := code == 128 && receipt.NoPackages && vulns != nil && *vulns == 0
		if code != 0 && !found && !noPackages {
			return receipt, fmt.Errorf("scanner %s evidence has unsupported exit %d", scanner, code)
		}
	} else if *receipt.ExitCode != 0 {
		return receipt, fmt.Errorf("scanner %s evidence has nonzero exit %d", scanner, *receipt.ExitCode)
	}
	return receipt, nil
}

func readRegular(name string) ([]byte, os.FileInfo, error) {
	info, err := os.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, info, errors.New("not a regular file")
	}
	b, err := os.ReadFile(name)
	return b, info, err
}
