package scope

import (
	"os"
	"path/filepath"
	"testing"
)

// TestTakeRecordsSymlinkToDir: a skill that symlinks a directory into its own
// output (e.g. scratch/node_modules -> a dependency tree) used to abort the
// post-run snapshot with "read ...: is a directory". The link is now recorded
// by its target and the snapshot succeeds.
func TestTakeRecordsSymlinkToDir(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	mustWrite(t, filepath.Join(outside, "pkg", "index.js"), "x\n")
	mustWrite(t, filepath.Join(root, "diel.toml"), "version = 1\n")
	if err := os.MkdirAll(filepath.Join(root, "output", "sk", "scratch"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "output", "sk", "scratch", "node_modules")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	snap, err := Take(root)
	if err != nil {
		t.Fatalf("Take with a symlinked directory: %v", err)
	}
	target, ok := LinkTarget(snap["output/sk/scratch/node_modules"])
	if !ok || target != outside {
		t.Fatalf("link entry = %q, want link to %q", snap["output/sk/scratch/node_modules"], outside)
	}
	for rel := range snap {
		if filepath.Base(rel) == "index.js" {
			t.Fatalf("snapshot followed the link into %s", rel)
		}
	}
}

// TestRevertSymlinks: an out-of-scope added link is removed without touching
// its target, and a deleted in-scope-before link is put back as a link.
func TestRevertSymlinks(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	mustWrite(t, filepath.Join(outside, "keep.txt"), "keep\n")
	mustWrite(t, filepath.Join(root, "diel.toml"), "version = 1\n")
	if err := os.Symlink("diel.toml", filepath.Join(root, "cfg-link")); err != nil {
		t.Fatal(err)
	}
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := Persist(root, before)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { CleanupSnap(backup) })

	if err := os.Symlink(outside, filepath.Join(root, "evil-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "cfg-link")); err != nil {
		t.Fatal(err)
	}

	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	changes := Diff(before, after, Allowed("own-memory", "sk", "run_1"))
	if len(Violations(changes)) != 2 {
		t.Fatalf("want 2 violations (added link, deleted link), got %v", changes)
	}
	if err := Revert(root, "", backup, before, changes); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, "evil-link")); !os.IsNotExist(err) {
		t.Fatalf("added link still present: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep.txt")); err != nil {
		t.Fatalf("revert touched the link target: %v", err)
	}
	got, err := os.Readlink(filepath.Join(root, "cfg-link"))
	if err != nil || got != "diel.toml" {
		t.Fatalf("deleted link not restored: %q, %v", got, err)
	}
}

// swapForLink replaces whatever is at root/rel with a symlink to target, the
// way a run can with rm -rf rel && ln -s target rel.
func swapForLink(t *testing.T, root, rel, target string) {
	t.Helper()
	abs := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.RemoveAll(abs); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, abs); err != nil {
		t.Fatal(err)
	}
}

// assertNothingWritten fails if the restore wrote anything into dir, the
// target of a link a run planted.
func assertNothingWritten(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("restore wrote into the link target %s: %v", dir, names)
	}
}

// assertRealDir fails unless root/rel is a real directory, not a link to one.
func assertRealDir(t *testing.T, root, rel string) {
	t.Helper()
	info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() {
		t.Fatalf("%s is %s after restore, want a real directory", rel, info.Mode().Type())
	}
}

// TestRevertDirSwappedForSymlink pins #352: a run that replaces a tracked
// directory with a symlink must get a real directory back, with the original
// files inside the workspace. MkdirAll used to follow the link, leave it in
// place and write the backed-up files to wherever it pointed.
func TestRevertDirSwappedForSymlink(t *testing.T) {
	cases := []struct {
		name  string
		dir   string // the tracked directory the run swaps for a link
		file  string // a tracked file under it
		scope string
	}{
		// soul/ is out of scope for own-memory, so the dir change itself is a
		// violation and is reverted along with its files.
		{name: "out-of-scope dir", dir: "soul", file: "soul/SOUL.md", scope: "own-memory"},
		// memory/ is permitted as a parent of memory/skills/sk, so only the
		// files under it are reverted; the restore must still not follow the
		// link that replaced their parent.
		{name: "permitted parent dir", dir: "memory", file: "memory/MEMORY.md", scope: "own-memory"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			outside := t.TempDir()
			mustWrite(t, filepath.Join(root, "diel.toml"), "version = 1\n")
			mustWrite(t, filepath.Join(root, filepath.FromSlash(tc.file)), "original\n")
			before, err := Take(root)
			if err != nil {
				t.Fatal(err)
			}
			backup, err := Persist(root, before)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { CleanupSnap(backup) })

			swapForLink(t, root, tc.dir, outside)

			after, err := Take(root)
			if err != nil {
				t.Fatal(err)
			}
			changes := Diff(before, after, Allowed(tc.scope, "sk", "run_1"))
			if err := Revert(root, "", backup, before, changes); err != nil {
				t.Fatal(err)
			}
			assertRealDir(t, root, tc.dir)
			got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(tc.file)))
			if err != nil || string(got) != "original\n" {
				t.Fatalf("%s not restored inside the workspace: %q, %v", tc.file, got, err)
			}
			assertNothingWritten(t, outside)
		})
	}
}

// TestRevertFileSwappedForSymlink: a tracked file a run replaces with a link
// is put back as a regular file; the backed-up bytes never go through the
// link to its target.
func TestRevertFileSwappedForSymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	mustWrite(t, filepath.Join(root, "diel.toml"), "version = 1\n")
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := Persist(root, before)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { CleanupSnap(backup) })

	swapForLink(t, root, "diel.toml", filepath.Join(outside, "diel.toml"))

	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	changes := Diff(before, after, Allowed("own-memory", "sk", "run_1"))
	if err := Revert(root, "", backup, before, changes); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(filepath.Join(root, "diel.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("diel.toml is %s after restore, want a regular file", info.Mode().Type())
	}
	if got, _ := os.ReadFile(filepath.Join(root, "diel.toml")); string(got) != "version = 1\n" {
		t.Fatalf("diel.toml = %q", got)
	}
	assertNothingWritten(t, outside)
}
