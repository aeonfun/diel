package evidence

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// Store keeps one JSON file per scope under memory/evidence/, beside the run
// records, so evidence travels with the workspace through git.
type Store struct{ Root string }

func New(workspace string) *Store { return &Store{Root: workspace} }

func (s *Store) Dir() string { return filepath.Join(s.Root, "memory", "evidence") }

func (s *Store) Path(scope string) string { return filepath.Join(s.Dir(), scope+".json") }

// Rel is Path relative to the workspace, the form git commits take.
func (s *Store) Rel(scope string) string { return filepath.Join("memory", "evidence", scope+".json") }

// Load reads a scope. A scope with no file yet is an empty one, so the first
// claim creates it. A file written by a newer engine is refused.
func (s *Store) Load(scope string) (*File, error) {
	if !ValidID(scope) {
		return nil, fmt.Errorf("invalid evidence scope %q", scope)
	}
	data, err := os.ReadFile(s.Path(scope))
	if errors.Is(err, os.ErrNotExist) {
		return &File{Version: SchemaVersion, Scope: scope}, nil
	}
	if err != nil {
		return nil, err
	}
	var f File
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("evidence %s is not valid JSON: %w", scope, err)
	}
	if f.Version < 1 {
		return nil, fmt.Errorf("evidence %s has schema version %d, want at least 1", scope, f.Version)
	}
	if f.Version > SchemaVersion {
		return nil, fmt.Errorf("evidence %s was written by a newer aeon (schema %d, this one reads %d)", scope, f.Version, SchemaVersion)
	}
	if f.Scope != scope {
		return nil, fmt.Errorf("evidence file %s holds scope %q", scope, f.Scope)
	}
	if err := f.Validate(); err != nil {
		return nil, fmt.Errorf("evidence %s is invalid: %w", scope, err)
	}
	return &f, nil
}

// Save validates f and writes it atomically.
func (s *Store) Save(f *File) error {
	f.Version = SchemaVersion
	if err := f.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return ledger.WriteFileAtomic(s.Path(f.Scope), append(data, '\n'), 0o644)
}

// Scopes lists the scopes that have a file.
func (s *Store) Scopes() ([]string, error) {
	entries, err := os.ReadDir(s.Dir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		n := e.Name()
		if !e.IsDir() && strings.HasSuffix(n, ".json") && ValidID(strings.TrimSuffix(n, ".json")) {
			out = append(out, strings.TrimSuffix(n, ".json"))
		}
	}
	sort.Strings(out)
	return out, nil
}
