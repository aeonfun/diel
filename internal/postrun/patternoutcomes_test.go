package postrun

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// patternFixture builds a workspace with one library pattern (p1 at version 1),
// a ledger with fp1 confirmed and fp-rej rejected, and the run's outcome log.
func patternFixture(t *testing.T, events ...map[string]any) Context {
	t.Helper()
	ws := t.TempDir()
	write := func(rel, body string) {
		full := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("memory/security-patterns/p1.json", `{"version":1}`)
	write("memory/findings-ledger.json", `[{"fingerprint":"fp1","verdict":"confirmed"},{"fingerprint":"fp-rej","verdict":"rejected"}]`)
	rel := "output/vuln-scanner/security-patterns/run_1/outcomes.jsonl"
	var lines []string
	for _, e := range events {
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(raw))
	}
	write(rel, strings.Join(lines, "\n")+"\n")
	return Context{Workspace: ws, RunID: "run_1", Skill: "vuln-scanner", Changed: []string{rel}}
}

func retrieved() map[string]any {
	return map[string]any{"kind": "retrieved", "pattern_id": "p1", "pattern_version": 1, "signature_sha256": "s1", "run_id": "run_1", "repo": "o/r", "commit": "c1"}
}

func outcome(result string, mutate map[string]any) map[string]any {
	e := map[string]any{"kind": "outcome", "pattern_id": "p1", "pattern_version": 1, "signature_sha256": "s1", "run_id": "run_1", "repo": "o/r", "commit": "c1", "result": result, "evidence": "fp1", "candidate": "fp1"}
	for k, v := range mutate {
		e[k] = v
	}
	return e
}

func unbacked(t *testing.T, ctx Context) ([]string, error) {
	t.Helper()
	return UnbackedPatternPaths([]string{PatternOutcomesV1}, ctx)
}

func TestPatternOutcomesAcceptsAHelpedOutcomeTracedToTheRun(t *testing.T) {
	ctx := patternFixture(t, retrieved(), outcome("helped", nil))
	paths, err := unbacked(t, ctx)
	if len(paths) != 0 || err != nil {
		t.Fatalf("a traced outcome was quarantined: paths=%v err=%v", paths, err)
	}
}

func TestPatternOutcomesQuarantinesTheLogOnEachForgery(t *testing.T) {
	log := "output/vuln-scanner/security-patterns/run_1/outcomes.jsonl"
	cases := map[string][]map[string]any{
		"another run's line":          {retrieved(), outcome("helped", map[string]any{"run_id": "run_2"})},
		"judged without a retrieval":  {outcome("helped", nil)},
		"evidence is a rejected row":  {retrieved(), outcome("helped", map[string]any{"evidence": "fp-rej"})},
		"evidence not in the ledger":  {retrieved(), outcome("helped", map[string]any{"evidence": "fp-forged"})},
		"candidate not in the ledger": {retrieved(), outcome("false-positive", map[string]any{"candidate": "fp-forged"})},
		"unknown result":              {retrieved(), outcome("confirmed", nil)},
		"pattern not in the library":  {retrieved(), outcome("no-effect", map[string]any{"pattern_id": "ghost"})},
		"pattern id that is a path":   {retrieved(), outcome("no-effect", map[string]any{"pattern_id": "../p1"})},
		"stale pattern version":       {outcome("missed-known", map[string]any{"pattern_version": 2})},
		"retrieved line at stale ver": {{"kind": "retrieved", "pattern_id": "p1", "pattern_version": 9, "signature_sha256": "s1", "run_id": "run_1", "repo": "o/r", "commit": "c1"}},
	}
	for name, events := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := patternFixture(t, events...)
			paths, err := unbacked(t, ctx)
			if !slices.Contains(paths, log) {
				t.Fatalf("a forged log was not quarantined: paths=%v err=%v", paths, err)
			}
			if err == nil {
				t.Fatal("quarantine returned no reason")
			}
		})
	}
}

// A run writes only its own outcome log under security-patterns; anything else
// there is pulled back, even if this run wrote no log at all.
func TestPatternOutcomesQuarantinesStrayPaths(t *testing.T) {
	ctx := patternFixture(t, retrieved(), outcome("helped", nil))
	stray := "output/vuln-scanner/security-patterns/run_2/outcomes.jsonl"
	libraryWrite := "output/vuln-scanner/security-patterns/p9.json"
	ctx.Changed = append(ctx.Changed, stray, libraryWrite)
	paths, err := unbacked(t, ctx)
	if !slices.Contains(paths, stray) || !slices.Contains(paths, libraryWrite) {
		t.Fatalf("stray security-patterns writes were not quarantined: paths=%v", paths)
	}
	if slices.Contains(paths, "output/vuln-scanner/security-patterns/run_1/outcomes.jsonl") {
		t.Fatalf("this run's own good log was quarantined: %v", paths)
	}
	if err == nil {
		t.Fatal("stray paths returned no reason")
	}
}

