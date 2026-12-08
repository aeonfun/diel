package due

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSemanticKeyNormalizes(t *testing.T) {
	a := SemanticKey("aeonfun/aeon", "#123", "issues.opened", "Fix the login bug!")
	b := SemanticKey("AEONFUN/AEON", "  #123 ", "issues.opened", "fix   the login bug")
	if a != b {
		t.Fatalf("cosmetic differences should collapse: %s != %s", a, b)
	}
	if a == "" {
		t.Fatal("non-empty parts must yield a key")
	}
	// A different subject is a different key.
	if c := SemanticKey("aeonfun/aeon", "#124", "issues.opened", "Fix the login bug!"); c == a {
		t.Fatal("a different number must not collide")
	}
}

func TestSemanticKeyEmptySlotsDoNotCollide(t *testing.T) {
	// {repo, "", problem, ""} must differ from {repo, subject, problem, ""}: empty
	// parts are kept as slots, not dropped.
	x := SemanticKey("repo", "", "prob", "")
	y := SemanticKey("repo", "subj", "prob", "")
	if x == y {
		t.Fatal("empty vs filled subject must not collide")
	}
	if SemanticKey("", "", "", "") != "" {
		t.Fatal("all-empty must yield empty key")
	}
}

func TestDedupeStoreWindow(t *testing.T) {
	ws := t.TempDir()
	s := NewDedupeStore(ws)
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)
	key := SemanticKey("repo", "#1", "issues.opened", "title")

	// First sighting: not seen before.
	if seen, err := s.Seen(key, "repo issues.opened #1 title", now, 0); err != nil || seen {
		t.Fatalf("first sighting should be unseen: seen=%v err=%v", seen, err)
	}
	// Within the window: seen.
	if seen, err := s.Seen(key, "", now.Add(time.Hour), 0); err != nil || !seen {
		t.Fatalf("repeat within window should be seen: seen=%v err=%v", seen, err)
	}
	// Past the window: unseen again.
	if seen, err := s.Seen(key, "", now.Add(DedupeWindow+time.Hour), 0); err != nil || seen {
		t.Fatalf("repeat past window should be unseen: seen=%v err=%v", seen, err)
	}

	if files, err := os.ReadDir(s.dir()); err != nil || len(files) != 1 {
		t.Fatalf("expected one entry on disk, got %d (err %v)", len(files), err)
	}
	e, err := s.Entry(key)
	if err != nil || e == nil || e.Count != 3 {
		t.Fatalf("expected an entry with count 3, got %+v (err %v)", e, err)
	}
	if e.Label != "repo issues.opened #1 title" {
		t.Fatalf("label should persist from first sighting: %q", e.Label)
	}
}

func TestDedupePrune(t *testing.T) {
	ws := t.TempDir()
	s := NewDedupeStore(ws)
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)
	old := SemanticKey("repo", "#old", "x", "")
	fresh := SemanticKey("repo", "#fresh", "x", "")
	if _, err := s.Seen(old, "", now.Add(-2*DedupeWindow), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Seen(fresh, "", now, 0); err != nil {
		t.Fatal(err)
	}
	removed, err := s.Prune(now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("expected 1 pruned, got %d", removed)
	}
	if _, err := os.Stat(filepath.Join(ws, "memory", "dedupe", old+".json")); !os.IsNotExist(err) {
		t.Fatal("stale entry should be gone")
	}
	if _, err := os.Stat(filepath.Join(ws, "memory", "dedupe", fresh+".json")); err != nil {
		t.Fatal("fresh entry should remain")
	}
}

// TestDedupeRestore: Restore puts a key back to the entry kept before Seen, so
// a sighting whose work failed does not dedupe the retry.
func TestDedupeRestore(t *testing.T) {
	s := NewDedupeStore(t.TempDir())
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)
	key := SemanticKey("repo", "#1", "issues.opened", "title")

	// First sighting, then released: the next one is unseen again.
	prev, err := s.Entry(key)
	if err != nil || prev != nil {
		t.Fatalf("Entry before any sighting = %+v, %v", prev, err)
	}
	if _, err := s.Seen(key, "l", now, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.Restore(key, prev); err != nil {
		t.Fatal(err)
	}
	if seen, err := s.Seen(key, "l", now.Add(time.Minute), 0); err != nil || seen {
		t.Fatalf("after a release the sighting is unseen: seen=%v err=%v", seen, err)
	}

	// A sighting past the window, released: the older entry comes back as it was.
	old, err := s.Entry(key)
	if err != nil || old == nil {
		t.Fatalf("Entry = %+v, %v", old, err)
	}
	if _, err := s.Seen(key, "l", now.Add(DedupeWindow+time.Hour), 0); err != nil {
		t.Fatal(err)
	}
	if err := s.Restore(key, old); err != nil {
		t.Fatal(err)
	}
	got, err := s.Entry(key)
	if err != nil || got == nil || got.Count != old.Count || !got.LastSeen.Equal(old.LastSeen) {
		t.Fatalf("Restore = %+v, want %+v", got, old)
	}
	if err := s.Forget(key); err != nil {
		t.Fatal(err)
	}
	if err := s.Forget(key); err != nil {
		t.Fatalf("Forget of a missing key: %v", err)
	}
	if e, _ := s.Entry(key); e != nil {
		t.Fatalf("Forget left %+v", e)
	}
}
