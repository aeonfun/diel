package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/evidence"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

func evWorkspace(t *testing.T) string {
	t.Helper()
	t.Setenv("GITHUB_ACTIONS", "")
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n[omp]\nbinary = \"omp\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	chdir(t, ws)
	return ws
}

func evRun(t *testing.T, args ...string) (int, string) {
	t.Helper()
	return captureStdout(t, func() int { return cmdEvidence(args) })
}

func evWrite(t *testing.T, ws, name, body string) string {
	t.Helper()
	p := filepath.Join(ws, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func evRecord(t *testing.T, ws, id, skill, model, status string) {
	t.Helper()
	evSave(t, ws, &ledger.Record{ID: id, Skill: skill, Status: status, ActualModel: model, SkillSuccess: ledger.Bool(true)})
}

// evVerifyRun records a verify run the way the engine does: its success follows
// the verdict in its result file, so a FAILED verdict leaves skill_success false.
func evVerifyRun(t *testing.T, ws, id, model, verdict string) {
	t.Helper()
	evWrite(t, ws, "output/verify/"+id+".md", "Verdict: "+verdict+"\n")
	evSave(t, ws, &ledger.Record{ID: id, Skill: "verify", Status: ledger.StatusCompleted, ActualModel: model,
		SkillSuccess: ledger.Bool(true), ResultPath: "output/verify/" + id + ".md"})
}

func evSave(t *testing.T, ws string, rec *ledger.Record) {
	t.Helper()
	rec.Provider, rec.CreatedAt = "p", time.Now().UTC()
	if err := ledger.New(ws).Save(rec); err != nil {
		t.Fatal(err)
	}
}

func TestEvidenceThatSupportsAClaimNeedsARunWhoseSkillSucceeded(t *testing.T) {
	ws := evWorkspace(t)
	evWrite(t, ws, "output/poc.md", "poc")
	evRun(t, "claim", "s", evWrite(t, ws, "claim.json", `{"id":"c","title":"t"}`), "--no-git")
	ok, failed, noVerdict, outOfScope := "run_20261105T120000Z_hunt_aaaaaa", "run_20261105T120000Z_hunt_bbbbbb", "run_20261105T120000Z_hunt_cccccc", "run_20261105T120000Z_hunt_dddddd"
	vPass, vFail := "run_20261105T120000Z_verify_eeeeee", "run_20261105T120000Z_verify_ffffff"
	evRecord(t, ws, ok, "hunt", "m1", ledger.StatusCompleted)
	evSave(t, ws, &ledger.Record{ID: failed, Skill: "hunt", Status: ledger.StatusCompleted, ActualModel: "m1", SkillSuccess: ledger.Bool(false), Error: "required tool work not done"})
	evSave(t, ws, &ledger.Record{ID: noVerdict, Skill: "hunt", Status: ledger.StatusCompleted, ActualModel: "m1"})
	evSave(t, ws, &ledger.Record{ID: outOfScope, Skill: "hunt", Status: ledger.StatusCompleted, ActualModel: "m1", SkillSuccess: ledger.Bool(true), ScopeOK: ledger.Bool(false)})
	evVerifyRun(t, ws, vPass, "m2", "PASSED")
	evVerifyRun(t, ws, vFail, "m2", "FAILED")

	add := func(kind, outcome, run string) int {
		body := `{"kind":"` + kind + `","run":"` + run + `","summary":"s","refs":["output/poc.md"]`
		if outcome != "" {
			body += `,"outcome":"` + outcome + `"`
		}
		code, _ := evRun(t, "add", "s", "c", evWrite(t, ws, "e.json", body+"}"), "--no-git")
		return code
	}
	type entry struct{ kind, outcome string }
	positive := []entry{{"reproduction", ""}, {"agreement", ""}, {"verification", "pass"}}
	for _, e := range positive {
		for name, run := range map[string]string{"skill failed": failed, "no verdict": noVerdict, "out of scope": outOfScope} {
			if add(e.kind, e.outcome, run) == 0 {
				t.Errorf("%s %s from a run with %s was accepted", e.kind, e.outcome, name)
			}
		}
	}
	if add("verification", "pass", vFail) == 0 {
		t.Error("a passing verification was accepted from a verify run whose verdict was FAILED")
	}
	for _, e := range positive[:2] {
		if add(e.kind, e.outcome, ok) != 0 {
			t.Errorf("%s from a run that succeeded was refused", e.kind)
		}
	}
	if add("verification", "pass", vPass) != 0 {
		t.Error("a passing verification from a verify run with a PASSED verdict was refused")
	}

	// negative evidence only lowers a claim, and a verify run that found the claim
	// false has skill_success=false by design, so it must still be recordable.
	if add("verification", "fail", vFail) != 0 {
		t.Error("a failing verification from a verify run with a FAILED verdict was refused")
	}
	if add("rebuttal", "", failed) != 0 {
		t.Error("a rebuttal from a completed run was refused")
	}
	for _, kind := range []string{"assertion", "unverifiable"} {
		code, out := evRun(t, "add", "s", "c", evWrite(t, ws, "e.json", `{"kind":"`+kind+`","run":"`+failed+`","summary":"a failed run may still say what it saw"}`), "--no-git")
		if code != 0 {
			t.Errorf("%s from a failed run was refused: exit %d\n%s", kind, code, out)
		}
	}
}

func TestEvidenceStatusIsDerivedFromTheLedgerNotTheCaller(t *testing.T) {
	ws := evWorkspace(t)
	evWrite(t, ws, "output/poc.md", "poc")
	evWrite(t, ws, "output/v.md", "v")
	claim := evWrite(t, ws, "claim.json", `{"id":"depth","title":"worklist never terminates","location":"xqvm/src/vm.rs:10"}`)
	if code, out := evRun(t, "claim", "sweep", claim, "--no-git"); code != 0 || !strings.Contains(out, "hypothesis") {
		t.Fatalf("claim: exit %d\n%s", code, out)
	}
	if code, _ := evRun(t, "claim", "sweep", claim, "--no-git"); code == 0 {
		t.Fatal("the same claim was created twice")
	}

	a, b, v := "run_20261105T120000Z_hunt_aaaaaa", "run_20261105T120100Z_hunt_bbbbbb", "run_20261105T120200Z_verify_cccccc"
	evRecord(t, ws, a, "hunt", "deepseek/deepseek-v4-pro", ledger.StatusCompleted)
	evRecord(t, ws, b, "hunt", "openai-codex/gpt-6-sol", ledger.StatusCompleted)
	evVerifyRun(t, ws, v, "openrouter/particle-ai/particle-1", "PASSED")

	add := func(name, body string) (int, string) {
		return evRun(t, "add", "sweep", "depth", evWrite(t, ws, name, body), "--no-git")
	}
	if code, out := add("e1.json", `{"kind":"reproduction","run":"`+a+`","summary":"loops","refs":["output/poc.md"]}`); code != 0 || !strings.Contains(out, "observed") {
		t.Fatalf("reproduction: exit %d\n%s", code, out)
	}
	if code, out := add("e2.json", `{"kind":"agreement","run":"`+b+`","summary":"same","refs":["output/poc.md"]}`); code != 0 || !strings.Contains(out, "corroborated (was observed)") {
		t.Fatalf("agreement: exit %d\n%s", code, out)
	}
	if code, out := add("e3.json", `{"kind":"verification","outcome":"pass","run":"`+v+`","summary":"passes","refs":["output/v.md"]}`); code != 0 || !strings.Contains(out, "verified") {
		t.Fatalf("verification: exit %d\n%s", code, out)
	}
	code, out := evRun(t, "show", "sweep", "depth")
	if code != 0 || !strings.Contains(out, "deepseek/deepseek-v4-pro") || !strings.Contains(out, "openai-codex/gpt-6-sol") {
		t.Fatalf("show must carry the model the ledger recorded:\n%s", out)
	}
	if code, out := evRun(t, "list", "sweep"); code != 0 || !strings.Contains(out, "verified") {
		t.Fatalf("list: exit %d\n%s", code, out)
	}
}

func TestEvidenceRefusesWhatIsNotEvidence(t *testing.T) {
	ws := evWorkspace(t)
	evWrite(t, ws, "output/poc.md", "poc")
	evRun(t, "claim", "s", evWrite(t, ws, "claim.json", `{"id":"c","title":"t"}`), "--no-git")
	done, failed, running := "run_20261105T120000Z_hunt_aaaaaa", "run_20261105T120000Z_hunt_bbbbbb", "run_20261105T120000Z_hunt_cccccc"
	if err := os.Symlink(filepath.Join(ws, "output", "poc.md"), filepath.Join(ws, "output", "link.md")); err != nil {
		t.Fatal(err)
	}
	evRecord(t, ws, done, "hunt", "m1", ledger.StatusCompleted)
	evRecord(t, ws, failed, "hunt", "m1", ledger.StatusLost)
	evRecord(t, ws, running, "hunt", "m1", ledger.StatusRunning)
	add := func(body string) int {
		code, _ := evRun(t, "add", "s", "c", evWrite(t, ws, "e.json", body), "--no-git")
		return code
	}
	cases := map[string]string{
		"run with no record":    `{"kind":"assertion","run":"run_20261105T120000Z_hunt_zzzzzz","summary":"s"}`,
		"path as a run":         `{"kind":"assertion","run":"../../aeon.toml","summary":"s"}`,
		"reproduction no ref":   `{"kind":"reproduction","run":"` + done + `","summary":"s"}`,
		"missing ref file":      `{"kind":"reproduction","run":"` + done + `","summary":"s","refs":["output/nope.md"]}`,
		"ref outside workspace": `{"kind":"reproduction","run":"` + done + `","summary":"s","refs":["../etc/passwd"]}`,
		"absolute ref":          `{"kind":"reproduction","run":"` + done + `","summary":"s","refs":["/etc/passwd"]}`,
		"directory ref":         `{"kind":"reproduction","run":"` + done + `","summary":"s","refs":["output"]}`,
		"symlink ref":           `{"kind":"reproduction","run":"` + done + `","summary":"s","refs":["output/link.md"]}`,
		"reproduction by lost":  `{"kind":"reproduction","run":"` + failed + `","summary":"s","refs":["output/poc.md"]}`,
		"agreement by running":  `{"kind":"agreement","run":"` + running + `","summary":"s","refs":["output/poc.md"]}`,
		"caller supplies model": `{"kind":"assertion","run":"` + done + `","summary":"s","model":"gpt-6"}`,
		"unknown kind":          `{"kind":"belief","run":"` + done + `","summary":"s"}`,
		"two values":            `{"kind":"assertion","run":"` + done + `","summary":"s"}{"x":1}`,
	}
	for name, body := range cases {
		if add(body) == 0 {
			t.Errorf("%s: the entry was accepted", name)
		}
	}
	if add(`{"kind":"assertion","run":"`+running+`","summary":"still going"}`) != 0 {
		t.Error("an assertion from a run still in flight should be accepted")
	}
	if code, out := evRun(t, "show", "s", "nope"); code == 0 {
		t.Fatalf("show of a missing claim succeeded:\n%s", out)
	}
	if code, _ := evRun(t, "bogus"); code != 2 {
		t.Fatalf("unknown subcommand exit = %d, want 2", code)
	}
}

func TestEvidenceModelNotRecordedCountsForNothing(t *testing.T) {
	ws := evWorkspace(t)
	evWrite(t, ws, "output/poc.md", "poc")
	evRun(t, "claim", "s", evWrite(t, ws, "claim.json", `{"id":"c","title":"t"}`), "--no-git")
	a, b := "run_20261105T120000Z_hunt_aaaaaa", "run_20261105T120100Z_hunt_bbbbbb"
	evRecord(t, ws, a, "hunt", "m1", ledger.StatusCompleted)
	evRecord(t, ws, b, "hunt", "", ledger.StatusCompleted)
	evRun(t, "add", "s", "c", evWrite(t, ws, "e1.json", `{"kind":"reproduction","run":"`+a+`","summary":"s","refs":["output/poc.md"]}`), "--no-git")
	code, out := evRun(t, "add", "s", "c", evWrite(t, ws, "e2.json", `{"kind":"agreement","run":"`+b+`","summary":"s","refs":["output/poc.md"]}`), "--no-git")
	if code != 0 || strings.Contains(out, "corroborated") || !strings.Contains(out, "observed") {
		t.Fatalf("an agreement from a run with no recorded model corroborated the claim: exit %d\n%s", code, out)
	}
}

func TestEvidenceRecordsArtifactHashesAndFlagsChanges(t *testing.T) {
	ws := evWorkspace(t)
	poc := evWrite(t, ws, "output/poc.md", "first")
	evRun(t, "claim", "s", evWrite(t, ws, "claim.json", `{"id":"c","title":"t"}`), "--no-git")
	a := "run_20261105T120000Z_hunt_aaaaaa"
	evRecord(t, ws, a, "hunt", "m1", ledger.StatusCompleted)
	if code, _ := evRun(t, "add", "s", "c", evWrite(t, ws, "e.json", `{"kind":"reproduction","run":"`+a+`","summary":"s","refs":["output/poc.md"]}`), "--no-git"); code != 0 {
		t.Fatal("add failed")
	}
	raw, _ := os.ReadFile(filepath.Join(ws, "memory", "evidence", "s.json"))
	if !strings.Contains(string(raw), "ref_sha256") {
		t.Fatalf("no artifact hash stored:\n%s", raw)
	}
	if _, out := evRun(t, "show", "s", "c"); strings.Contains(out, "changed since") {
		t.Fatalf("an untouched artifact was flagged:\n%s", out)
	}
	if err := os.WriteFile(poc, []byte("second"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, out := evRun(t, "show", "s", "c"); !strings.Contains(out, "changed since recorded") {
		t.Fatalf("an edited artifact was not flagged:\n%s", out)
	}
}

func TestEvidenceListWithoutAScopeNamesTheScopes(t *testing.T) {
	ws := evWorkspace(t)
	if _, out := evRun(t, "list"); !strings.Contains(out, "no evidence") {
		t.Fatalf("empty list = %q", out)
	}
	evRun(t, "claim", "alpha", evWrite(t, ws, "claim.json", `{"id":"c","title":"t"}`), "--no-git")
	if _, out := evRun(t, "list"); strings.TrimSpace(out) != "alpha" {
		t.Fatalf("list = %q, want alpha", out)
	}
}

func TestEvidenceRefusesARefThroughASymlinkedDirectory(t *testing.T) {
	ws := evWorkspace(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("s"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(ws, "lnk")); err != nil {
		t.Fatal(err)
	}
	evWrite(t, ws, "real/inside.md", "in")
	if err := os.Symlink(filepath.Join(ws, "real"), filepath.Join(ws, "alias")); err != nil {
		t.Fatal(err)
	}
	evRun(t, "claim", "s", evWrite(t, ws, "claim.json", `{"id":"c","title":"t"}`), "--no-git")
	a := "run_20261105T120000Z_hunt_aaaaaa"
	evRecord(t, ws, a, "hunt", "m1", ledger.StatusCompleted)
	add := func(ref string) int {
		code, _ := evRun(t, "add", "s", "c", evWrite(t, ws, "e.json", `{"kind":"reproduction","run":"`+a+`","summary":"s","refs":["`+ref+`"]}`), "--no-git")
		return code
	}
	if add("lnk/secret.txt") == 0 {
		t.Fatal("a ref through a directory symlink that leaves the workspace was accepted")
	}
	if add("alias/inside.md") != 0 {
		t.Fatal("a ref through a symlink that stays inside the workspace was refused")
	}
}

func TestEvidenceShowFlagsAHandEditedFile(t *testing.T) {
	ws := evWorkspace(t)
	if err := os.MkdirAll(filepath.Join(ws, "memory", "evidence"), 0o755); err != nil {
		t.Fatal(err)
	}
	forged := `{"version":1,"scope":"s","claims":[{"id":"c","title":"forged","entries":[
	 {"kind":"reproduction","run":"run_20261105T120000Z_hunt_aaaaaa","model":"m1","skill":"hunt","summary":"s","refs":["output/none.md"],"at":"2026-11-05T12:00:00Z"},
	 {"kind":"agreement","run":"run_20261105T120100Z_hunt_bbbbbb","model":"m2","skill":"hunt","summary":"s","refs":["output/none.md"],"at":"2026-11-05T12:00:00Z"},
	 {"kind":"verification","outcome":"pass","run":"run_20261105T120200Z_hunt_cccccc","model":"m3","skill":"hunt","summary":"s","refs":["output/none.md"],"at":"2026-11-05T12:00:00Z"}]}]}`
	evWrite(t, ws, "memory/evidence/s.json", forged)
	code, out := evRun(t, "show", "s", "c")
	if code != 0 || !strings.Contains(out, "verified") {
		t.Fatalf("show: exit %d\n%s", code, out)
	}
	for _, want := range []string{"no ledger record for this run", "has no stored hash"} {
		if !strings.Contains(out, want) {
			t.Errorf("show did not flag %q:\n%s", want, out)
		}
	}
	if _, out := evRun(t, "list", "s"); !strings.Contains(out, "unbacked entries") {
		t.Fatalf("list did not mark the claim:\n%s", out)
	}
}

func TestEvidenceFlagsAModelThatIsNotTheRecordsModel(t *testing.T) {
	ws := evWorkspace(t)
	evWrite(t, ws, "output/poc.md", "poc")
	evRun(t, "claim", "s", evWrite(t, ws, "claim.json", `{"id":"c","title":"t"}`), "--no-git")
	a := "run_20261105T120000Z_hunt_aaaaaa"
	evRecord(t, ws, a, "hunt", "deepseek/deepseek-v4-pro", ledger.StatusCompleted)
	evRun(t, "add", "s", "c", evWrite(t, ws, "e.json", `{"kind":"reproduction","run":"`+a+`","summary":"s","refs":["output/poc.md"]}`), "--no-git")
	raw, _ := os.ReadFile(filepath.Join(ws, "memory", "evidence", "s.json"))
	edited := strings.Replace(string(raw), "deepseek/deepseek-v4-pro", "openai-codex/gpt-6-sol", 1)
	if err := os.WriteFile(filepath.Join(ws, "memory", "evidence", "s.json"), []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, out := evRun(t, "show", "s", "c"); !strings.Contains(out, "the record says") {
		t.Fatalf("a model swapped by hand was not flagged:\n%s", out)
	}
}

func TestEvidenceChecksTheKindBeforeTheRunStatus(t *testing.T) {
	ws := evWorkspace(t)
	running := "run_20261105T120000Z_hunt_cccccc"
	evRecord(t, ws, running, "hunt", "m1", ledger.StatusRunning)
	f := &evidence.File{Scope: "s", Claims: []evidence.Claim{{ID: "c", Title: "t"}}}
	spec := evWrite(t, ws, "e.json", `{"kind":"bogus","run":"`+running+`","summary":"s"}`)
	_, _, err := addEntry(ws, f, "c", spec, time.Now().UTC())
	if err == nil || !strings.Contains(err.Error(), "not an entry kind") {
		t.Fatalf("error = %v, want the kind named, not a complaint about the run's status", err)
	}
}

func TestEvidenceAVerificationAddedFirstDoesNotGetAroundTheVendorCheck(t *testing.T) {
	ws := evWorkspace(t)
	evWrite(t, ws, "output/poc.md", "poc")
	evRun(t, "claim", "s", evWrite(t, ws, "claim.json", `{"id":"c","title":"t"}`), "--no-git")
	steps := []struct{ id, model, spec string }{
		{"run_20261105T120200Z_hunt_cccccc", "anthropic/claude-sonnet-5-5", `{"kind":"verification","outcome":"pass","run":"%s","summary":"s","refs":["output/poc.md"]}`},
		{"run_20261105T120000Z_hunt_aaaaaa", "anthropic/claude-opus-5-5", `{"kind":"reproduction","run":"%s","summary":"s","refs":["output/poc.md"]}`},
		{"run_20261105T120100Z_hunt_bbbbbb", "openai-codex/gpt-6-sol", `{"kind":"agreement","run":"%s","summary":"s","refs":["output/poc.md"]}`},
	}
	var last string
	for i, st := range steps {
		evRecord(t, ws, st.id, "hunt", st.model, ledger.StatusCompleted)
		code, out := evRun(t, "add", "s", "c", evWrite(t, ws, "e"+string(rune('0'+i))+".json", strings.Replace(st.spec, "%s", st.id, 1)), "--no-git")
		if code != 0 {
			t.Fatalf("step %d: exit %d\n%s", i, code, out)
		}
		last = out
	}
	if strings.Contains(last, ": verified") || !strings.Contains(last, ": corroborated") {
		t.Fatalf("a verifier from the reproducer's vendor, added first, reached verified:\n%s", last)
	}
}
