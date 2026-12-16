package ledger

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// MovesCircuit reports whether rec's outcome moves its skill's failure streak
// (CronEntry.ConsecutiveFails), which opens the circuit breaker. Only unattended
// runs do: scheduled, reactive, event, delegated and heartbeat runs. A run the
// operator started by hand (manual, or a resume) counts in the totals and the
// health ranking, but its failure does not pause the schedule; its success
// still ends a streak, since it shows the skill works again.
func MovesCircuit(rec *Record) bool {
	// A shadow investigation is a manual, non-delivering dry run; its outcome must
	// not end or extend a real scan's failure streak. Manual runs already do not
	// move the circuit, but shadow is guarded explicitly in case one is triggered
	// another way.
	return !StartedByHand(rec) && !rec.Shadow
}

// StartedByHand reports whether the operator started rec itself: a manual
// run or a resume. Every other trigger (schedule, reactive, event, heartbeat,
// delegate) and a record with no trigger kind is unattended.
func StartedByHand(rec *Record) bool {
	switch rec.TriggerKind {
	case "manual", "resume":
		return true
	}
	return false
}

// CircuitReset is an operator's `diel circuit reset`: from At on, the
// skill's failure streak starts again from zero. Each is its own file beside
// the run records, so RebuildCron replays it in order (a reset survives a
// rebuild) and two writers never conflict on it.
type CircuitReset struct {
	Skill string    `json:"skill"`
	At    time.Time `json:"at"`
}

// ResetsDir holds the circuit reset markers. ListWithErrors skips directories,
// so they are never read as runs.
func (s *Store) ResetsDir() string { return filepath.Join(s.EventsDir(), "resets") }

// ResetCircuit clears skill's failure streak in cron-state and records the
// reset marker RebuildCron honours. It returns the workspace-relative paths it
// wrote, for the caller's commit.
func (s *Store) ResetCircuit(skill string, at time.Time) ([]string, error) {
	if !validID(skill) {
		return nil, fmt.Errorf("invalid skill name %q", skill)
	}
	r := CircuitReset{Skill: skill, At: at.UTC()}
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(s.ResetsDir(), 0o755); err != nil {
		return nil, err
	}
	name := r.At.Format("20060102T150405Z") + "_" + skill + ".json"
	if err := WriteFileAtomic(filepath.Join(s.ResetsDir(), name), append(raw, '\n'), 0o644); err != nil {
		return nil, err
	}
	m, err := s.LoadCron()
	if err != nil {
		return nil, err
	}
	if e, ok := m[skill]; ok {
		m[skill] = applyCircuitReset(e)
		out, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return nil, err
		}
		if err := WriteFileAtomic(s.CronPath(), append(out, '\n'), 0o644); err != nil {
			return nil, err
		}
	}
	return []string{filepath.Join("memory", "cron-state.json"), filepath.Join("memory", "events", "resets", name)}, nil
}

// CircuitResets lists the recorded resets, oldest first. A marker that does
// not decode is skipped: it only ever clears a streak.
func (s *Store) CircuitResets() ([]CircuitReset, error) {
	ents, err := os.ReadDir(s.ResetsDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []CircuitReset
	for _, e := range ents {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.ResetsDir(), e.Name()))
		if err != nil {
			continue
		}
		var r CircuitReset
		if json.Unmarshal(raw, &r) != nil || r.Skill == "" || r.At.IsZero() {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.Before(out[j].At)
		}
		return out[i].Skill < out[j].Skill
	})
	return out, nil
}

// applyCircuitReset ends a skill's failure streak, closing its circuit.
func applyCircuitReset(e CronEntry) CronEntry {
	e.ConsecutiveFails = 0
	return e
}
