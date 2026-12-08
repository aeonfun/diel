package campaign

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

// Store keeps one JSON file per campaign under memory/campaigns/, beside the
// run records, so campaign state travels with the workspace through git.
type Store struct{ Root string }

func New(workspace string) *Store { return &Store{Root: workspace} }

func (s *Store) Dir() string { return filepath.Join(s.Root, "memory", "campaigns") }

// Path is the campaign's file, workspace-relative form used for git commits.
func (s *Store) Path(id string) string { return filepath.Join(s.Dir(), id+".json") }

// Rel is Path relative to the workspace.
func (s *Store) Rel(id string) string { return filepath.Join("memory", "campaigns", id+".json") }

// Exists reports whether a campaign with id is already stored.
func (s *Store) Exists(id string) bool {
	_, err := os.Stat(s.Path(id))
	return err == nil
}

// Save validates c and writes it atomically.
func (s *Store) Save(c *Campaign) error {
	if err := c.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return ledger.WriteFileAtomic(s.Path(c.ID), append(data, '\n'), 0o644)
}

// Load reads campaign id. A file written by a newer engine is refused.
func (s *Store) Load(id string) (*Campaign, error) {
	if !ValidID(id) {
		return nil, fmt.Errorf("invalid campaign id %q", id)
	}
	data, err := os.ReadFile(s.Path(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no campaign %q (see `aeon campaign list`)", id)
	}
	if err != nil {
		return nil, err
	}
	var c Campaign
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("campaign %s is not valid JSON: %w", id, err)
	}
	if c.Version > SchemaVersion {
		return nil, fmt.Errorf("campaign %s was written by a newer aeon (schema %d, this one reads %d)", id, c.Version, SchemaVersion)
	}
	if c.ID != id {
		return nil, fmt.Errorf("campaign file %s holds id %q", id, c.ID)
	}
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("campaign %s is invalid: %w", id, err)
	}
	return &c, nil
}

// List returns every stored campaign by id. A file that cannot be read is
// reported in bad rather than hiding the rest.
func (s *Store) List() (cs []*Campaign, bad []string, err error) {
	entries, err := os.ReadDir(s.Dir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
			continue
		}
		c, err := s.Load(strings.TrimSuffix(name, ".json"))
		if err != nil {
			bad = append(bad, name+": "+err.Error())
			continue
		}
		cs = append(cs, c)
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].ID < cs[j].ID })
	return cs, bad, nil
}
