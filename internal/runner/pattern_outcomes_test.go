package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/omp"
)

// patternSeed is a library holding p1 at version 1 and a ledger with fp1
// confirmed, so a retrieved line for p1 v1 is a valid outcome log entry.
var patternSeed = map[string]string{
	"memory/security-patterns/p1.json": `{"version":1}`,
	"memory/findings-ledger.json":      `[{"fingerprint":"fp1","verdict":"confirmed"}]`,
}

func retrievedLine(runID string) string {
	return `{"kind":"retrieved","pattern_id":"p1","pattern_version":1,"signature_sha256":"s1","run_id":"` + runID + `","repo":"o/r","commit":"c1"}` + "\n"
}

// A run that logs a valid outcome keeps it. The run's own directory under
// security-patterns is new, so the scope diff lists it next to the log; it used
// to count as a stray write, and reverting it removed the valid log inside, so
// every real scan kept no pattern outcomes and recorded a quarantine note.
func TestPatternOutcomesKeepAValidLogInTheRunsOwnDir(t *testing.T) {
	t.Parallel()
	var log string
	_, rec, err := runScriptedSkill(t, nil, "vuln-scanner", []string{"pattern-outcomes-v1"}, "", patternSeed, func(ws, runID string) (omp.Result, error) {
		log = filepath.Join(ws, "output", "vuln-scanner", "security-patterns", runID, "outcomes.jsonl")
		mustWrite(t, log, retrievedLine(runID))
		return omp.Result{Text: "done"}, nil
	})
	if err != nil {
		t.Fatalf("Run error = %v, want a clean run", err)
	}
	if strings.Contains(rec.Error, "pattern outcomes quarantined") {
		t.Fatalf("record error = %q, a valid outcome log was quarantined", rec.Error)
	}
	got, rerr := os.ReadFile(log)
	if rerr != nil {
		t.Fatalf("the valid outcome log is gone: %v", rerr)
	}
	if string(got) != retrievedLine(rec.ID) {
		t.Fatalf("outcome log = %q, want the line the run wrote", got)
	}
}

// Exempting the run's own directory leaves real stray writes caught: another
// run's directory and a write beside the run directories are still pulled back,
// while this run's valid log stays.
func TestPatternOutcomesStillQuarantineStrayWritesNextToAValidLog(t *testing.T) {
	t.Parallel()
	var base, log string
	_, rec, err := runScriptedSkill(t, nil, "vuln-scanner", []string{"pattern-outcomes-v1"}, "", patternSeed, func(ws, runID string) (omp.Result, error) {
		base = filepath.Join(ws, "output", "vuln-scanner", "security-patterns")
		log = filepath.Join(base, runID, "outcomes.jsonl")
		mustWrite(t, log, retrievedLine(runID))
		mustWrite(t, filepath.Join(base, "run_other", "outcomes.jsonl"), retrievedLine("run_other"))
		mustWrite(t, filepath.Join(base, "p9.json"), `{"id":"p9","version":1}`)
		return omp.Result{Text: "done"}, nil
	})
	if err != nil {
		t.Fatalf("Run error = %v, the quarantine must not fail the run", err)
	}
	if !strings.Contains(rec.Error, "pattern outcomes quarantined") {
		t.Fatalf("record error = %q, want the stray writes noted", rec.Error)
	}
	for _, want := range []string{"security-patterns/run_other", "security-patterns/p9.json"} {
		if !strings.Contains(rec.Error, want) {
			t.Fatalf("record error = %q, want it to name %s", rec.Error, want)
		}
	}
	if strings.Contains(rec.Error, "security-patterns/"+rec.ID) {
		t.Fatalf("record error = %q, named the run's own directory or log", rec.Error)
	}
	for _, stray := range []string{filepath.Join(base, "run_other"), filepath.Join(base, "p9.json")} {
		if _, err := os.Stat(stray); !os.IsNotExist(err) {
			t.Fatalf("stray write %s survived: %v", stray, err)
		}
	}
	if _, err := os.Stat(log); err != nil {
		t.Fatalf("the run's valid outcome log was pulled back with the strays: %v", err)
	}
}

// validCandidate is a record ingest could have built from fp1, the confirmed
// row in patternSeed's ledger.
const validCandidate = `{"id":"sp-x","version":1,"status":"candidate","validation":{"status":"unvalidated"},` +
	`"evidence":[{"kind":"ledger","ref":"findings-ledger:fp1"}],"outcomes":[],` +
	`"history":[{"version":1,"change":"candidate created by ingest"}]}`

// assertLinkQuarantined checks that the run's symlink at link was pulled back
// and named in the quarantine note.
func assertLinkQuarantined(t *testing.T, recError, ws, link string) {
	t.Helper()
	rel, err := filepath.Rel(ws, link)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(recError, "pattern outcomes quarantined") || !strings.Contains(recError, filepath.ToSlash(rel)) {
		t.Fatalf("record error = %q, want a quarantine note naming %s", recError, filepath.ToSlash(rel))
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("the symlink %s survived the run: %v", rel, err)
	}
}

// The run's outcome log must be a regular file in its own directory. A link to
// a valid log elsewhere under output/ would pass the line checks, then let a
// later run rewrite the target unchecked while the operator's merge follows the
// link; so the link is quarantined however valid its target reads.
func TestPatternOutcomesQuarantineASymlinkedOutcomeLog(t *testing.T) {
	t.Parallel()
	var ws, log string
	_, rec, err := runScriptedSkill(t, nil, "vuln-scanner", []string{"pattern-outcomes-v1"}, "", patternSeed, func(w, runID string) (omp.Result, error) {
		ws = w
		mustWrite(t, filepath.Join(ws, "output", "vuln-scanner", "stash", "real.jsonl"), retrievedLine(runID))
		log = filepath.Join(ws, "output", "vuln-scanner", "security-patterns", runID, "outcomes.jsonl")
		if err := os.MkdirAll(filepath.Dir(log), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("..", "..", "stash", "real.jsonl"), log); err != nil {
			t.Fatal(err)
		}
		return omp.Result{Text: "done"}, nil
	})
	if err != nil {
		t.Fatalf("Run error = %v, the quarantine must not fail the run", err)
	}
	assertLinkQuarantined(t, rec.Error, ws, log)
}

// A candidate record in the run's directory must be a regular file too: a link
// to a valid candidate elsewhere is quarantined, and the run's real log stays.
func TestPatternOutcomesQuarantineASymlinkedCandidateRecord(t *testing.T) {
	t.Parallel()
	var ws, log, link string
	_, rec, err := runScriptedSkill(t, nil, "vuln-scanner", []string{"pattern-outcomes-v1"}, "", patternSeed, func(w, runID string) (omp.Result, error) {
		ws = w
		dir := filepath.Join(ws, "output", "vuln-scanner", "security-patterns", runID)
		log = filepath.Join(dir, "outcomes.jsonl")
		mustWrite(t, log, retrievedLine(runID))
		mustWrite(t, filepath.Join(ws, "output", "vuln-scanner", "stash", "sp-x.json"), validCandidate)
		link = filepath.Join(dir, "sp-x.json")
		if err := os.Symlink(filepath.Join("..", "..", "stash", "sp-x.json"), link); err != nil {
			t.Fatal(err)
		}
		return omp.Result{Text: "done"}, nil
	})
	if err != nil {
		t.Fatalf("Run error = %v, the quarantine must not fail the run", err)
	}
	assertLinkQuarantined(t, rec.Error, ws, link)
	if _, err := os.Stat(log); err != nil {
		t.Fatalf("the run's valid outcome log was pulled back with the link: %v", err)
	}
}
