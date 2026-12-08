package postrun

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const invRun = "run_20261028T060000Z_vuln-scanner_abc123"

type invFixture struct {
	ws      string
	recall  string
	receipt string
	recallB []byte
}

func newInvFixture(t *testing.T) (*invFixture, map[string]any) {
	t.Helper()
	ws := t.TempDir()
	recallRel := "output/vuln-scanner/recall-" + invRun + ".json"
	receiptRel := "output/vuln-scanner/receipt-" + invRun + ".json"
	recallData := []byte(`{"schema":1,"repo":"examplecorp/widget-common"}` + "\n")
	write(t, ws, recallRel, string(recallData))
	write(t, ws, "memory/findings-ledger.json", "[]")
	sum := sha256.Sum256(recallData)
	receipt := map[string]any{
		"schema":            1,
		"run_id":            invRun,
		"target":            "examplecorp/widget-common",
		"recall":            map[string]any{"path": recallRel, "sha256": hex.EncodeToString(sum[:])},
		"sources_consulted": []string{"memory/findings-ledger.json"},
		"candidates": []map[string]any{
			{"fingerprint": "fp-1", "status": "known-rejected", "reason": "rejected row, file unchanged"},
		},
		"coverage":    map[string]any{"completed": []string{"a.go"}, "resumed": []string{}, "outstanding": []string{"b.go"}},
		"limitations": []string{},
		"artifacts":   []string{"memory/findings-ledger.json"},
		"errors":      []string{},
	}
	write(t, ws, receiptRel, mustJSON(t, receipt))
	return &invFixture{ws: ws, recall: recallRel, receipt: receiptRel, recallB: recallData}, receipt
}

func write(t *testing.T, root, rel, body string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (f *invFixture) ctx(changed ...string) Context {
	if len(changed) == 0 {
		changed = []string{f.receipt, f.recall}
	}
	return Context{Workspace: f.ws, RunID: invRun, Changed: changed}
}

func (f *invFixture) rewrite(t *testing.T, receipt map[string]any) {
	t.Helper()
	write(t, f.ws, f.receipt, mustJSON(t, receipt))
}

func clone(m map[string]any) map[string]any {
	b, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}

func TestInvestigationReceiptAcceptsAWellFormedRun(t *testing.T) {
	f, _ := newInvFixture(t)
	if err := Validate([]string{InvestigationReceiptV1}, f.ctx()); err != nil {
		t.Fatalf("valid receipt rejected: %v", err)
	}
}

func TestInvestigationReceiptRejectsProblems(t *testing.T) {
	cases := map[string]struct {
		mutate  func(map[string]any)
		changed func(*invFixture) []string
		want    string
	}{
		"receipt from an earlier run": {
			changed: func(f *invFixture) []string { return []string{f.recall} },
			want:    "receipt output/vuln-scanner/receipt-" + invRun + ".json was not written by this run",
		},
		"recall from an earlier run": {
			changed: func(f *invFixture) []string { return []string{f.receipt} },
			want:    "recall output/vuln-scanner/recall-" + invRun + ".json was not written by this run",
		},
		"recall hash differs": {
			mutate: func(r map[string]any) {
				r["recall"] = map[string]any{"path": "output/vuln-scanner/recall-" + invRun + ".json", "sha256": strings.Repeat("0", 64)}
			},
			want: "does not match the sha256",
		},
		"recall outside the skill output": {
			mutate: func(r map[string]any) {
				r["recall"] = map[string]any{"path": "memory/findings-ledger.json", "sha256": "00"}
			},
			want: "must be output/vuln-scanner/recall-" + invRun + ".json",
		},
		"recall with a fixed name": {
			mutate: func(r map[string]any) {
				r["recall"] = map[string]any{"path": "output/vuln-scanner/recall.json", "sha256": "00"}
			},
			want: "must be output/vuln-scanner/recall-" + invRun + ".json",
		},
		"null coverage": {
			mutate: func(r map[string]any) { r["coverage"] = nil },
			want:   `"coverage" must be a JSON object`,
		},
		"null limitations": {
			mutate: func(r map[string]any) { r["limitations"] = nil },
			want:   `"limitations" must be a JSON array`,
		},
		"null errors": {
			mutate: func(r map[string]any) { r["errors"] = nil },
			want:   `"errors" must be a JSON array`,
		},
		"duplicate fingerprints": {
			mutate: func(r map[string]any) {
				r["candidates"] = []map[string]any{
					{"fingerprint": "FP-1", "status": "new", "reason": "a"},
					{"fingerprint": " fp-1 ", "status": "known-open", "reason": "b"},
				}
			},
			want: "repeats fingerprint",
		},
		"blank source": {
			mutate: func(r map[string]any) { r["sources_consulted"] = []string{" "} },
			want:   "sources_consulted[0] is blank",
		},
		"artifact is a directory": {
			mutate: func(r map[string]any) { r["artifacts"] = []string{"memory"} },
			want:   "is not a regular file",
		},
		"unknown candidate status": {
			mutate: func(r map[string]any) {
				r["candidates"] = []map[string]any{{"fingerprint": "fp", "status": "dropped", "reason": "x"}}
			},
			want: `status "dropped"`,
		},
		"candidate without a reason": {
			mutate: func(r map[string]any) {
				r["candidates"] = []map[string]any{{"fingerprint": "fp", "status": "new", "reason": " "}}
			},
			want: "has no reason",
		},
		"empty sources consulted": {
			mutate: func(r map[string]any) { r["sources_consulted"] = []string{} },
			want:   "sources_consulted is empty",
		},
		"run id mismatch": {
			mutate: func(r map[string]any) { r["run_id"] = "run_other_vuln-scanner_000000" },
			want:   "does not match this run",
		},
		"non-canonical target": {
			mutate: func(r map[string]any) { r["target"] = "https://github.com/Examplecorp/widget-common" },
			want:   "not a canonical repo key",
		},
		"artifact escapes the workspace": {
			mutate: func(r map[string]any) { r["artifacts"] = []string{"../outside.json"} },
			want:   "must be workspace-relative",
		},
		"artifact missing": {
			mutate: func(r map[string]any) { r["artifacts"] = []string{"memory/gone.json"} },
			want:   "memory/gone.json",
		},
		"missing limitations key": {
			mutate: func(r map[string]any) { delete(r, "limitations") },
			want:   `missing "limitations"`,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f, base := newInvFixture(t)
			if c.mutate != nil {
				r := clone(base)
				c.mutate(r)
				f.rewrite(t, r)
			}
			changed := []string{f.receipt, f.recall}
			if c.changed != nil {
				changed = c.changed(f)
			}
			err := Validate([]string{InvestigationReceiptV1}, f.ctx(changed...))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want it to contain %q", err, c.want)
			}
		})
	}
}

