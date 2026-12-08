package runner

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scope"
)

// The reported count is the size of the set that is staged: one plan feeds both
// (#391). Directories are restored but never counted, a symlink is staged
// without its target's bytes, and a deletion carries none.
func TestMutationPlanCountMatchesStagedSet(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "internal/a.go"), "package a\n")
	if err := os.MkdirAll(filepath.Join(root, "internal/newdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.go", filepath.Join(root, "internal/link.go")); err != nil {
		t.Fatal(err)
	}
	before := scope.Snapshot{"internal/gone.go": "x"}
	changes := []scope.Change{
		{Path: "internal/a.go", Kind: "added", Allowed: true},
		{Path: "internal/newdir", Kind: "added", Allowed: true},
		{Path: "internal/link.go", Kind: "added", Allowed: true},
		{Path: "internal/gone.go", Kind: "deleted", Allowed: true},
		{Path: "internal/blocked.go", Kind: "added", Allowed: false},
	}
	plan, err := planChangedFiles(root, before, changes, nil)
	if err != nil {
		t.Fatal(err)
	}
	staged, err := readPlanned(root, plan)
	if err != nil {
		t.Fatal(err)
	}
	if got := plannedFileCount(plan); got != 3 || plannedFileCount(staged) != got {
		t.Fatalf("count %d, staged %d, want 3 each", got, plannedFileCount(staged))
	}
	for _, f := range staged {
		if (f.Path == "internal/a.go") != (f.Bytes != nil) {
			t.Fatalf("%s bytes = %q", f.Path, f.Bytes)
		}
	}
}

// countMutations used to skip a change it could not stat and still count it, so
// mutations_staged could claim files that were never staged. Planning now fails
// on it, and a planned file that disappears before it is read fails too.
func TestMutationPlanNeverCountsWhatItCannotStage(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if _, err := planChangedFiles(root, scope.Snapshot{}, []scope.Change{{Path: "internal/missing.go", Kind: "modified", Allowed: true}}, nil); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("an unstatable change must fail planning, got %v", err)
	}
	mustWrite(t, filepath.Join(root, "internal/a.go"), "package a\n")
	plan, err := planChangedFiles(root, scope.Snapshot{}, []scope.Change{{Path: "internal/a.go", Kind: "added", Allowed: true}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "internal/a.go")); err != nil {
		t.Fatal(err)
	}
	if _, err := readPlanned(root, plan); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a planned file gone before staging must fail, got %v", err)
	}
}

// A planned regular file swapped for a symlink before staging is refused, not
// followed: the link could point outside the workspace or at unscrubbed bytes.
func TestStagingRefusesAPlannedFileSwappedForASymlink(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "internal/a.go"), "package a\n")
	plan, err := planChangedFiles(root, scope.Snapshot{}, []scope.Change{{Path: "internal/a.go", Kind: "added", Allowed: true}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	mustWrite(t, outside, "operator secret\n")
	if err := os.Remove(filepath.Join(root, "internal/a.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "internal/a.go")); err != nil {
		t.Fatal(err)
	}
	staged, err := readPlanned(root, plan)
	if err == nil {
		t.Fatalf("a swapped-in symlink was staged: %+v", staged)
	}
}

// tamperNotify rewrites the run's result and deletes a planned source file
// while delivering, so the run reaches the hash-mismatch exit and its staging
// then fails.
type tamperNotify struct {
	root     string
	noTamper bool
}

func (n tamperNotify) Send(_ context.Context, _ channels.Message) channels.Result {
	if n.noTamper {
		_ = os.Remove(filepath.Join(n.root, "internal", "x.go"))
		return channels.Result{Status: "delivered"}
	}
	_ = filepath.WalkDir(filepath.Join(n.root, "output", "coder"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".md") {
			_ = os.WriteFile(p, []byte("tampered\n"), 0o644)
		}
		return nil
	})
	_ = os.Remove(filepath.Join(n.root, "internal", "x.go"))
	return channels.Result{Status: "delivered"}
}

// On the result-hash-mismatch exit, a staging failure used to replace the
// mismatch as the returned error (#391). Both now come back.
func TestTamperedResultKeepsItsCauseWhenStagingFails(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "go.mod"), "module example.com/app\n\ngo 1.24\n")
	mustWrite(t, filepath.Join(root, "internal/keep.go"), "package x\n")
	mustWrite(t, filepath.Join(root, "skills/coder/skill.toml"), "name = \"coder\"\nwrite_scope = \"workspace\"\nrole = \"worker\"\n")
	mustWrite(t, filepath.Join(root, "skills/coder/SKILL.md"), "Improve the engine source.\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["coder"] = config.SkillConfig{Enabled: true, WriteScope: "workspace", Role: "worker"}
	cfg.Channels.Telegram.Enabled = true
	cfg.Grants = map[string]config.Grant{"notify": {Capabilities: []string{"sends_notifications"}}}
	_, err = Run(context.Background(), cfg, Options{Skill: "coder", NoScore: true}, Deps{
		OMP: workspaceSourceOMP{}, Git: &newSkillGit{}, Notify: tamperNotify{root: root},
	})
	if err == nil || !strings.Contains(err.Error(), "result hash mismatch") || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("want both the mismatch and the staging failure, got %v", err)
	}
}

