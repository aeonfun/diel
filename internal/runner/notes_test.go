package runner

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/scope"
)

func writeNotesFor(skillName, body string, fail error) func(req omp.Request) error {
	return func(req omp.Request) error {
		path := filepath.Join(req.Workspace, NotesRel(skillName))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			return err
		}
		return fail
	}
}

func readInbox(t *testing.T, ws, runID string) *runNotes {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(ImproveInboxRel(runID))))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var doc runNotes
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	return &doc
}

func TestRunNotesFiledInImproveInbox(t *testing.T) {
	t.Parallel()
	cfg := followUpInstance(t, "")
	body := `{"kind": "improve", "note": "scripts/scan.sh exited 127: jq missing", "fix": "install jq in the workflow", "target": "scripts/scan.sh"}
not json
{"kind": "brag", "note": "ran great"}
{"kind": "needs_operator", "note": "TWITTERAPI_KEY is not granted, so mentions were skipped"}
`
	inv := &skillsInvoker{steps: map[string]func(omp.Request) error{
		"heartbeat": writeNotesFor("heartbeat", body, nil),
	}}
	rec, err := runWith(t, cfg, inv, fuQuiet, nil)
	if err != nil {
		t.Fatal(err)
	}
	doc := readInbox(t, cfg.WorkspaceDir, rec.ID)
	if doc == nil {
		t.Fatal("no inbox file for the run")
	}
	if doc.RunID != rec.ID || doc.Skill != "heartbeat" || !doc.OK || doc.Dropped != 2 {
		t.Fatalf("inbox header = %+v", doc)
	}
	if len(doc.Notes) != 2 || doc.Notes[0].Kind != NoteImprove || doc.Notes[0].Target != "scripts/scan.sh" || doc.Notes[1].Kind != NoteNeedsOperator {
		t.Fatalf("notes = %+v", doc.Notes)
	}

	// The next run writes nothing: the old notes file is cleared and not refiled.
	inv.steps["heartbeat"] = nil
	rec2, err := runWith(t, cfg, inv, fuQuiet, nil)
	if err != nil {
		t.Fatal(err)
	}
	if doc := readInbox(t, cfg.WorkspaceDir, rec2.ID); doc != nil {
		t.Fatalf("a run with no notes filed %+v", doc)
	}
	if _, err := os.Stat(filepath.Join(cfg.WorkspaceDir, NotesRel("heartbeat"))); !os.IsNotExist(err) {
		t.Fatalf("stale notes file not cleared: %v", err)
	}
}

func TestRunNotesKeptForFailedRun(t *testing.T) {
	t.Parallel()
	cfg := followUpInstance(t, "")
	inv := &skillsInvoker{steps: map[string]func(omp.Request) error{
		"heartbeat": writeNotesFor("heartbeat", `{"kind": "improve", "note": "the fetch step timed out twice"}`+"\n", errors.New("omp exploded")),
	}}
	rec, _ := runWith(t, cfg, inv, fuQuiet, nil)
	if rec == nil {
		t.Fatal("no record")
	}
	doc := readInbox(t, cfg.WorkspaceDir, rec.ID)
	if doc == nil {
		t.Fatal("a failed run's notes were lost")
	}
	if doc.OK || len(doc.Notes) != 2 || doc.Notes[0].Kind != NoteImprove || doc.Notes[1].Kind != NoteRunFailed || !strings.Contains(doc.Notes[1].Note, "omp exploded") {
		t.Fatalf("inbox = %+v", doc)
	}
}

func TestEngineNote(t *testing.T) {
	t.Parallel()
	fail := ledger.Bool(false)
	for _, tc := range []struct {
		err  string
		want string
	}{
		{providerLimitedPrefix + "429", ""},
		{ledger.InterruptedPrefix + " stopped", ""},
		{refusalSkipPrefix + "policy", ""},
		{skillSkipPrefix + "nothing new", ""},
		{providerAuthPrefix + "401 token expired", NoteNeedsOperator},
		{"max turns reached", NoteRunFailed},
	} {
		n := engineNote(&ledger.Record{Error: tc.err, SkillSuccess: fail})
		got := ""
		if n != nil {
			got = n.Kind
		}
		if got != tc.want {
			t.Errorf("engineNote(%q) = %q, want %q", tc.err, got, tc.want)
		}
	}
	n := engineNote(&ledger.Record{SkillSuccess: fail, ScopeOK: ledger.Bool(false), ScopeViolations: []string{"added:.aeon-src", "added:a", "added:b", "deleted:c"}})
	if n == nil || n.Kind != NoteRunFailed || !strings.Contains(n.Note, "scope violation: added:.aeon-src") || !strings.Contains(n.Note, "+1 more") {
		t.Errorf("a scope violation with no error text got note %+v", n)
	}
	if n := engineNote(&ledger.Record{SkillSuccess: fail}); n == nil || n.Kind != NoteRunFailed {
		t.Errorf("a silent skill failure got note %+v", n)
	}
	if n := engineNote(&ledger.Record{}); n != nil {
		t.Errorf("a run with no outcome got an engine note: %+v", n)
	}
	if n := engineNote(&ledger.Record{Error: "late git error", SkillSuccess: ledger.Bool(true)}); n != nil {
		t.Errorf("a successful run got an engine note: %+v", n)
	}
}

func TestReadNotesCapsAndRedacts(t *testing.T) {
	t.Parallel()
	cfg := followUpInstance(t, "")
	var b strings.Builder
	for range maxNotes + 3 {
		b.WriteString(`{"kind": "improve", "note": "token sk-secret-value-123 leaked ` + strings.Repeat("x", 600) + `"}` + "\n")
	}
	inv := &skillsInvoker{steps: map[string]func(omp.Request) error{
		"heartbeat": writeNotesFor("heartbeat", b.String(), nil),
	}}
	rec, err := runWith(t, cfg, inv, fuQuiet, nil)
	if err != nil {
		t.Fatal(err)
	}
	doc := readInbox(t, cfg.WorkspaceDir, rec.ID)
	if doc == nil || len(doc.Notes) != maxNotes || doc.Dropped != 3 {
		t.Fatalf("inbox = %+v", doc)
	}
	if n := []rune(doc.Notes[0].Note); len(n) > maxNoteChars {
		t.Fatalf("note is %d chars, over %d", len(n), maxNoteChars)
	}
	if notes, _ := readNotes(cfg.WorkspaceDir, "heartbeat", nil, nil); notes != nil {
		t.Fatalf("notes outside the run's diff were read: %+v", notes)
	}
	changed := []scope.Change{{Path: NotesRel("heartbeat"), Kind: "added", Allowed: true}}
	notes, _ := readNotes(cfg.WorkspaceDir, "heartbeat", changed, []string{"sk-secret-value-123"})
	if len(notes) == 0 || strings.Contains(notes[0].Note, "sk-secret-value-123") {
		t.Fatalf("note not redacted: %+v", notes)
	}
}

func TestPublishPathsCarryRunNotes(t *testing.T) {
	t.Parallel()
	cfg := followUpInstance(t, "")
	want := filepath.FromSlash(ImproveInboxRel("run_x"))
	for _, p := range publishPaths(cfg, "worker", "run_x") {
		if p == want {
			return
		}
	}
	t.Fatalf("publishPaths lacks %s", want)
}