func TestInvestigationReceiptMissingFileFails(t *testing.T) {
	f, _ := newInvFixture(t)
	if err := os.Remove(filepath.Join(f.ws, f.receipt)); err != nil {
		t.Fatal(err)
	}
	if err := Validate([]string{InvestigationReceiptV1}, f.ctx()); err == nil {
		t.Fatal("a run with no receipt passed")
	}
}

func TestInvestigationReceiptNeedsASkillInTheRunID(t *testing.T) {
	f, _ := newInvFixture(t)
	ctx := f.ctx()
	ctx.RunID = "not-a-run-id"
	if err := Validate([]string{InvestigationReceiptV1}, ctx); err == nil {
		t.Fatal("a run id with no skill name passed")
	}
}

func TestInvestigationReceiptIsRecognised(t *testing.T) {
	if !Valid(InvestigationReceiptV1) {
		t.Fatal("skill.toml could not name the contract")
	}
}

func TestInvestigationReceiptTargetMustBeTheRepoAsked(t *testing.T) {
	f, _ := newInvFixture(t)
	ctx := f.ctx()
	ctx.Var = "examplecorp/libwidget"
	err := Validate([]string{InvestigationReceiptV1}, ctx)
	if err == nil || !strings.Contains(err.Error(), "not the repo this run was asked to investigate") {
		t.Fatalf("a receipt for another repo passed: %v", err)
	}
	ctx.Var = "ExampleCorp/Widget-Common"
	if err := Validate([]string{InvestigationReceiptV1}, ctx); err != nil {
		t.Fatalf("the same repo in another case was rejected: %v", err)
	}
}

func TestInvestigationReceiptUsesTheContextSkill(t *testing.T) {
	f, receipt := newInvFixture(t)
	otherRun := "run_20261028T060000Z_other-skill_abc123"
	recallRel := "output/vuln-scanner/recall-" + otherRun + ".json"
	receiptRel := "output/vuln-scanner/receipt-" + otherRun + ".json"
	write(t, f.ws, recallRel, string(f.recallB))
	receipt["run_id"] = otherRun
	receipt["recall"].(map[string]any)["path"] = recallRel
	write(t, f.ws, receiptRel, mustJSON(t, receipt))
	ctx := Context{Workspace: f.ws, RunID: otherRun, Skill: "vuln-scanner", Changed: []string{receiptRel, recallRel}}
	if err := Validate([]string{InvestigationReceiptV1}, ctx); err != nil {
		t.Fatalf("the context skill was ignored in favor of the run id: %v", err)
	}
}

func TestInvestigationReceiptTargetSeesThroughAShadowPrefix(t *testing.T) {
	f, _ := newInvFixture(t)
	ctx := f.ctx()
	ctx.Var = "shadow:examplecorp/widget-common"
	if err := Validate([]string{InvestigationReceiptV1}, ctx); err != nil {
		t.Fatalf("a shadow run of the same repo was rejected: %v", err)
	}
	ctx.Var = "shadow:examplecorp/libwidget"
	err := Validate([]string{InvestigationReceiptV1}, ctx)
	if err == nil || !strings.Contains(err.Error(), "not the repo this run was asked to investigate") {
		t.Fatalf("a shadow run skipped the target check: %v", err)
	}
}

func TestInvestigationReceiptRefusesSymlinks(t *testing.T) {
	f, _ := newInvFixture(t)
	outside := filepath.Join(t.TempDir(), "hosts")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(f.ws, "memory", "link.json")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	r := map[string]any{}
	data, _ := os.ReadFile(filepath.Join(f.ws, f.receipt))
	_ = json.Unmarshal(data, &r)
	r["artifacts"] = []string{"memory/link.json"}
	f.rewrite(t, r)
	if err := Validate([]string{InvestigationReceiptV1}, f.ctx()); err == nil || !strings.Contains(err.Error(), "is not a regular file") {
		t.Fatalf("an artifact symlinked outside the workspace passed: %v", err)
	}

	f2, _ := newInvFixture(t)
	if err := os.Remove(filepath.Join(f2.ws, f2.recall)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f2.ws, f2.recall)); err != nil {
		t.Fatal(err)
	}
	if err := Validate([]string{InvestigationReceiptV1}, f2.ctx()); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("a recall symlinked outside the workspace passed: %v", err)
	}

	f3, _ := newInvFixture(t)
	if err := os.Remove(filepath.Join(f3.ws, f3.receipt)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f3.ws, f3.receipt)); err != nil {
		t.Fatal(err)
	}
	if err := Validate([]string{InvestigationReceiptV1}, f3.ctx()); err == nil {
		t.Fatal("a receipt symlinked outside the workspace passed")
	}
}
