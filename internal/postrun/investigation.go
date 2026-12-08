package postrun

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/ledgermatch"
	"github.com/aeonfun/aeon-next/internal/repotarget"
)

// InvestigationReceiptV1 holds a skill to a per-run receipt: the investigation
// consulted named history, classified each candidate with a reason, recorded
// what coverage was done and what is outstanding, and cites the recall record it
// read by path and sha256. The receipt and the recall record must both be written
// by this run. It is opt-in: a skill enables it by listing it in post_run_checks.
const InvestigationReceiptV1 = "investigation-receipt-v1"

// runSkill names the skill the run ran: the context's, else the one its run id
// carries. Checks that read the skill's own output directory key on it.
func runSkill(ctx Context) (string, error) {
	if ctx.Skill != "" {
		return ctx.Skill, nil
	}
	if skill, ok := ledger.SkillFromID(ctx.RunID); ok {
		return skill, nil
	}
	return "", fmt.Errorf("run id %q carries no skill name", ctx.RunID)
}

// shadowPrefix marks a shadow run, whose var is shadow:<owner/repo>.
const shadowPrefix = "shadow:"

var candidateStatuses = []string{
	ledgermatch.StatusNew,
	ledgermatch.StatusKnownConfirmed,
	ledgermatch.StatusKnownOpen,
	ledgermatch.StatusKnownRejected,
	ledgermatch.StatusRejectedChanged,
}

var receiptKeys = []string{"schema", "run_id", "target", "recall", "sources_consulted", "candidates", "coverage", "limitations", "artifacts", "errors"}

type investigationReceipt struct {
	Schema           int                `json:"schema"`
	RunID            string             `json:"run_id"`
	Target           string             `json:"target"`
	Recall           recallRef          `json:"recall"`
	SourcesConsulted []string           `json:"sources_consulted"`
	Candidates       []receiptCandidate `json:"candidates"`
	Coverage         receiptCoverage    `json:"coverage"`
	Limitations      []string           `json:"limitations"`
	Artifacts        []string           `json:"artifacts"`
	Errors           []string           `json:"errors"`
}

type recallRef struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type receiptCandidate struct {
	Fingerprint string `json:"fingerprint"`
	Status      string `json:"status"`
	Reason      string `json:"reason"`
}

type receiptCoverage struct {
	Completed   []string `json:"completed"`
	Resumed     []string `json:"resumed"`
	Outstanding []string `json:"outstanding"`
}

