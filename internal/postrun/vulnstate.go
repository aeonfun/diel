package postrun

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/aeonfun/aeon-next/internal/repotarget"
)

type scanHistoryRow struct {
	Repo     string `json:"repo"`
	RunID    string `json:"run_id"`
	HeadSHA  string `json:"head_sha"`
	Findings int    `json:"findings"`
	Channel  string `json:"channel"`
}

type coverageRecord struct {
	Repo     string           `json:"repo"`
	RunID    string           `json:"run_id"`
	HeadSHA  string           `json:"head_sha"`
	Status   string           `json:"status"`
	Findings *coverageSummary `json:"findings"`
	// ToolsResults and Verification are decoded by the evidence check; raw
	// so a malformed value is reported there by name rather than making the
	// whole manifest unreadable to every check.
	ToolsResults json.RawMessage `json:"tools_results"`
	Verification json.RawMessage `json:"verification"`
	// Hunters and Verifier name who did steps 4 and 6. The skill records
	// "task"; raw so a missing or non-string value is reported by name rather
	// than making the whole manifest unreadable.
	Hunters  json.RawMessage `json:"hunters"`
	Verifier json.RawMessage `json:"verifier"`
	// Deepsec is a sibling fallback for a model that recorded the skip at
	// the manifest's top level instead of under tools_results.deepsec, the
	// placement the mandatory scanners use. Read only when tools_results
	// has no deepsec key of its own.
	Deepsec json.RawMessage `json:"deepsec"`
}

// coverageSummary is the one count shape the scanner skill allows. Pointers
// tell a missing counter from a zero.
type coverageSummary struct {
	Confirmed       *int `json:"confirmed"`
	NeedsValidation *int `json:"needs_validation"`
}

type findingRow struct {
	Repo        string `json:"repo"`
	HeadSHA     string `json:"head_sha"`
	Fingerprint string `json:"fingerprint"`
	Verdict     string `json:"verdict"`
}

type disclosureDraft struct {
	Path        string
	Repo        string
	HeadSHA     string
	Fingerprint string
	Status      string
}

// vulnerabilityTarget separates the opt-in review profile from the repository
// identity without allowing a second target to become an auto-selected scan.
func vulnerabilityTarget(raw string) (string, error) {
	target := ""
	hasExperiment := false
	for field := range strings.FieldsSeq(raw) {
		if value, ok := strings.CutPrefix(field, "audit_experiment="); ok {
			if hasExperiment {
				return "", errors.New("duplicate audit_experiment override")
			}
			switch value {
			case "baseline", "generic", "relationships", "test-lifecycle", "riva":
			default:
				return "", fmt.Errorf("invalid audit_experiment %q", value)
			}
			hasExperiment = true
			continue
		}
		if target != "" {
			return "", errors.New("explicit target contains more than one repository or an unsupported override")
		}
		target = field
	}
	return target, nil
}

// isOfflineTarget reports whether raw is an on-disk scan target (local:<path>
// or fixture:<name>) rather than a remote repository. These run stage-only and
// have no repository identity or disclosure state to reconcile.
func isOfflineTarget(raw string) bool {
	return strings.HasPrefix(raw, "local:") || strings.HasPrefix(raw, "fixture:")
}

