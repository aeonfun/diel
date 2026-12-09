package configtrust

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
)

// An aeon.toml changed while a local run was in flight is never applied as
// is: the runner restores the file as the run started and saves the changed
// version here, beside daemon.env and outside the workspace, where no run
// writes. The operator applies it with `aeon daemon trust-config --held` (or
// drops it with --drop-held). Whether the run is blamed for the change is the
// runner's call (its tool log); the hold is the same either way, so no edit
// of aeon.toml made during a run - [telemetry], [omp], [channels], a skill's
// cron, anything - reaches a later run without the operator's command.

// HeldEdit is one held aeon.toml version.
type HeldEdit struct {
	RunID string `json:"run_id"`
	// File is the held copy's name in HeldDir.
	File string `json:"file"`
	// Base is the sha256 of aeon.toml as the run started: the file the edit
	// was made against. Applying is refused once aeon.toml no longer is it.
	Base string    `json:"base"`
	At   time.Time `json:"at"`
	// Blamed is true when a tool call of the run named aeon.toml (the run
	// failed with a scope violation); false for an operator edit.
	Blamed bool   `json:"blamed"`
	Why    string `json:"why,omitempty"`
}

// HeldDir is the workspace's held-edit directory, beside daemon.env.
func HeldDir(workspace string) string {
	return filepath.Join(filepath.Dir(HoldPath(workspace)), "held")
}

func heldIndex(workspace string) string { return filepath.Join(HeldDir(workspace), "held.json") }

// HeldCommand is the one command that applies the newest held edit.
const HeldCommand = "aeon daemon trust-config --held"

var safeRunID = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// SumBytes is the sha256 hex digest of b (a HeldEdit Base).
func SumBytes(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// HoldEdit saves data (aeon.toml as the run left it) as a held edit of the
// run runID, made against the file whose bytes hash to base. It returns the
// held copy's path.
func HoldEdit(workspace, runID, base string, data []byte, blamed bool, why string, now time.Time) (string, error) {
	dir := HeldDir(workspace)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name := "aeon.toml." + safeRunID.ReplaceAllString(runID, "_")
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		return "", err
	}
	list, _ := PendingHeld(workspace)
	kept := list[:0]
	for _, h := range list {
		if h.File != name {
			kept = append(kept, h)
		}
	}
	kept = append(kept, HeldEdit{RunID: runID, File: name, Base: base, At: now.UTC(), Blamed: blamed, Why: why})
	return p, writeHeld(workspace, kept)
}

// PendingHeld lists the held edits, oldest first.
func PendingHeld(workspace string) ([]HeldEdit, error) {
	raw, err := os.ReadFile(heldIndex(workspace))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []HeldEdit
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("unreadable %s: %v", heldIndex(workspace), err)
	}
	return list, nil
}

// HeldBrief is one line per held edit for status and doctor, or nil.
func HeldBrief(workspace string) []string {
	list, err := PendingHeld(workspace)
	if err != nil {
		return []string{err.Error()}
	}
	var out []string
	for _, h := range list {
		who := "an edit made while it ran (not the run's own write)"
		if h.Blamed {
			who = "the run's own write (scope violation)"
		}
		out = append(out, fmt.Sprintf("aeon.toml edit held from run %s (%s): the file was restored as the run started; review %s, then `%s` to apply it or `aeon daemon trust-config --drop-held` to discard it",
			h.RunID, who, filepath.Join(HeldDir(workspace), h.File), HeldCommand))
	}
	return out
}

// ErrHeldStale is returned when aeon.toml changed after the held edit was
// made: applying it would silently undo the newer change.
var ErrHeldStale = errors.New("aeon.toml changed since the held edit was made")

// ApplyHeld writes the newest held edit over aeon.toml and drops every held
// edit. It refuses a held file that does not parse and one made against an
// aeon.toml that has changed since (ErrHeldStale). The applied edit is
// returned; a zero HeldEdit means nothing was held.
func ApplyHeld(workspace string) (HeldEdit, error) {
	list, err := PendingHeld(workspace)
	if err != nil || len(list) == 0 {
		return HeldEdit{}, err
	}
	h := list[len(list)-1]
	p := filepath.Join(HeldDir(workspace), h.File)
	data, err := os.ReadFile(p)
	if err != nil {
		return h, err
	}
	if _, err := config.Load(p); err != nil {
		return h, fmt.Errorf("held aeon.toml from run %s does not load: %v", h.RunID, err)
	}
	dst := filepath.Join(workspace, "aeon.toml")
	cur, err := os.ReadFile(dst)
	if err != nil {
		return h, err
	}
	if h.Base != "" && SumBytes(cur) != h.Base {
		return h, fmt.Errorf("%w (run %s); copy what you want from %s by hand, then `aeon daemon trust-config --drop-held`", ErrHeldStale, h.RunID, p)
	}
	fi, err := os.Lstat(dst)
	if err != nil {
		return h, err
	}
	if !fi.Mode().IsRegular() {
		return h, fmt.Errorf("%s is not a regular file", dst)
	}
	tmp := dst + ".aeon-held.tmp"
	if err := os.WriteFile(tmp, data, fi.Mode().Perm()); err != nil {
		return h, err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return h, err
	}
	return h, DropHeld(workspace)
}

// DropHeld discards every held edit.
func DropHeld(workspace string) error {
	list, err := PendingHeld(workspace)
	for _, h := range list {
		if strings.ContainsAny(h.File, `/\`) {
			continue
		}
		_ = os.Remove(filepath.Join(HeldDir(workspace), h.File))
	}
	if rmErr := os.Remove(heldIndex(workspace)); rmErr != nil && !os.IsNotExist(rmErr) {
		return rmErr
	}
	return err
}

func writeHeld(workspace string, list []HeldEdit) error {
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	p := heldIndex(workspace)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