func validateInvestigationReceipt(ctx Context) error {
	skill, err := runSkill(ctx)
	if err != nil {
		return err
	}
	receiptRel := path.Join("output", skill, "receipt-"+ctx.RunID+".json")
	var problems []error
	if !slices.Contains(ctx.Changed, receiptRel) {
		problems = append(problems, fmt.Errorf("receipt %s was not written by this run", receiptRel))
	}
	data, _, err := readRegular(filepath.Join(ctx.Workspace, filepath.FromSlash(receiptRel)))
	if err != nil {
		return errors.Join(append(problems, fmt.Errorf("receipt %s: %w", receiptRel, err))...)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		return errors.Join(append(problems, fmt.Errorf("receipt %s is not a JSON object: %w", receiptRel, err))...)
	}
	for _, k := range receiptKeys {
		if _, ok := keys[k]; !ok {
			problems = append(problems, fmt.Errorf("receipt is missing %q", k))
		}
	}
	for _, k := range []string{"limitations", "errors", "artifacts", "sources_consulted", "candidates"} {
		if raw, ok := keys[k]; ok && !jsonKind(raw, '[') {
			problems = append(problems, fmt.Errorf("%q must be a JSON array, not null or another type", k))
		}
	}
	for _, k := range []string{"coverage", "recall"} {
		if raw, ok := keys[k]; ok && !jsonKind(raw, '{') {
			problems = append(problems, fmt.Errorf("%q must be a JSON object, not null or another type", k))
		}
	}
	var r investigationReceipt
	if err := json.Unmarshal(data, &r); err != nil {
		return errors.Join(append(problems, fmt.Errorf("receipt %s: %w", receiptRel, err))...)
	}
	if r.Schema != 1 {
		problems = append(problems, fmt.Errorf("schema is %d, want 1", r.Schema))
	}
	if r.RunID != ctx.RunID {
		problems = append(problems, fmt.Errorf("run_id %q does not match this run %q", r.RunID, ctx.RunID))
	}
	if t, err := repotarget.Canonicalize(r.Target); err != nil || t.Key != r.Target {
		problems = append(problems, fmt.Errorf("target %q is not a canonical repo key", r.Target))
	} else if asked := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ctx.Var), shadowPrefix)); asked != "" {
		if want, err := repotarget.Canonicalize(asked); err == nil && !strings.EqualFold(want.Key, t.Key) {
			problems = append(problems, fmt.Errorf("target %q is not the repo this run was asked to investigate (%s)", r.Target, want.Key))
		}
	}
	problems = append(problems, checkRecall(ctx, skill, r.Recall)...)
	if len(r.SourcesConsulted) == 0 {
		problems = append(problems, errors.New("sources_consulted is empty: name the history the run read"))
	}
	for i, src := range r.SourcesConsulted {
		if strings.TrimSpace(src) == "" {
			problems = append(problems, fmt.Errorf("sources_consulted[%d] is blank", i))
		}
	}
	seen := map[string]int{}
	for i, c := range r.Candidates {
		fp := strings.ToLower(strings.TrimSpace(c.Fingerprint))
		if fp == "" {
			problems = append(problems, fmt.Errorf("candidate %d has no fingerprint", i))
		} else if first, dup := seen[fp]; dup {
			problems = append(problems, fmt.Errorf("candidate %d repeats fingerprint %q of candidate %d", i, c.Fingerprint, first))
		} else {
			seen[fp] = i
		}
		if !slices.Contains(candidateStatuses, c.Status) {
			problems = append(problems, fmt.Errorf("candidate %d status %q is not one of %s", i, c.Status, strings.Join(candidateStatuses, ", ")))
		}
		if strings.TrimSpace(c.Reason) == "" {
			problems = append(problems, fmt.Errorf("candidate %d has no reason", i))
		}
	}
	for _, a := range r.Artifacts {
		rel, err := receiptRelPath(a)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		if info, err := os.Lstat(filepath.Join(ctx.Workspace, filepath.FromSlash(rel))); err != nil {
			problems = append(problems, fmt.Errorf("artifact %s: %w", rel, err))
		} else if !info.Mode().IsRegular() {
			problems = append(problems, fmt.Errorf("artifact %s is not a regular file", rel))
		}
	}
	return errors.Join(problems...)
}

func checkRecall(ctx Context, skill string, ref recallRef) []error {
	if ref.Path == "" || ref.SHA256 == "" {
		return []error{errors.New("recall needs path and sha256")}
	}
	rel, err := receiptRelPath(ref.Path)
	if err != nil {
		return []error{err}
	}
	if want := path.Join("output", skill, "recall-"+ctx.RunID+".json"); rel != want {
		return []error{fmt.Errorf("recall %s must be %s", rel, want)}
	}
	var out []error
	if !slices.Contains(ctx.Changed, rel) {
		out = append(out, fmt.Errorf("recall %s was not written by this run", rel))
	}
	data, _, err := readRegular(filepath.Join(ctx.Workspace, filepath.FromSlash(rel)))
	if err != nil {
		return append(out, fmt.Errorf("recall %s: %w", rel, err))
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != strings.ToLower(ref.SHA256) {
		out = append(out, fmt.Errorf("recall %s does not match the sha256 the receipt cites", rel))
	}
	return out
}

// jsonKind reports whether raw is a JSON value starting with open ('[' or '{').
func jsonKind(raw json.RawMessage, open byte) bool {
	t := strings.TrimSpace(string(raw))
	return t != "" && t[0] == open
}

// receiptRelPath returns p as a clean, workspace-relative, slash-separated path, or
// an error when it is absolute or leaves the workspace.
func receiptRelPath(p string) (string, error) {
	clean := path.Clean(strings.TrimSpace(p))
	if clean == "." || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("path %q must be workspace-relative", p)
	}
	return clean, nil
}