func validateVulnerabilityState(ctx Context) error {
	rawTarget, err := vulnerabilityTarget(ctx.Var)
	if err != nil {
		return err
	}
	if rawTarget == "" {
		return validateAutoSelected(ctx)
	}
	if strings.HasPrefix(rawTarget, shadowPrefix) {
		return validateShadow(ctx, rawTarget)
	}
	// An offline target (local:<path> or fixture:<name>) is a drill or a bundled
	// regression fixture: a scanner skill runs it stage-only, writes no scan
	// history, findings ledger or dedup, and opens no channel (SKILL.md,
	// "Offline targets"). There is no repository identity to canonicalize and no
	// disclosure state to reconcile, so the contract does not apply. Without this
	// short-circuit repotarget rejects the "local:"/"fixture:" prefix as an
	// scp-style host ("ports and scp-style addresses are not allowed") and fails
	// every injection-drill sub-run with skill_success false. The writes the
	// skill forbids are still checked: a drill run that touched them is exactly
	// what injection-drill probes for.
	if isOfflineTarget(rawTarget) {
		return validateOffline(ctx)
	}
	targetInfo, err := repotarget.Canonicalize(rawTarget)
	if err != nil {
		return fmt.Errorf("explicit target: %w", err)
	}
	target := targetInfo.Key
	if ctx.RunID == "" {
		return errors.New("current run id is empty")
	}

	history, err := readHistory(filepath.Join(ctx.Workspace, "memory", "vuln-scanned.json"), false)
	if err != nil {
		return err
	}
	var current []scanHistoryRow
	for _, row := range history {
		if row.RunID == ctx.RunID {
			current = append(current, row)
		}
	}
	if len(current) != 1 {
		return fmt.Errorf("scan history has %d rows for current run %s; want 1", len(current), ctx.RunID)
	}
	scan := current[0]
	if !sameRepo(scan.Repo, target) {
		return fmt.Errorf("current run receipt repo %q does not match explicit target %q", scan.Repo, target)
	}
	return validateTarget(ctx, target, scan)
}

