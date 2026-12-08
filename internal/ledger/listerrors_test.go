package ledger

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A single corrupt event file must not hide the runs that decode fine (issue #146):
// List silently dropped it, making a corrupt ledger indistinguishable from an empty
// one. ListWithErrors keeps the valid history and surfaces the bad record.
func TestListWithErrorsSurfacesCorruptRecords(t *testing.T) {
	s := New(t.TempDir())
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	good := &Record{
		ID:        NewID("heartbeat", now),
		Skill:     "heartbeat",
		Status:    StatusCompleted,
		Executor:  "local",
		CreatedAt: now,
	}
	if err := s.Save(good); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.EventsDir(), "corrupt.json"), []byte("{ not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	recs, bad, err := s.ListWithErrors()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 {
		t.Fatalf("valid records = %d, want 1 (corrupt file must not hide history)", len(recs))
	}
	if len(bad) != 1 {
		t.Fatalf("bad records = %d, want 1", len(bad))
	}
	if bad[0].ID != "corrupt" || bad[0].Err == nil {
		t.Fatalf("bad record = %+v, want id=corrupt with a decode error", bad[0])
	}

	// List stays the lossy wrapper so its many callers never fail closed on one bad file.
	list, err := s.List()
	if err != nil {
		t.Fatalf("List returned err on a corrupt file: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("List = %d, want 1", len(list))
	}
}
