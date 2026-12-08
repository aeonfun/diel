// Package heartbeat holds the durable groundwork the self-directed loop (§17,
// Phase C) will ride on, built now in Phase B so the systems that watch and bound
// the loop exist before it does: a place to store an intention, and a self-
// scheduled next wake with a floor so the loop cannot spin.
//
// Nothing here decides or acts. It is state and its invariants only. The loop is
// deliberately not built here; it ships last.
package heartbeat

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// Status is where an intention sits in its short life.
type Status string

const (
	Open    Status = "open"    // formed, not yet acted on
	Tending Status = "tending" // actively being advanced
	Done    Status = "done"    // satisfied
	Dropped Status = "dropped" // abandoned; kept as evidence, not deleted
)

var validStatus = map[Status]bool{Open: true, Tending: true, Done: true, Dropped: true}

// Intention is one small sub-goal the loop forms under STRATEGY.md and SOUL.md.
// It never encodes a new top-level goal - only a step beneath the north-star.
type Intention struct {
	ID        string    `json:"id"`
	Note      string    `json:"note"`
	Status    Status    `json:"status"`
	SourceRun string    `json:"source_run,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Dir is the committed home of the intention store.
func Dir(workspace string) string {
	return filepath.Join(workspace, "memory", "intentions")
}

func path(workspace, id string) string {
	return filepath.Join(Dir(workspace), id+".json")
}

// NewID derives a stable id from the note and creation time, so the same
// intention formed at the same instant is idempotent rather than duplicated.
func NewID(note string, now time.Time) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(note)))
	return "int-" + now.UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(sum[:3])
}

// Add stores a new open intention. It is idempotent on (note, now): re-adding the
// same note at the same time returns the existing one rather than duplicating.
func Add(workspace, note, sourceRun string, now time.Time) (Intention, error) {
	note = strings.TrimSpace(note)
	if note == "" {
		return Intention{}, fmt.Errorf("intention: empty note")
	}
	id := NewID(note, now)
	if existing, err := Get(workspace, id); err == nil {
		return existing, nil
	}
	in := Intention{
		ID:        id,
		Note:      note,
		Status:    Open,
		SourceRun: sourceRun,
		CreatedAt: now.UTC(),
		UpdatedAt: now.UTC(),
	}
	return in, save(workspace, in)
}

// Get loads one intention by id. The id comes from the operator or from the
// loop's model output, so it must name one file in the intentions dir and that
// file must be the intention it names: `intentions done ../events/<run>` read
// a run record as an intention and saved it back as intentions/.json.
func Get(workspace, id string) (Intention, error) {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\\`) {
		return Intention{}, fmt.Errorf("intention: invalid id %q", id)
	}
	raw, err := os.ReadFile(path(workspace, id))
	if err != nil {
		return Intention{}, err
	}
	var in Intention
	if err := json.Unmarshal(raw, &in); err != nil {
		return Intention{}, err
	}
	if in.ID != id {
		return Intention{}, fmt.Errorf("intention: %s does not hold intention %s", filepath.Base(path(workspace, id)), id)
	}
	return in, nil
}

// List returns every intention, newest first.
func List(workspace string) ([]Intention, error) {
	ents, err := os.ReadDir(Dir(workspace))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Intention
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		in, err := Get(workspace, strings.TrimSuffix(e.Name(), ".json"))
		if err != nil {
			continue
		}
		out = append(out, in)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// Open returns only the intentions still in play (open or tending), the set the
// loop chooses among.
func OpenIntentions(workspace string) ([]Intention, error) {
	all, err := List(workspace)
	if err != nil {
		return nil, err
	}
	var out []Intention
	for _, in := range all {
		if in.Status == Open || in.Status == Tending {
			out = append(out, in)
		}
	}
	return out, nil
}

// SetStatus transitions an intention. A dropped or done intention is kept, not
// deleted, so a rejection stays evidence.
func SetStatus(workspace, id string, status Status, now time.Time) (Intention, error) {
	if !validStatus[status] {
		return Intention{}, fmt.Errorf("intention: %q is not a valid status", status)
	}
	in, err := Get(workspace, id)
	if err != nil {
		return Intention{}, err
	}
	in.Status = status
	in.UpdatedAt = now.UTC()
	return in, save(workspace, in)
}

func save(workspace string, in Intention) error {
	if err := os.MkdirAll(Dir(workspace), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(in, "", "  ")
	if err != nil {
		return err
	}
	return ledger.WriteFileAtomic(path(workspace, in.ID), append(raw, '\n'), 0o644)
}
