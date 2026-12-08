package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// TestLateWriteAbortsPublish: a process the omp call left running keeps
// writing after the scope check. The scorer call stands in for it here: it
// runs after the revert and the secret scrub and before the commit, the window
// a detached job writes in. Its writes must not be committed: the run records
// them as violations, puts each path back as it was before the run (keeping
// the late bytes in the run's quarantine), and skips the commit.
func TestLateWriteAbortsPublish(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	root := t.TempDir()
	writeInstance(t, root)
	state := filepath.Join(root, "memory", "heartbeat", "state.md")
	mustWrite(t, state, "before\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	note := filepath.Join(root, "memory", "heartbeat", "note.md")
	f := &fakeOMP{
		text:      "Heartbeat: all checks pass",
		scoreJSON: `{"score":5,"correctness":5,"usefulness":5,"strategy_alignment":5,"evidence":5,"scope_compliance":5,"memory_hygiene":5,"channel_formatting":5,"flags":[]}`,
		writeOK:   filepath.Join(root, "memory", "heartbeat", "kept.md"),
		inspect: func(req omp.Request) error {
			if req.NoTools {
				mustWrite(t, note, "late\n")
				mustWrite(t, state, "late\n")
				mustWrite(t, filepath.Join(root, "memory", "MEMORY.md"), "late\n")
			}
			return nil
		},
	}
	g := &pathCaptureGit{}
	rec, runErr := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoNotify: true}, Deps{
		OMP:    f,
		Git:    g,
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	// The aborted publish is the run's failure: returned, and counted by the
	// cron rollup on the first save rather than as a success.
	if runErr == nil || !strings.Contains(runErr.Error(), "publish aborted: 3 path(s)") {
		t.Fatalf("err = %v, want the aborted publish returned", runErr)
	}
	cron, err := ledger.New(root).LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	if rec.Publish != ledger.PublishSkipped {
		t.Fatalf("publish = %q, want skipped", rec.Publish)
	}
	assertOnlyRecordPaths(t, rec, g.paths)
	for _, want := range []string{
		"changed-after-scope:memory/MEMORY.md",
		"changed-after-scope:memory/heartbeat/note.md",
		"changed-after-scope:memory/heartbeat/state.md",
	} {
		if !slices.Contains(rec.ScopeViolations, want) {
			t.Errorf("violations %v lack %s", rec.ScopeViolations, want)
		}
	}
	if rec.ScopeOK == nil || *rec.ScopeOK || rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatalf("scope_ok/skill_success should be false: %v %v", rec.ScopeOK, rec.SkillSuccess)
	}
	if _, err := os.Lstat(note); !os.IsNotExist(err) {
		t.Fatalf("late file kept: %v", err)
	}
	for p, want := range map[string]string{state: "before\n", filepath.Join(root, "memory", "MEMORY.md"): "index\n"} {
		if b, err := os.ReadFile(p); err != nil || string(b) != want {
			t.Fatalf("%s = %q, %v; want %q", p, b, err, want)
		}
	}
	q := filepath.Join(root, ".aeon", rec.ID, "reverted", "memory", "heartbeat", "note.md")
	if b, err := os.ReadFile(q); err != nil || string(b) != "late\n" {
		t.Fatalf("late bytes not quarantined: %q, %v", b, err)
	}
	// The run's own in-scope write is untouched: only the late paths go back.
	if _, err := os.Stat(f.writeOK); err != nil {
		t.Fatalf("in-scope write lost: %v", err)
	}
	if e := cron["heartbeat"]; e.TotalFailures != 1 || e.TotalSuccess != 0 {
		t.Fatalf("cron = %+v, want one counted failure", e)
	}
	log, lerr := os.ReadFile(filepath.Join(root, "memory", "logs", "2026-08-31.md"))
	if lerr != nil || !strings.Contains(string(log), ledger.EngineLogEntry("heartbeat", rec.ID, "failed")) {
		t.Fatalf("engine log = %q (%v), want the entry restated as failed", log, lerr)
	}
}

// TestScrubbedWriteStillPublishes: the engine's own secret scrub rewrites a
// kept file after the scope check, which must not read as a late write.
func TestScrubbedWriteStillPublishes(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("OPENROUTER_API_KEY", "sk-or-scrubme-1234567890")
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	leak := filepath.Join(root, "memory", "heartbeat", "leak.md")
	f := &fakeOMP{
		text: "HEARTBEAT_OK",
		inspect: func(req omp.Request) error {
			if !req.NoTools {
				mustWrite(t, leak, "key sk-or-scrubme-1234567890\n")
			}
			return nil
		},
	}
	g := &pathCaptureGit{}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoScore: true, NoNotify: true}, Deps{
		OMP:    f,
		Git:    g,
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(g.paths) == 0 || rec.Publish == ledger.PublishSkipped {
		t.Fatalf("publish = %q (err %q), want a commit", rec.Publish, rec.Error)
	}
	if b, _ := os.ReadFile(leak); string(b) == "key sk-or-scrubme-1234567890\n" {
		t.Fatalf("leak.md was not scrubbed: %q", b)
	}
}

