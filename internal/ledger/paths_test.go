package ledger

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStorePathIsWorkspaceRelative(t *testing.T) {
	ws := t.TempDir()
	if got := StorePath(ws, filepath.Join(ws, "output", "digest", "run_x.md")); got != "output/digest/run_x.md" {
		t.Fatalf("StorePath = %q", got)
	}
	outside := filepath.Join(t.TempDir(), "x.md")
	if got := StorePath(ws, outside); got != outside {
		t.Fatalf("a path outside the workspace is kept as given, got %q", got)
	}
	if got := LocalPath(ws, "output/digest/run_x.md"); got != filepath.Join(ws, "output", "digest", "run_x.md") {
		t.Fatalf("LocalPath(relative) = %q", got)
	}
}

// A record written before paths were stored relative holds the absolute path
// on the machine that ran it. On another checkout (an Actions run read on the
// laptop) it is read from this workspace's output/ dir.
func TestLocalPathReadsAnotherMachinesAbsolutePath(t *testing.T) {
	ws := t.TempDir()
	local := filepath.Join(ws, "output", "digest", "run_x.md")
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(local, []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := "/home/runner/work/inst/inst/output/digest/run_x.md"
	if got := LocalPath(ws, runner); got != local {
		t.Fatalf("LocalPath(runner path) = %q, want %q", got, local)
	}
	// An absolute path that exists here is used as is.
	if got := LocalPath(ws, local); got != local {
		t.Fatalf("LocalPath(existing) = %q", got)
	}
	// One with no local copy either is left alone.
	if got := LocalPath(ws, "/home/runner/work/inst/inst/output/digest/gone.md"); got != "/home/runner/work/inst/inst/output/digest/gone.md" {
		t.Fatalf("LocalPath(missing) = %q", got)
	}
}

// Re-saving a passing verify record on a checkout other than the one that ran
// it (a reaction on the laptop to an Actions run) must not flip it to a
// failure because the recorded path is not a file there.
func TestVerifierVerdictReadsRelativeAndForeignPaths(t *testing.T) {
	for _, stored := range []string{"output/verify/run_v.md", "/home/runner/work/inst/inst/output/verify/run_v.md"} {
		ws := t.TempDir()
		p := filepath.Join(ws, "output", "verify", "run_v.md")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("status: PASSED\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		s := New(ws)
		r := &Record{ID: "run_v", Skill: "verify", ResultPath: stored, SkillSuccess: Bool(true)}
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.Load("run_v"); got.SkillSuccess == nil || !*got.SkillSuccess {
			t.Fatalf("%s: a passing verify record flipped on re-save", stored)
		}
	}
}

// A tick-budget deferral is a policy skip that never dispatched: the cron
// rollup, live or rebuilt, ignores it, so the skill stays due.
func TestTickDeferralLeavesCronAlone(t *testing.T) {
	s := New(t.TempDir())
	at := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	ok := &Record{ID: "run_a", Skill: "digest", Status: StatusCompleted, SkillSuccess: Bool(true), CreatedAt: at, CompletedAt: &at}
	if err := s.Save(ok); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchCron("digest", ok); err != nil {
		t.Fatal(err)
	}
	later := at.Add(15 * time.Minute)
	def := &Record{ID: "run_b", Skill: "digest", Status: StatusCompleted, SkillSuccess: Bool(false), Error: TickBudgetPrefix + " deferred to the next tick", CreatedAt: later, CompletedAt: &later}
	if !IsPolicySkip(def.Error) || !IsTickDeferral(def) {
		t.Fatal("a tick deferral must be a policy skip")
	}
	if err := s.Save(def); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchCron("digest", def); err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		m, err := s.LoadCron()
		if err != nil {
			t.Fatal(err)
		}
		e := m["digest"]
		if e.LastRunID != "run_a" || e.TotalRuns != 1 || e.ConsecutiveFails != 0 || !e.LastDispatch.Equal(at) {
			t.Fatalf("%s: cron entry moved for a deferral: %+v", when, e)
		}
	}
	check("live")
	if err := s.RebuildCron(); err != nil {
		t.Fatal(err)
	}
	check("rebuilt")
}