// On the normal exit a staging failure left the record claiming N staged
// mutations it never staged, and dropped the error from it (#391 review).
func TestStagingFailureClearsTheStagedCount(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "go.mod"), "module example.com/app\n\ngo 1.24\n")
	mustWrite(t, filepath.Join(root, "internal/keep.go"), "package x\n")
	mustWrite(t, filepath.Join(root, "skills/coder/skill.toml"), "name = \"coder\"\nwrite_scope = \"workspace\"\nrole = \"worker\"\n")
	mustWrite(t, filepath.Join(root, "skills/coder/SKILL.md"), "Improve the engine source.\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["coder"] = config.SkillConfig{Enabled: true, WriteScope: "workspace", Role: "worker"}
	cfg.Channels.Telegram.Enabled = true
	cfg.Grants = map[string]config.Grant{"notify": {Capabilities: []string{"sends_notifications"}}}
	rec, err := Run(context.Background(), cfg, Options{Skill: "coder", NoScore: true}, Deps{
		OMP: workspaceSourceOMP{}, Git: &newSkillGit{}, Notify: tamperNotify{root: root, noTamper: true},
	})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("want the staging failure returned, got %v", err)
	}
	if rec.MutationsStaged != 0 || rec.MutationsPath != "" || !strings.Contains(rec.Error, "stage mutations:") {
		t.Fatalf("record still claims a staged set: staged=%d path=%q error=%q", rec.MutationsStaged, rec.MutationsPath, rec.Error)
	}
}

// Once the proposal was being written, a later staging failure (restoring the
// checkout) keeps the record's pointer to it; only a failure before anything
// reached memory/proposals clears the count and path (#391 review).
func TestStagingFailureKeepsAWrittenProposal(t *testing.T) {
	t.Parallel()
	for _, written := range []bool{false, true} {
		root := t.TempDir()
		store := ledger.New(root)
		rec := &ledger.Record{ID: "run_x", MutationsStaged: 2, MutationsPath: "memory/proposals/run_x"}
		err := stagingFailed(store, rec, fs.ErrPermission, written, nil)
		if !errors.Is(err, fs.ErrPermission) || !strings.Contains(rec.Error, "stage mutations:") {
			t.Fatalf("written=%v: err=%v rec.Error=%q", written, err, rec.Error)
		}
		kept := rec.MutationsStaged == 2 && rec.MutationsPath == "memory/proposals/run_x"
		if kept != written {
			t.Fatalf("written=%v: staged=%d path=%q", written, rec.MutationsStaged, rec.MutationsPath)
		}
	}
}