// TestStrayUnderARecordedReadOnlyDirIsReverted: a stray in a pre-existing
// directory the run left read-only (memory/topics at 0555) is removed after
// the revert unlocks the directory, which then gets its recorded mode back,
// and the run publishes without the stray.
func TestStrayUnderARecordedReadOnlyDirIsReverted(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	for _, tc := range []struct {
		name     string
		recorded os.FileMode
	}{
		{"run made it read-only", 0o755},
		{"read-only before the run", 0o555},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GITHUB_ACTIONS", "")
			root := t.TempDir()
			writeInstance(t, root)
			topics := filepath.Join(root, "memory", "topics")
			mustWrite(t, filepath.Join(topics, "keep.md"), "keep\n")
			if err := os.Chmod(topics, tc.recorded); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(topics, 0o755) })
			cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
			if err != nil {
				t.Fatal(err)
			}
			evil := filepath.Join(topics, "evil.md")
			f := &fakeOMP{
				text:    "HEARTBEAT_OK",
				writeOK: filepath.Join(root, "memory", "heartbeat", "kept.md"),
				inspect: func(req omp.Request) error {
					if req.NoTools {
						return nil
					}
					if err := os.Chmod(topics, 0o755); err != nil {
						return err
					}
					mustWrite(t, evil, "evil\n")
					return os.Chmod(topics, 0o555)
				},
			}
			g := &strayCheckGit{stray: evil}
			rec, runErr := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoScore: true, NoNotify: true}, Deps{
				OMP:    f,
				Git:    g,
				Notify: skipNotify{},
				Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
			})
			if runErr != nil {
				t.Fatalf("run: %v (record error %q)", runErr, rec.Error)
			}
			if rec.Publish == ledger.PublishSkipped || len(g.paths) == 0 {
				t.Fatalf("publish = %q (err %q), want a commit", rec.Publish, rec.Error)
			}
			if g.strayStaged {
				t.Fatalf("committed %v with the stray still on disk", g.paths)
			}
			if !slices.Contains(rec.ScopeViolations, "added:memory/topics/evil.md") {
				t.Fatalf("violations = %v, want the stray recorded", rec.ScopeViolations)
			}
			if _, err := os.Lstat(evil); !os.IsNotExist(err) {
				t.Fatalf("the stray survived the revert: %v", err)
			}
			if b, err := os.ReadFile(filepath.Join(topics, "keep.md")); err != nil || string(b) != "keep\n" {
				t.Fatalf("keep.md = %q, %v", b, err)
			}
			info, err := os.Lstat(topics)
			if err != nil || info.Mode().Perm() != tc.recorded {
				t.Fatalf("memory/topics mode = %v, %v; want the recorded %v", info, err, tc.recorded)
			}
		})
	}
}

// strayCheckGit records the committed paths and whether stray was still on
// disk when the commit staged them: publishing stages whole directories.
type strayCheckGit struct {
	pathCaptureGit
	stray       string
	strayStaged bool
}

func (g *strayCheckGit) Commit(dir string, paths []string, msg string) (bool, error) {
	if _, err := os.Lstat(g.stray); err == nil {
		g.strayStaged = true
	}
	return g.pathCaptureGit.Commit(dir, paths, msg)
}

// TestUnrevertedPathAbortsPublish: a disallowed change the revert cannot undo
// (a deleted file under a pre-existing parent the run made read-only) leaves
// the workspace wrong, and `git add -- <dir>` would publish around it. The run
// must fail closed instead.
func TestUnrevertedPathAbortsPublish(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	t.Setenv("GITHUB_ACTIONS", "")
	root := t.TempDir()
	writeInstance(t, root)
	topics := filepath.Join(root, "memory", "topics")
	keep := filepath.Join(topics, "keep.md")
	mustWrite(t, keep, "keep\n")
	t.Cleanup(func() { _ = os.Chmod(topics, 0o755) })
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeOMP{
		text:    "HEARTBEAT_OK",
		writeOK: filepath.Join(root, "memory", "heartbeat", "kept.md"),
		inspect: func(req omp.Request) error {
			if req.NoTools {
				return nil
			}
			if err := os.Remove(keep); err != nil {
				return err
			}
			return os.Chmod(topics, 0o555)
		},
	}
	g := &pathCaptureGit{}
	rec, runErr := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoScore: true, NoNotify: true}, Deps{
		OMP:    f,
		Git:    g,
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if runErr == nil || !strings.Contains(runErr.Error(), "publish aborted: 1 path(s) could not be reverted") {
		t.Fatalf("err = %v, want the aborted publish returned", runErr)
	}
	if rec.Publish != ledger.PublishSkipped {
		t.Fatalf("publish = %q, want skipped", rec.Publish)
	}
	assertOnlyRecordPaths(t, rec, g.paths)
	for _, p := range g.paths {
		if strings.HasPrefix(p, "memory/topics") {
			t.Fatalf("staged %s, which lost a file", p)
		}
	}
	if !strings.Contains(rec.Error, "publish aborted: 1 path(s) could not be reverted") {
		t.Fatalf("record error = %q", rec.Error)
	}
	if rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatalf("skill_success should be false: %v", rec.SkillSuccess)
	}
	if _, err := os.Stat(keep); !os.IsNotExist(err) {
		t.Fatalf("keep.md should still be missing, as the revert reported: %v", err)
	}
}