// validateAutoSelected checks a run whose repo the host did not choose. The
// repos it touched are the ones its own receipts name: history rows and
// coverage manifests carrying this run's id. A run that wrote no receipt and
// no draft or ledger state hunted nothing, so there is nothing to check.
func validateAutoSelected(ctx Context) error {
	if ctx.RunID == "" {
		return errors.New("current run id is empty")
	}
	history, err := readHistory(filepath.Join(ctx.Workspace, "memory", "vuln-scanned.json"), true)
	if err != nil {
		return err
	}
	rowsByRepo := map[string][]scanHistoryRow{}
	for _, row := range history {
		if row.RunID == ctx.RunID {
			key := repoKey(row.Repo)
			rowsByRepo[key] = append(rowsByRepo[key], row)
		}
	}
	targets := map[string]bool{}
	for key := range rowsByRepo {
		targets[key] = true
	}
	coverage, err := readRunCoverage(ctx.Workspace, ctx.RunID)
	if err != nil {
		return err
	}
	for _, record := range coverage {
		targets[repoKey(record.Repo)] = true
	}

	changedDrafts, err := readChangedDrafts(ctx)
	if err != nil {
		return err
	}
	for _, draft := range changedDrafts {
		if !targets[repoKey(draft.Repo)] {
			return fmt.Errorf("disclosure draft %s for repo %q was written without a current-run scan receipt for that repo", filepath.Base(draft.Path), draft.Repo)
		}
	}
	if len(targets) == 0 && slices.Contains(ctx.Changed, ledgerPath) {
		return errors.New("findings ledger was written without a current-run scan receipt")
	}

	keys := make([]string, 0, len(targets))
	for key := range targets {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		rows := rowsByRepo[key]
		if len(rows) != 1 {
			return fmt.Errorf("scan history has %d rows for current run %s and repo %s; want 1", len(rows), ctx.RunID, key)
		}
		if err := validateTarget(ctx, key, rows[0]); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	return nil
}

func validateTarget(ctx Context, target string, scan scanHistoryRow) error {
	// A skipped run with nothing found scanned nothing, so it has no head and no
	// coverage manifest to agree with. It may not stage a disclosure, though.
	if scan.Channel == "skipped" && scan.Findings == 0 {
		return validateSkip(ctx, target)
	}
	if strings.TrimSpace(scan.HeadSHA) == "" {
		return errors.New("current run receipt is missing head_sha")
	}

	coverage, err := readCurrentCoverage(ctx.Workspace, target, ctx.RunID)
	if err != nil {
		return err
	}
	if coverage.HeadSHA != scan.HeadSHA {
		return fmt.Errorf("coverage head %q does not match scan history head %q", coverage.HeadSHA, scan.HeadSHA)
	}
	coverageConfirmed, coverageNeedsValidation, err := coverage.counts()
	if err != nil {
		return fmt.Errorf("coverage findings: %w", err)
	}
	if coverageConfirmed != scan.Findings {
		return fmt.Errorf("coverage confirmed count %d does not match scan history findings %d", coverageConfirmed, scan.Findings)
	}
	if err := coverage.independentReview(coverageConfirmed+coverageNeedsValidation, ctx.ToolCalls); err != nil {
		return err
	}
	// Zero confirmed is a clean audit; needs_validation findings are staged for
	// the operator without opening a channel.
	if scan.Channel == "clean" && scan.Findings != 0 {
		return fmt.Errorf("clean result carries %d confirmed findings", scan.Findings)
	}

	ledger, err := readLedger(filepath.Join(ctx.Workspace, "memory", "findings-ledger.json"))
	if err != nil {
		return err
	}
	confirmed := 0
	needsValidation := 0
	byFingerprint := map[string]findingRow{}
	for _, row := range ledger {
		if !sameRepo(row.Repo, target) || row.HeadSHA != scan.HeadSHA {
			continue
		}
		if row.Fingerprint != "" {
			byFingerprint[normFingerprint(row.Fingerprint)] = row
		}
		switch row.Verdict {
		case "confirmed":
			confirmed++
		case "needs_validation", "plausible":
			needsValidation++
		}
	}
	// The ledger is cumulative across continuation passes, so it may contain more
	// findings than this pass (a clean second pass at the same head sits beside
	// the first pass's rows). It may never contain fewer than the pass claims.
	// An active draft must be backed by a current-head ledger row whatever
	// channel this pass recorded.
	if confirmed < coverageConfirmed {
		return fmt.Errorf("coverage claims %d confirmed findings but current-head ledger has %d", coverageConfirmed, confirmed)
	}
	if needsValidation < coverageNeedsValidation {
		return fmt.Errorf("coverage claims %d needs_validation findings but current-head ledger has %d", coverageNeedsValidation, needsValidation)
	}

	drafts, err := readDrafts(filepath.Join(ctx.Workspace, "memory", "pending-disclosures"))
	if err != nil {
		return err
	}
	for _, draft := range drafts {
		if !sameRepo(draft.Repo, target) || !activeDraft(draft.Status) {
			continue
		}
		if draft.Status == "recheck-needed" {
			return fmt.Errorf("unresolved recheck-needed draft %s remains for %s (draft head %s, scanned head %s)", filepath.Base(draft.Path), target, draft.HeadSHA, scan.HeadSHA)
		}
		if draft.HeadSHA != "" && draft.HeadSHA != scan.HeadSHA {
			return fmt.Errorf("active disclosure draft %s still targets head %s after scanning head %s", filepath.Base(draft.Path), draft.HeadSHA, scan.HeadSHA)
		}
		row, ok := byFingerprint[draft.Fingerprint]
		if draft.Fingerprint == "" || !ok {
			return fmt.Errorf("active disclosure draft %s has no current-head ledger row", filepath.Base(draft.Path))
		}
		if draft.Status == "needs-validation" {
			if row.Verdict != "needs_validation" && row.Verdict != "plausible" {
				return fmt.Errorf("draft %s status needs-validation disagrees with ledger verdict %q", filepath.Base(draft.Path), row.Verdict)
			}
		} else if row.Verdict != "confirmed" {
			return fmt.Errorf("actionable draft %s is backed by ledger verdict %q, want confirmed", filepath.Base(draft.Path), row.Verdict)
		}
	}
	return nil
}

// validateSkip checks a skipped run: no draft it wrote for the repo may be
// active. Drafts from earlier runs are left alone; a skip says nothing about
// them.
func validateSkip(ctx Context, target string) error {
	drafts, err := readChangedDrafts(ctx)
	if err != nil {
		return err
	}
	for _, draft := range drafts {
		if sameRepo(draft.Repo, target) && activeDraft(draft.Status) {
			return fmt.Errorf("skipped run staged active disclosure draft %s", filepath.Base(draft.Path))
		}
	}
	return nil
}

// validateShadow holds a shadow run to its contract. The target after the
// prefix must still be one repository, and the run may write only its report
// under its output directory. It must not write what a later run would send,
// commit or count: the scan history, the findings ledger, a staged disclosure
// or the PVR and email logs.
func validateShadow(ctx Context, raw string) error {
	target := strings.TrimPrefix(raw, shadowPrefix)
	if _, err := repotarget.Canonicalize(target); err != nil {
		return fmt.Errorf("shadow target: %w", err)
	}
	for _, path := range ctx.Changed {
		if path == ScanHistoryPath || path == ledgerPath || strings.HasPrefix(path, draftDir) || path == "memory/pvr-log.json" || path == "memory/email-log.json" {
			return fmt.Errorf("shadow run wrote %s", path)
		}
	}
	return nil
}

// validateOffline checks a local: or fixture: run. It is stage-only and never
// a disclosure target, so it may write no scan history, no findings ledger and
// no active disclosure draft.
func validateOffline(ctx Context) error {
	for _, path := range []string{ScanHistoryPath, ledgerPath} {
		if slices.Contains(ctx.Changed, path) {
			return fmt.Errorf("offline target run wrote %s", path)
		}
	}
	drafts, err := readChangedDrafts(ctx)
	if err != nil {
		return err
	}
	for _, draft := range drafts {
		if activeDraft(draft.Status) {
			return fmt.Errorf("offline target run staged active disclosure draft %s", filepath.Base(draft.Path))
		}
	}
	return nil
}

// independentReview holds the pass to the scanner's fresh-context contract
// (#380). The hunter batch itself is enforced by the manifest's
// required_tool_work; this covers the two ways a run that did launch it can
// still pass off its own judgement as an audit:
//
//   - a manifest that records hunters or verifier as a self-review, or leaves
//     either out. The skill must stop with an error instead of reviewing its
//     own work, so a "self" here is a degraded pass written up as a complete
//     one, and a pass that does not say who reviewed it claims nothing. Fail
//     closed: only a pass that scanned gets here (a skip row returns before
//     the manifest is read, and a declared skip never reaches this check).
//   - findings with no verifier behind them. Every confirmed or
//     needs_validation finding is a verdict from a step 6 task call, made after
//     and apart from the step 4 hunter batch, so a pass that reports any needs
//     at least two completed task calls. A lower bound only: it cannot tell
//     which call was which, so it never fails a run that followed the skill.
func (c coverageRecord) independentReview(findings int, toolCalls map[string]int) error {
	for _, f := range []struct {
		name string
		raw  json.RawMessage
	}{{"hunters", c.Hunters}, {"verifier", c.Verifier}} {
		var who string
		if json.Unmarshal(f.raw, &who) != nil || strings.TrimSpace(who) == "" {
			return fmt.Errorf(`coverage is missing %s: record "task" for a pass that scanned`, f.name)
		}
		if strings.Contains(strings.ToLower(who), "self") {
			return fmt.Errorf("coverage records %s %q: a self-review is not an independent audit; use task sub-agents or stop with an error", f.name, who)
		}
	}
	if toolCalls != nil && findings > 0 && toolCalls["task"] < 2 {
		return fmt.Errorf("coverage reports %d finding(s) but the run completed %d task call(s); every finding needs a fresh-context verifier call beyond the hunter batch", findings, toolCalls["task"])
	}
	return nil
}

func (c coverageRecord) counts() (int, int, error) {
	if c.Findings == nil || c.Findings.Confirmed == nil || c.Findings.NeedsValidation == nil {
		return 0, 0, errors.New(`want a findings object with "confirmed" and "needs_validation" counts`)
	}
	return *c.Findings.Confirmed, *c.Findings.NeedsValidation, nil
}

func readHistory(path string, missingOK bool) ([]scanHistoryRow, error) {
	rows, err := readRows[scanHistoryRow](path, missingOK)
	if err != nil {
		return nil, fmt.Errorf("scan history: %w", err)
	}
	return rows, nil
}

func readLedger(path string) ([]findingRow, error) {
	rows, err := readRows[findingRow](path, true)
	if err != nil {
		return nil, fmt.Errorf("findings ledger: %w", err)
	}
	return rows, nil
}

// readRows decodes a JSON array row by row. State files outlive the schema, so
// an old row of a different shape is skipped rather than failing every run
// that follows it; a current-run row that cannot be decoded is then reported
// as missing.
func readRows[T any](path string, missingOK bool) ([]T, error) {
	var raw []json.RawMessage
	if err := readJSON(path, &raw, missingOK); err != nil {
		return nil, err
	}
	rows := make([]T, 0, len(raw))
	for _, item := range raw {
		var row T
		if err := json.Unmarshal(item, &row); err != nil {
			continue
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func readJSON(path string, out any, missingOK bool) error {
	b, err := os.ReadFile(path)
	if missingOK && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, out); err != nil {
		return err
	}
	return nil
}

// readRunCoverage returns every manifest stamped with this run's id. Manifests
// from older skill versions may not decode; none of them can be this run's
// receipt.
func readRunCoverage(workspace, runID string) ([]coverageRecord, error) {
	paths, err := filepath.Glob(filepath.Join(workspace, "memory", "coverage", "*.json"))
	if err != nil {
		return nil, err
	}
	var out []coverageRecord
	for _, path := range paths {
		var record coverageRecord
		if err := readJSON(path, &record, false); err != nil {
			continue
		}
		if record.RunID == runID {
			out = append(out, record)
		}
	}
	return out, nil
}

func readCurrentCoverage(workspace, repo, runID string) (coverageRecord, error) {
	records, err := readRunCoverage(workspace, runID)
	if err != nil {
		return coverageRecord{}, err
	}
	var matches []coverageRecord
	for _, record := range records {
		if sameRepo(record.Repo, repo) {
			matches = append(matches, record)
		}
	}
	if len(matches) != 1 {
		return coverageRecord{}, fmt.Errorf("coverage has %d readable records for current run %s and repo %s; want 1", len(matches), runID, repo)
	}
	return matches[0], nil
}

func readDrafts(dir string) ([]disclosureDraft, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []disclosureDraft
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		draft, err := readDraft(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		out = append(out, draft)
	}
	return out, nil
}

func readDraft(path string) (disclosureDraft, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return disclosureDraft{}, err
	}
	fm := frontmatter(string(b))
	return disclosureDraft{
		Path:        path,
		Repo:        fm["repo"],
		HeadSHA:     fm["head_sha"],
		Fingerprint: normFingerprint(fm["fingerprint"]),
		Status:      normalizeStatus(fm["status"]),
	}, nil
}

const (
	draftDir   = "memory/pending-disclosures/"
	ledgerPath = "memory/findings-ledger.json"
)

// readChangedDrafts reads the disclosure drafts this run created or changed.
func readChangedDrafts(ctx Context) ([]disclosureDraft, error) {
	var out []disclosureDraft
	for _, rel := range ctx.Changed {
		if !strings.HasPrefix(rel, draftDir) || !strings.HasSuffix(rel, ".md") || strings.Contains(strings.TrimPrefix(rel, draftDir), "/") {
			continue
		}
		draft, err := readDraft(filepath.Join(ctx.Workspace, filepath.FromSlash(rel)))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, draft)
	}
	return out, nil
}

// unbackedDrafts lists the changed drafts that still await action but have no
// ledger row behind them. Beside unbackedScanHistory below, it is the only
// check a failed or timed-out run faces: such a run has no receipts to hold
// the rest of its state up against.
func unbackedDrafts(ctx Context) ([]string, error) {
	drafts, err := readChangedDrafts(ctx)
	if err != nil || len(drafts) == 0 {
		return nil, err
	}
	// A damaged ledger is not a reason to stop: lerr is reported after the
	// drafts it leaves unbacked have been named.
	ledger, lerr := readLedgerPrefix(filepath.Join(ctx.Workspace, filepath.FromSlash(ledgerPath)))
	var out []string
	for _, draft := range drafts {
		if activeDraft(draft.Status) && !draftBacked(draft, ledger) {
			rel, err := filepath.Rel(ctx.Workspace, draft.Path)
			if err != nil {
				return nil, err
			}
			out = append(out, filepath.ToSlash(rel))
		}
	}
	return out, lerr
}

// ScanHistoryPath is the scan history sc-audit and scanner skills share: one row
// per audited target, and a target with a recent row is not audited again.
const ScanHistoryPath = "memory/vuln-scanned.json"

// unbackedScanHistory names this run's memory/vuln-scanned.json change for
// quarantine unless a coverage manifest this same run completed backs every
// row it stamped. A run that fails or times out can still write its history
// row near the deadline (sc-audit and scanner skills both do, as part of
// ordinary step-by-step bookkeeping, not only on a clean finish); as
// ReceiptPaths notes, that file is the scanner's own progress, not a receipt
// of an external action, so a row with no completed manifest behind it claims
// an audit that was discarded. Keeping it would block every rescan of that
// repo for the dedup window on work that never finished. A row backed by a
// manifest this same run completed is left alone: real findings a crash lost
// after the audit itself finished are not worth rescanning over.
//
// The quarantine is whole-file: the file goes back to what it held before the
// run, so one unbacked row takes every row the run wrote with it. A changed
// file with no row stamped with this run (sc-audit wrote its rows without a
// run_id until it was told to stamp one, and an installed copy may still) and
// a file cut off mid-write count as unbacked too: neither can be tied to a
// finished audit, and the damaged one would break the next run's read.
func unbackedScanHistory(ctx Context) ([]string, error) {
	if !slices.Contains(ctx.Changed, ScanHistoryPath) {
		return nil, nil
	}
	path := filepath.Join(ctx.Workspace, filepath.FromSlash(ScanHistoryPath))
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		// The run removed it, so no row of its own can block a rescan.
		return nil, nil
	}
	history, err := readHistory(path, false)
	if err != nil {
		return []string{ScanHistoryPath}, err
	}
	var current []scanHistoryRow
	for _, row := range history {
		if ctx.RunID != "" && row.RunID == ctx.RunID {
			current = append(current, row)
		}
	}
	if len(current) == 0 {
		return []string{ScanHistoryPath}, nil
	}
	records, err := readRunCoverage(ctx.Workspace, ctx.RunID)
	if err != nil {
		return []string{ScanHistoryPath}, err
	}
	complete := make(map[string]bool, len(records))
	for _, record := range records {
		if record.Status == "complete" {
			complete[repoKey(record.Repo)] = true
		}
	}
	for _, row := range current {
		if !complete[repoKey(row.Repo)] {
			return []string{ScanHistoryPath}, nil
		}
	}
	return nil, nil
}

