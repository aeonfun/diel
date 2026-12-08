package runner

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scope"
)

// A run keeps what it learned about doing its job better: a script that did
// not run, a missing tool, a step that was unclear, or something only the
// operator can unblock. The skill writes one JSON object per line to
// output/<skill>/notes.jsonl; after the run, whatever its outcome, the engine
// copies the fresh notes (read before any revert, so a failed run's notes are
// kept) into memory/improve/inbox/<run-id>.json, together with a note of its
// own when the run failed for a reason worth fixing. The improve skill
// consolidates the inbox into memory/improve/backlog.md. One file per run means
// two runners never conflict on the inbox.

const (
	// NoteImprove is something to change in a skill, script or config.
	NoteImprove = "improve"
	// NoteNeedsOperator is something only the operator can do.
	NoteNeedsOperator = "needs_operator"
	// NoteRunFailed is the engine's own note for a failed run.
	NoteRunFailed = "run_failed"

	maxNotesBytes = 64 << 10
	maxNotes      = 10
	maxNoteChars  = 500
	maxTargetLen  = 200
)

// ImproveInboxDir is where the engine files each run's notes.
const ImproveInboxDir = "memory/improve/inbox"

// NotesRel is the workspace-relative path a skill writes its notes to.
func NotesRel(skillName string) string {
	return "output/" + skillName + "/notes.jsonl"
}

// ImproveInboxRel is the inbox file for one run.
func ImproveInboxRel(runID string) string {
	return ImproveInboxDir + "/" + runID + ".json"
}

// RunNote is one note in an inbox file.
type RunNote struct {
	Kind   string `json:"kind"`
	Note   string `json:"note"`
	Fix    string `json:"fix,omitempty"`
	Target string `json:"target,omitempty"`
}

// runNotes is an inbox file: the notes of one run.
type runNotes struct {
	RunID   string    `json:"run_id"`
	Skill   string    `json:"skill"`
	At      string    `json:"at"`
	OK      bool      `json:"ok"`
	Notes   []RunNote `json:"notes"`
	Dropped int       `json:"dropped,omitempty"`
}

// clearNotes removes the skill's notes file before a run, as clearFollowUp
// does for followup.json, so only notes this run writes show in its diff.
func clearNotes(workspace, skillName string) {
	r, err := os.OpenRoot(workspace)
	if err != nil {
		return
	}
	defer r.Close()
	_ = r.Remove(filepath.FromSlash(NotesRel(skillName)))
}

// readNotes returns the notes this run wrote and how many lines it dropped as
// malformed or over the limit. Only a file in this run's allowed diff counts.
// Text is redacted of the run's injected credentials.
func readNotes(workspace, skillName string, changes []scope.Change, redactVals []string) ([]RunNote, int) {
	rel := NotesRel(skillName)
	fresh := false
	for _, c := range changes {
		if filepath.ToSlash(c.Path) == rel && c.Allowed && c.Kind != "deleted" {
			fresh = true
		}
	}
	if !fresh {
		return nil, 0
	}
	raw, _, err := scope.ReadFileNoFollow(workspace, rel)
	if err != nil {
		return nil, 1
	}
	if len(raw) > maxNotesBytes {
		raw = raw[:maxNotesBytes]
	}
	var notes []RunNote
	dropped := 0
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 4096), maxNotesBytes)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var n RunNote
		dec := json.NewDecoder(strings.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&n); err != nil {
			dropped++
			continue
		}
		n.Kind = strings.TrimSpace(n.Kind)
		if n.Kind != NoteImprove && n.Kind != NoteNeedsOperator {
			dropped++
			continue
		}
		n.Note = clipNote(redactSecrets(redactVals, n.Note), maxNoteChars)
		if n.Note == "" {
			dropped++
			continue
		}
		if len(notes) == maxNotes {
			dropped++
			continue
		}
		n.Fix = clipNote(redactSecrets(redactVals, n.Fix), maxNoteChars)
		n.Target = clipNote(n.Target, maxTargetLen)
		notes = append(notes, n)
	}
	return notes, dropped
}

// engineNote is the engine's own note for a run that failed for a reason
// worth fixing, or nil. A provider limit, an operator's stop, a refusal the
// cascade allows and a skill's declared skip are not: they clear on their own
// or are already the intended outcome. A provider auth failure is something
// only the operator can fix. A failed run with no error text (a scope
// violation, or a skill that reported failure on its own) still gets a note
// naming what went wrong, so improve sees every failure.
func engineNote(rec *ledger.Record) *RunNote {
	if rec == nil || (rec.SkillSuccess != nil && *rec.SkillSuccess) {
		return nil
	}
	e := rec.Error
	if e == "" {
		e = silentFailure(rec)
		if e == "" {
			return nil
		}
	}
	for _, p := range []string{providerLimitedPrefix, ledger.InterruptedPrefix, refusalSkipPrefix, skillSkipPrefix} {
		if strings.HasPrefix(e, p) {
			return nil
		}
	}
	n := &RunNote{Kind: NoteRunFailed, Note: clipNote(e, maxNoteChars), Fix: clipNote(rec.Remedy, maxNoteChars)}
	if strings.HasPrefix(e, providerAuthPrefix) {
		n.Kind = NoteNeedsOperator
	}
	return n
}

// silentFailure describes a failed run whose record carries no error text,
// or returns "" when the run did not fail.
func silentFailure(rec *ledger.Record) string {
	if rec.ScopeOK != nil && !*rec.ScopeOK {
		v := rec.ScopeViolations
		more := ""
		if len(v) > 3 {
			more = fmt.Sprintf(" (+%d more)", len(v)-3)
			v = v[:3]
		}
		return "scope violation: " + strings.Join(v, ", ") + more
	}
	if rec.SkillSuccess != nil && !*rec.SkillSuccess {
		return "skill reported failure with no error text"
	}
	return ""
}

// writeRunNotes files this run's notes in the improve inbox and returns the
// file's workspace-relative path, or "" when there was nothing to file.
func writeRunNotes(workspace string, rec *ledger.Record, notes []RunNote, dropped int, now time.Time) string {
	if n := engineNote(rec); n != nil {
		notes = append(notes, *n)
	}
	if len(notes) == 0 && dropped == 0 {
		return ""
	}
	doc := runNotes{
		RunID:   rec.ID,
		Skill:   rec.Skill,
		At:      now.UTC().Format(time.RFC3339),
		OK:      rec.SkillSuccess != nil && *rec.SkillSuccess,
		Notes:   notes,
		Dropped: dropped,
	}
	if doc.Notes == nil {
		doc.Notes = []RunNote{}
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return ""
	}
	rel := ImproveInboxRel(rec.ID)
	path := filepath.Join(workspace, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return ""
	}
	if err := ledger.WriteFileAtomic(path, append(b, '\n'), 0o644); err != nil {
		return ""
	}
	return rel
}

// clipNote trims s to one line of at most n characters.
func clipNote(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n-3])) + "..."
}
