package ledger

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func corruptCopies(t *testing.T, s *Store) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(s.Root, ".diel", "cron-state.corrupt-*.json"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// healStore saves one finished run, writes bad as the cron file, and returns
// the store.
func healStore(t *testing.T, bad string) *Store {
	t.Helper()
	s := New(t.TempDir())
	now := time.Now().UTC()
	ok := true
	r := &Record{ID: "run_1", Skill: "heartbeat", Status: StatusCompleted, SkillSuccess: &ok, ScopeOK: &ok, CreatedAt: now, CompletedAt: &now, UpdatedAt: now}
	if err := s.Save(r); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(s.CronPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.CronPath(), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	return s
}

var unparseableCron = map[string]string{
	"conflict markers": "<<<<<<< HEAD\n{\"heartbeat\": {}}\n=======\n{}\n>>>>>>> origin/main\n",
	"empty":            "",
	"truncated":        "{\n  \"heartbeat\": {\n    \"total_runs\": 3,",
}

func TestLoadCronRebuildsUnparseableFile(t *testing.T) {
	for name, bad := range unparseableCron {
		t.Run(name, func(t *testing.T) {
			s := healStore(t, bad)
			m, err := s.LoadCron()
			if err != nil {
				t.Fatalf("LoadCron must rebuild an unparseable file, got %v", err)
			}
			if m["heartbeat"].TotalRuns != 1 {
				t.Fatalf("rebuilt state should come from the run records: %+v", m["heartbeat"])
			}
			kept := corruptCopies(t, s)
			if len(kept) != 1 {
				t.Fatalf("want one kept copy, got %v", kept)
			}
			got, err := os.ReadFile(kept[0])
			if err != nil || string(got) != bad {
				t.Fatalf("kept copy must hold the original bytes: %q, %v", got, err)
			}
			if err := s.CheckCron(); err != nil {
				t.Fatalf("file should parse after the rebuild: %v", err)
			}
		})
	}
}

func TestTouchCronRebuildsUnparseableFile(t *testing.T) {
	for name, bad := range unparseableCron {
		t.Run(name, func(t *testing.T) {
			s := healStore(t, bad)
			now := time.Now().UTC().Add(time.Minute)
			ok := true
			r := &Record{ID: "run_2", Skill: "heartbeat", Status: StatusCompleted, SkillSuccess: &ok, ScopeOK: &ok, CreatedAt: now, CompletedAt: &now, UpdatedAt: now}
			if err := s.Save(r); err != nil {
				t.Fatal(err)
			}
			if err := s.TouchCron("heartbeat", r); err != nil {
				t.Fatalf("TouchCron must rebuild an unparseable file, got %v", err)
			}
			m, err := s.LoadCron()
			if err != nil {
				t.Fatal(err)
			}
			if m["heartbeat"].TotalRuns != 2 {
				t.Fatalf("want both runs counted once: %+v", m["heartbeat"])
			}
			if len(corruptCopies(t, s)) != 1 {
				t.Fatal("want one kept copy")
			}
		})
	}
}

func TestLoadCronLeavesValidFileAlone(t *testing.T) {
	s := healStore(t, "{}\n")
	m, err := s.LoadCron()
	if err != nil || len(m) != 0 {
		t.Fatalf("valid file must load as written, not be rebuilt from the ledger: %v %v", m, err)
	}
	if got := corruptCopies(t, s); len(got) != 0 {
		t.Fatalf("valid file left a copy: %v", got)
	}
	if _, err := os.Stat(filepath.Join(s.Root, ".diel")); !os.IsNotExist(err) {
		t.Fatalf("valid file must not touch .diel: %v", err)
	}
}

func TestLoadCronMissingFileIsEmpty(t *testing.T) {
	s := New(t.TempDir())
	m, err := s.LoadCron()
	if err != nil || len(m) != 0 {
		t.Fatalf("%v %v", m, err)
	}
}

// A rebuild that cannot read the ledger must surface the parse error and keep
// the original file: hiding it would leave the instance silently wrong.
func TestLoadCronReportsFailedRebuild(t *testing.T) {
	s := healStore(t, "<<<<<<< HEAD\n")
	if err := os.RemoveAll(s.EventsDir()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.EventsDir(), []byte("not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := s.LoadCron()
	if err == nil || !strings.Contains(err.Error(), "rebuild from run records failed") {
		t.Fatalf("want the rebuild failure reported, got %v", err)
	}
	if raw, _ := os.ReadFile(s.CronPath()); string(raw) != "<<<<<<< HEAD\n" {
		t.Fatalf("failed rebuild must leave the file as it was: %q", raw)
	}
}

// If the unparseable bytes cannot be kept, the file is not overwritten.
func TestLoadCronDoesNotOverwriteWithoutCopy(t *testing.T) {
	s := healStore(t, "<<<<<<< HEAD\n")
	if err := os.WriteFile(filepath.Join(s.Root, ".diel"), []byte("a file, not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoadCron(); err == nil || !strings.Contains(err.Error(), "keeping a copy failed") {
		t.Fatalf("want the copy failure reported, got %v", err)
	}
	if raw, _ := os.ReadFile(s.CronPath()); string(raw) != "<<<<<<< HEAD\n" {
		t.Fatalf("file overwritten without a copy: %q", raw)
	}
}
