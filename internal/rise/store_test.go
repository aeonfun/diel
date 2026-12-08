package rise

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// put writes one candidate file the way a discovery skill does.
func put(t *testing.T, ws string, c Candidate) {
	t.Helper()
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(CandidatesDir(ws), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(CandidatesDir(ws), c.ID+".json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestStoreLoadRanks(t *testing.T) {
	ws := t.TempDir()
	base := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	put(t, ws, Candidate{ID: "small", Title: "small", Score: Score{Impact: 4}, CreatedAt: base})
	put(t, ws, Candidate{ID: "big", Title: "big", Skill: "digest", Score: Score{Impact: 22}, CreatedAt: base})
	// An out-of-range component ranks as its clamped value.
	put(t, ws, Candidate{ID: "over", Title: "over", Score: Score{Impact: 99}, CreatedAt: base})
	got, err := Load(ws)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3, got %d", len(got))
	}
	// Load returns ranked: "over" (clamped impact 25) then "big" then "small".
	if got[0].ID != "over" || got[1].ID != "big" || got[2].ID != "small" {
		t.Fatalf("rank order wrong: %s %s %s", got[0].ID, got[1].ID, got[2].ID)
	}
}

func TestLoadMissingDir(t *testing.T) {
	got, err := Load(t.TempDir())
	if err != nil || got != nil {
		t.Fatalf("missing dir should be empty, got %+v err %v", got, err)
	}
}
