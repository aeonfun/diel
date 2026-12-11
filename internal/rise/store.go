package rise

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// Candidates live as one JSON file per id under memory/candidates/, git-committed
// like the rest of memory. A discovery skill (the propose-work template) writes
// them; `diel rank` reads and orders them.

// CandidatesDir is where candidate work items are stored.
func CandidatesDir(workspace string) string {
	return filepath.Join(workspace, "memory", "candidates")
}

// Load returns every candidate, ranked highest-value first. A file that fails to
// decode is skipped rather than failing the whole read, so one bad candidate does
// not hide the rest.
func Load(workspace string) ([]Candidate, error) {
	ents, err := os.ReadDir(CandidatesDir(workspace))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Candidate
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(CandidatesDir(workspace), e.Name()))
		if err != nil {
			continue
		}
		var c Candidate
		if err := json.Unmarshal(raw, &c); err != nil {
			continue
		}
		if strings.TrimSpace(c.ID) == "" {
			c.ID = strings.TrimSuffix(e.Name(), ".json")
		}
		out = append(out, c)
	}
	return Rank(out), nil
}