// The runner's scope diff lists new directories next to the files in them. The
// run's own directory is where it is meant to write, so it is never quarantined
// (reverting it would remove the good log inside); another run's directory, and
// a plain file that only bears the run directory's name, still are.
func TestPatternOutcomesKeepsTheRunsOwnDirectory(t *testing.T) {
	ctx := patternFixture(t, retrieved(), outcome("helped", nil))
	ownDir := "output/vuln-scanner/security-patterns/run_1"
	ctx.Changed = append(ctx.Changed, ownDir)
	if paths, err := unbacked(t, ctx); len(paths) != 0 || err != nil {
		t.Fatalf("the run's own directory was quarantined: paths=%v err=%v", paths, err)
	}

	otherDir := "output/vuln-scanner/security-patterns/run_2"
	if err := os.MkdirAll(filepath.Join(ctx.Workspace, filepath.FromSlash(otherDir)), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx.Changed = append(ctx.Changed, otherDir)
	paths, err := unbacked(t, ctx)
	if !slices.Contains(paths, otherDir) || slices.Contains(paths, ownDir) || err == nil {
		t.Fatalf("want only another run's directory quarantined: paths=%v err=%v", paths, err)
	}

	asFile := patternFixture(t)
	asFile.RunID = "run_9"
	fake := "output/vuln-scanner/security-patterns/run_9"
	if err := os.WriteFile(filepath.Join(asFile.Workspace, filepath.FromSlash(fake)), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	asFile.Changed = []string{fake}
	if paths, err := unbacked(t, asFile); !slices.Contains(paths, fake) || err == nil {
		t.Fatalf("a file named like the run directory was kept: paths=%v err=%v", paths, err)
	}
}

func TestPatternOutcomesSkipsARunThatWroteNoPatternOutput(t *testing.T) {
	ctx := patternFixture(t, retrieved(), outcome("helped", nil))
	ctx.Changed = []string{"memory/coverage/x.json"}
	paths, err := unbacked(t, ctx)
	if len(paths) != 0 || err != nil {
		t.Fatalf("a run with no pattern output was flagged: paths=%v err=%v", paths, err)
	}
}

func TestPatternOutcomesSkipsWhenNotDeclared(t *testing.T) {
	ctx := patternFixture(t, retrieved(), outcome("helped", map[string]any{"run_id": "run_2"}))
	paths, err := UnbackedPatternPaths([]string{VulnerabilityStateV1}, ctx)
	if paths != nil || err != nil {
		t.Fatalf("the check ran for a skill that did not declare it: paths=%v err=%v", paths, err)
	}
}

// ingestRecord is a candidate the way patterns.py ingest writes one (_fresh):
// unreviewed, linked to confirmed ledger row fp1, with ingest's history note.
func ingestRecord(id string, mutate map[string]any) map[string]any {
	r := map[string]any{
		"id": id, "version": 1, "status": "candidate", "domain": "unknown",
		"vulnerability_class": "injection", "root_cause": "unsanitised input reaches a query",
		"ecosystems": []string{}, "technologies": []string{}, "code_conditions": []string{}, "preconditions": []string{},
		"exploitation_path": "recorded in the ledger row", "remediation": "to be written when the pattern is reviewed",
		"confidence": "low", "counterexamples": []string{"rejected in fp-rej: not reachable"},
		"evidence":   []map[string]any{{"kind": "ledger", "ref": "findings-ledger:fp1"}, {"kind": "variant-candidate", "ref": "variant-candidates:mk-1|o/r|a.go|f"}},
		"validation": map[string]any{"status": "unvalidated"},
		"outcomes":   []any{},
		"history":    []map[string]any{{"version": 1, "at": "2026-11-04T00:00:00Z", "change": "candidate created by ingest"}},
	}
	for k, v := range mutate {
		if v == nil {
			delete(r, k)
			continue
		}
		r[k] = v
	}
	return r
}

func writeRecord(t *testing.T, ctx *Context, rel string, rec map[string]any) {
	t.Helper()
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	full := filepath.Join(ctx.Workspace, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx.Changed = append(ctx.Changed, rel)
}

// A completed pass runs `patterns.py ingest` into its own run directory (SKILL.md
// step 6); those candidate records are this run's output, not a stray write, so a
// clean scan reports no quarantine (traces-improv aeon:pattern-ingest-quarantined).
func TestPatternOutcomesKeepsIngestCandidatesInTheRunDir(t *testing.T) {
	ctx := patternFixture(t, retrieved(), outcome("helped", nil))
	rel := "output/vuln-scanner/security-patterns/run_1/sp-injection-unsanitised.json"
	writeRecord(t, &ctx, rel, ingestRecord("sp-injection-unsanitised", nil))
	extended := ingestRecord("sp-injection-other", map[string]any{"version": 2, "history": []map[string]any{
		{"version": 1, "change": "candidate created by ingest"},
		{"version": 2, "change": "evidence or counterexamples added by ingest"},
	}})
	writeRecord(t, &ctx, "output/vuln-scanner/security-patterns/run_1/sp-injection-other.json", extended)
	paths, err := unbacked(t, ctx)
	if len(paths) != 0 || err != nil {
		t.Fatalf("ingest candidates were quarantined: paths=%v err=%v", paths, err)
	}
	// Candidates alone, with no outcome log written this run, are kept too.
	ctx.Changed = []string{rel}
	if paths, err := unbacked(t, ctx); len(paths) != 0 || err != nil {
		t.Fatalf("ingest candidates without a log were quarantined: paths=%v err=%v", paths, err)
	}
}

func TestPatternOutcomesQuarantinesCandidatesIngestCouldNotHaveWritten(t *testing.T) {
	id := "sp-injection-unsanitised"
	cases := map[string]map[string]any{
		"promoted":                 {"status": "validated"},
		"validated":                {"validation": map[string]any{"status": "validated"}},
		"carries outcomes":         {"outcomes": []map[string]any{{"result": "helped", "run_id": "run_1"}}},
		"carries a signature":      {"signature": map[string]any{"regex": "query\\("}},
		"carries samples":          {"samples": map[string]any{"positive": []any{}}},
		"rejected row as evidence": {"evidence": []map[string]any{{"kind": "ledger", "ref": "findings-ledger:fp-rej"}}},
		"forged evidence":          {"evidence": []map[string]any{{"kind": "ledger", "ref": "findings-ledger:fp-forged"}}},
		"only variant evidence":    {"evidence": []map[string]any{{"kind": "variant-candidate", "ref": "variant-candidates:mk-1|o/r|a.go|f"}}},
		"manual evidence":          {"evidence": []map[string]any{{"kind": "ledger", "ref": "findings-ledger:fp1"}, {"kind": "manual", "ref": "trust me"}}},
		"no ingest history":        {"history": []map[string]any{{"version": 1, "change": "hand written"}}},
		"edited after ingest":      {"history": []map[string]any{{"version": 1, "change": "candidate created by ingest"}, {"version": 2, "change": "promoted"}}},
		"id differs from the file": {"id": "sp-injection-elsewhere"},
		"version zero":             {"version": 0},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := patternFixture(t, retrieved(), outcome("helped", nil))
			rel := "output/vuln-scanner/security-patterns/run_1/" + id + ".json"
			writeRecord(t, &ctx, rel, ingestRecord(id, mutate))
			paths, err := unbacked(t, ctx)
			if !slices.Contains(paths, rel) || err == nil {
				t.Fatalf("a record ingest could not have written was kept: paths=%v err=%v", paths, err)
			}
			if slices.Contains(paths, "output/vuln-scanner/security-patterns/run_1/outcomes.jsonl") {
				t.Fatalf("the run's good log was quarantined with the record: %v", paths)
			}
		})
	}
	t.Run("not a pattern id", func(t *testing.T) {
		ctx := patternFixture(t, retrieved(), outcome("helped", nil))
		rel := "output/vuln-scanner/security-patterns/run_1/notes.json"
		writeRecord(t, &ctx, rel, ingestRecord("notes", nil))
		if paths, err := unbacked(t, ctx); !slices.Contains(paths, rel) || err == nil {
			t.Fatalf("a non-pattern file in the run dir was kept: paths=%v err=%v", paths, err)
		}
	})
	t.Run("another run's directory", func(t *testing.T) {
		ctx := patternFixture(t, retrieved(), outcome("helped", nil))
		rel := "output/vuln-scanner/security-patterns/run_2/" + id + ".json"
		writeRecord(t, &ctx, rel, ingestRecord(id, nil))
		if paths, err := unbacked(t, ctx); !slices.Contains(paths, rel) || err == nil {
			t.Fatalf("a candidate in another run's dir was kept: paths=%v err=%v", paths, err)
		}
	})
}