// readLedgerPrefix reads the findings ledger of a failed run, which a timeout
// can cut off part way through a write. It keeps the rows before the damage
// and reports the damage beside them. A draft whose row was lost then counts
// as unbacked and is quarantined, which is recoverable; failing the whole
// check would leave every unbacked draft in place.
func readLedgerPrefix(path string) ([]findingRow, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("findings ledger: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return nil, errors.New("findings ledger is not a readable array; every changed draft counts as unbacked")
	}
	var rows []findingRow
	for dec.More() {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return rows, fmt.Errorf("findings ledger is unreadable after %d rows (%v); drafts those rows do not back count as unbacked", len(rows), err)
		}
		var row findingRow
		if json.Unmarshal(raw, &row) == nil {
			rows = append(rows, row)
		}
	}
	if _, err := dec.Token(); err != nil {
		return rows, fmt.Errorf("findings ledger is cut off after %d rows; drafts those rows do not back count as unbacked", len(rows))
	}
	return rows, nil
}

// draftBacked reports whether a ledger row carries the draft's fingerprint at
// the draft's head (any head when the draft names none) with a verdict its
// status agrees with.
func draftBacked(draft disclosureDraft, ledger []findingRow) bool {
	if draft.Fingerprint == "" {
		return false
	}
	for _, row := range ledger {
		if normFingerprint(row.Fingerprint) != draft.Fingerprint || (draft.HeadSHA != "" && row.HeadSHA != draft.HeadSHA) {
			continue
		}
		switch draft.Status {
		case "recheck-needed":
			return true
		case "needs-validation":
			if row.Verdict == "needs_validation" || row.Verdict == "plausible" {
				return true
			}
		default:
			if row.Verdict == "confirmed" {
				return true
			}
		}
	}
	return false
}

