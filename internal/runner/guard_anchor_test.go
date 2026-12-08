package runner

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/omp"
)

// A skill that moves the workspace's .git, by a case-only rename (.GIT, the
// same directory on APFS) or to any other path, gets it put back under .git
// as soon as omp exits, and the move is a scope violation (#534). Before,
// the scope check reverted the moved tree as a new path and deleted the
// repository, or, on a case-sensitive filesystem with the tree skipped by
// any casing, left the workspace with no .git at all.
func TestRunPutsBackAMovedGitDir(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "omp")
	mustWrite(t, fake, "#!/bin/sh\nexit 1\n")
	if err := os.Chmod(fake, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AEON_OMP_PATH", fake)
	for _, to := range []string{".GIT", "backup", "memory/heartbeat/git"} {
		t.Run(strings.ReplaceAll(to, "/", "_"), func(t *testing.T) {
			root := t.TempDir()
			writeInstance(t, root)
			config := "[core]\n\tbare = false\n"
			mustWrite(t, filepath.Join(root, ".git", "config"), config)
			mustWrite(t, filepath.Join(root, ".git", "HEAD"), "ref: refs/heads/main\n")
			dst := filepath.Join(root, filepath.FromSlash(to))
			rec := runGuarded(t, root, func(omp.Request) error {
				if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
					return err
				}
				return os.Rename(filepath.Join(root, ".git"), dst)
			})
			wantViolations(t, rec, "moved:.git->"+to)
			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			var top []string
			for _, e := range entries {
				top = append(top, e.Name())
			}
			if !slices.Contains(top, ".git") {
				t.Fatalf(".git is not back under its own name: %v", top)
			}
			for _, f := range []string{"config", "HEAD"} {
				if _, err := os.ReadFile(filepath.Join(root, ".git", f)); err != nil {
					t.Fatalf(".git/%s lost: %v", f, err)
				}
			}
			if b, _ := os.ReadFile(filepath.Join(root, ".git", "config")); string(b) != config {
				t.Fatalf(".git/config = %q", b)
			}
			if to != ".GIT" {
				if _, err := os.Lstat(dst); !os.IsNotExist(err) {
					t.Fatalf("%s is still there: %v", to, err)
				}
			}
		})
	}
}
