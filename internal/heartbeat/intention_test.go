package heartbeat

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAddListGet(t *testing.T) {
	ws := t.TempDir()
	now := time.Date(2026, 8, 31, 9, 0, 0, 0, time.UTC)
	in, err := Add(ws, "draft a weekly competitor brief", "run-1", now)
	if err != nil {
		t.Fatal(err)
	}
	if in.Status != Open {
		t.Fatalf("new intention status = %q, want open", in.Status)
	}
	list, err := List(ws)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != in.ID {
		t.Fatalf("list = %+v", list)
	}
	got, err := Get(ws, in.ID)
	if err != nil || got.Note != in.Note {
		t.Fatalf("get = %+v err=%v", got, err)
	}
}

// TestAddIdempotent: the same note at the same instant is one intention, not two.
func TestAddIdempotent(t *testing.T) {
	ws := t.TempDir()
	now := time.Date(2026, 8, 31, 9, 0, 0, 0, time.UTC)
	a, _ := Add(ws, "same note", "", now)
	b, _ := Add(ws, "same note", "", now)
	if a.ID != b.ID {
		t.Fatalf("ids differ: %s vs %s", a.ID, b.ID)
	}
	list, _ := List(ws)
	if len(list) != 1 {
		t.Fatalf("want 1 intention, got %d", len(list))
	}
}

// TestSetStatusAndOpenSet: transitions work, an unknown status is rejected, and a
// dropped intention is kept as evidence but excluded from the open set.
func TestSetStatusAndOpenSet(t *testing.T) {
	ws := t.TempDir()
	now := time.Date(2026, 8, 31, 9, 0, 0, 0, time.UTC)
	keep, _ := Add(ws, "keep tending", "", now)
	drop, _ := Add(ws, "abandon this", "", now.Add(time.Second))

	if _, err := SetStatus(ws, keep.ID, Tending, now); err != nil {
		t.Fatal(err)
	}
	if _, err := SetStatus(ws, drop.ID, Dropped, now); err != nil {
		t.Fatal(err)
	}
	if _, err := SetStatus(ws, keep.ID, "sideways", now); err == nil {
		t.Fatal("an unknown status must be rejected")
	}

	all, _ := List(ws)
	if len(all) != 2 {
		t.Fatalf("dropped intention must be kept, got %d total", len(all))
	}
	open, _ := OpenIntentions(ws)
	if len(open) != 1 || open[0].ID != keep.ID {
		t.Fatalf("open set = %+v, want only the tending one", open)
	}
}

func TestSetStatusRejectsPathIDs(t *testing.T) {
	ws := t.TempDir()
	events := filepath.Join(ws, "memory", "events")
	if err := os.MkdirAll(events, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(events, "run_x.json"), []byte(`{"run_id":"run_x","status":"completed"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"../events/run_x", "..", ""} {
		if _, err := SetStatus(ws, id, Done, time.Now()); err == nil {
			t.Errorf("SetStatus(%q) succeeded", id)
		}
	}
	if _, err := os.Stat(filepath.Join(Dir(ws), ".json")); !os.IsNotExist(err) {
		t.Fatalf("intentions/.json written: %v", err)
	}
	// A file whose content names another intention is not that intention.
	if err := os.MkdirAll(Dir(ws), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(Dir(ws), "int-a.json"), []byte(`{"id":"int-b","note":"x","status":"open"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Get(ws, "int-a"); err == nil {
		t.Fatal("Get read a file that holds another intention")
	}
}