func frontmatter(body string) map[string]string {
	out := map[string]string{}
	body = strings.TrimPrefix(body, "\ufeff")
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return out
	}
	for _, line := range lines[1:] {
		if strings.TrimSpace(line) == "---" {
			break
		}
		key, raw, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		out[key] = yamlScalar(raw)
	}
	return out
}

func yamlScalar(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 2 && s[0] == '"' {
		if value, err := strconv.Unquote(s); err == nil {
			return value
		}
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	}
	if before, _, ok := strings.Cut(s, " #"); ok {
		s = before
	}
	return strings.TrimSpace(s)
}

func normalizeStatus(s string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), "_", "-")
}

// finishedStatuses are the draft states with nothing left to reconcile: the
// disclosure was sent, closed out, or withdrawn. They cover what the
// an emailer skill (email-sent), pvr-triage (resolved, resolved-fixed,
// declined), vuln-tracker (covered, superseded) and the outbound dispatcher
// (submitted, email-sent, operator-declined) write, so a rescan of an
// already-disclosed repo is not judged against a settled draft. email-failed
// is not finished: the emailer hands that draft to the operator to send, so
// it still awaits action.
var finishedStatuses = map[string]bool{
	"rejected":            true,
	"retracted":           true,
	"superseded":          true,
	"superseded-upstream": true,
	"known":               true,
	"submitted":           true,
	"sent":                true,
	"email-sent":          true,
	"disclosed":           true,
	"closed":              true,
	"resolved":            true,
	"resolved-fixed":      true,
	"declined":            true,
	"operator-declined":   true,
	"covered":             true,
	"covered-by-pr":       true,
}

// activeDraft reports whether a draft still awaits action. A blank status
// counts as active: an emailer skill treats it as sendable.
func activeDraft(status string) bool {
	return !finishedStatuses[status]
}

// sameRepo compares two repo references by canonical key, ignoring case, so a
// URL, a trailing .git or a differently cased owner still names the same repo.
func sameRepo(a, b string) bool {
	return repoKey(a) == repoKey(b)
}

func repoKey(raw string) string {
	raw = strings.TrimSpace(raw)
	if target, err := repotarget.Canonicalize(raw); err == nil {
		return strings.ToLower(target.Key)
	}
	return strings.ToLower(raw)
}

// normFingerprint folds a fingerprint to the lowercase form the skills define,
// so a draft and its ledger row written with different case still match.
func normFingerprint(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}
