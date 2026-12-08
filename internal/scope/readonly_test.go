package scope

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func lockTree(t *testing.T, dirs, files []string) {
	t.Helper()
	for _, f := range files {
		if err := os.Chmod(f, 0o444); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range dirs {
		if err := os.Chmod(d, 0o555); err != nil {
			t.Fatal(err)
		}
	}
}

func unlockAll(root string) {
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o755)
		}
		return nil
	})
}

func TestRevertRemovesReadOnlyStrayTree(t *testing.T) {
	root := t.TempDir()
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	stray := filepath.Join(root, "pkg", "mod", "x@v1")
	mustWrite(t, filepath.Join(stray, "sub", "a.go"), "package a\n")
	mustWrite(t, filepath.Join(stray, "b.go"), "package b\n")
	lockTree(t, []string{filepath.Join(stray, "sub"), stray, filepath.Join(root, "pkg", "mod"), filepath.Join(root, "pkg")},
		[]string{filepath.Join(stray, "sub", "a.go"), filepath.Join(stray, "b.go")})
	t.Cleanup(func() { unlockAll(root) })

	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	changes := Diff(before, after, Allowed("own-memory", "heartbeat", "run_1"))
	if err := Revert(root, "", nil, before, changes); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "pkg")); !os.IsNotExist(err) {
		t.Fatalf("read-only stray survived: %v", err)
	}
}

func TestRevertReadOnlyStrayDoesNotFollowSymlinks(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	mustWrite(t, filepath.Join(outside, "keep.txt"), "keep\n")
	if err := os.Chmod(outside, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(outside, 0o755) })
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	stray := filepath.Join(root, "stray")
	mustWrite(t, filepath.Join(stray, "f.txt"), "x\n")
	if err := os.Symlink(outside, filepath.Join(stray, "link")); err != nil {
		t.Fatal(err)
	}
	lockTree(t, []string{stray}, []string{filepath.Join(stray, "f.txt")})
	t.Cleanup(func() { unlockAll(root) })

	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	changes := Diff(before, after, Allowed("own-memory", "heartbeat", "run_1"))
	if err := Revert(root, "", nil, before, changes); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if _, err := os.Lstat(stray); !os.IsNotExist(err) {
		t.Fatalf("stray survived: %v", err)
	}
	info, err := os.Stat(outside)
	if err != nil || info.Mode().Perm() != 0o555 {
		t.Fatalf("symlink target was touched: %v %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep.txt")); err != nil {
		t.Fatalf("symlink target content removed: %v", err)
	}
}

func TestRevertReportsWhatItCouldNotRemove(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	root := t.TempDir()
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(locked, "stray.txt"), "x\n")
	mustWrite(t, filepath.Join(root, "gone.txt"), "x\n")
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	// A snapshot that records no mode for the parent gives the revert no mode
	// to put back, so it leaves the parent alone and the stray stays.
	before["locked"] = "dir"
	changes := Diff(before, after, Allowed("own-memory", "heartbeat", "run_1"))
	revertErr := Revert(root, "", nil, before, changes)
	if revertErr == nil {
		t.Fatal("revert into a read-only pre-existing dir with no recorded mode should fail")
	}
	if got := Unreverted(revertErr); !slices.Equal(got, []string{"locked/stray.txt"}) {
		t.Fatalf("unreverted = %v", got)
	}
	if _, err := os.Lstat(filepath.Join(root, "gone.txt")); !os.IsNotExist(err) {
		t.Fatalf("the removable stray survived: %v", err)
	}
}

// TestRevertUnlocksARecordedReadOnlyParent: a stray in a directory that
// existed before the run, which the run left without owner write, is removed
// and the directory gets its recorded mode back.
func TestRevertUnlocksARecordedReadOnlyParent(t *testing.T) {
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
			root := t.TempDir()
			topics := filepath.Join(root, "memory", "topics")
			mustWrite(t, filepath.Join(topics, "keep.md"), "keep\n")
			if err := os.Chmod(topics, tc.recorded); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { unlockAll(root) })
			before, err := Take(root)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(topics, 0o755); err != nil {
				t.Fatal(err)
			}
			mustWrite(t, filepath.Join(topics, "evil.md"), "evil\n")
			mustWrite(t, filepath.Join(topics, "nest", "deep.md"), "evil\n")
			lockTree(t, []string{filepath.Join(topics, "nest"), topics}, nil)
			after, err := Take(root)
			if err != nil {
				t.Fatal(err)
			}
			changes := Diff(before, after, Allowed("own-memory", "heartbeat", "run_1"))
			if err := Revert(root, "", nil, before, changes); err != nil {
				t.Fatalf("revert: %v (unreverted %v)", err, Unreverted(err))
			}
			for _, p := range []string{"evil.md", "nest"} {
				if _, err := os.Lstat(filepath.Join(topics, p)); !os.IsNotExist(err) {
					t.Fatalf("stray %s survived: %v", p, err)
				}
			}
			if _, err := os.Stat(filepath.Join(topics, "keep.md")); err != nil {
				t.Fatalf("pre-existing file removed: %v", err)
			}
			info, err := os.Lstat(topics)
			if err != nil || info.Mode().Perm() != tc.recorded {
				t.Fatalf("memory/topics mode = %v, %v; want the recorded %v", info, err, tc.recorded)
			}
		})
	}
}

// TestUnlockRecordedParentLeavesOtherDirsAlone: a directory the run created,
// or one the snapshot records without a mode, is never unlocked this way.
func TestUnlockRecordedParentLeavesOtherDirsAlone(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"made", "bare"} {
		if err := os.Mkdir(filepath.Join(root, d), 0o555); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { unlockAll(root) })
	r, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	before := Snapshot{"bare": "dir"}
	for _, d := range []string{"made", "bare"} {
		if relock := unlockRecordedParent(r, d, before); relock != nil {
			t.Fatalf("%s was unlocked", d)
		}
		if info, err := os.Lstat(filepath.Join(root, d)); err != nil || info.Mode().Perm() != 0o555 {
			t.Fatalf("%s mode = %v, %v; want it left 0555", d, info, err)
		}
	}
}

// TestRevertDoesNotUnlockThroughASymlink: a recorded parent swapped for a
// symlink after the scope check, or one reached through a symlinked
// directory, is not unlocked: neither the link's target nor anything inside
// it is touched, and the stray is reported.
func TestRevertDoesNotUnlockThroughASymlink(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	t.Run("parent is a link out of the root", func(t *testing.T) {
		root := t.TempDir()
		outside := t.TempDir()
		mustWrite(t, filepath.Join(outside, "stray.txt"), "keep\n")
		if err := os.Chmod(outside, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(outside, 0o755) })
		locked := filepath.Join(root, "locked")
		if err := os.Mkdir(locked, 0o755); err != nil {
			t.Fatal(err)
		}
		before, err := Take(root)
		if err != nil {
			t.Fatal(err)
		}
		mustWrite(t, filepath.Join(locked, "stray.txt"), "x\n")
		after, err := Take(root)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(locked); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, locked); err != nil {
			t.Fatal(err)
		}
		changes := Diff(before, after, Allowed("own-memory", "heartbeat", "run_1"))
		revertErr := Revert(root, "", nil, before, changes)
		if got := Unreverted(revertErr); !slices.Equal(got, []string{"locked/stray.txt"}) {
			t.Fatalf("unreverted = %v (err %v)", got, revertErr)
		}
		if info, err := os.Stat(outside); err != nil || info.Mode().Perm() != 0o555 {
			t.Fatalf("link target mode = %v, %v; want it left 0555", info, err)
		}
		if _, err := os.Stat(filepath.Join(outside, "stray.txt")); err != nil {
			t.Fatalf("a file behind the link was removed: %v", err)
		}
	})
	t.Run("a link on the way to the parent", func(t *testing.T) {
		root := t.TempDir()
		locked := filepath.Join(root, "deep", "locked")
		if err := os.MkdirAll(locked, 0o755); err != nil {
			t.Fatal(err)
		}
		before, err := Take(root)
		if err != nil {
			t.Fatal(err)
		}
		mustWrite(t, filepath.Join(locked, "stray.txt"), "x\n")
		after, err := Take(root)
		if err != nil {
			t.Fatal(err)
		}
		// deep becomes a link to a real directory inside the root, whose
		// locked/ is read-only: os.Root alone would follow it.
		moved := filepath.Join(root, "real")
		if err := os.Rename(filepath.Join(root, "deep"), moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("real", filepath.Join(root, "deep")); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(moved, "locked"), 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { unlockAll(root) })
		changes := Diff(before, after, Allowed("own-memory", "heartbeat", "run_1"))
		revertErr := Revert(root, "", nil, before, changes)
		if got := Unreverted(revertErr); !slices.Equal(got, []string{"deep/locked/stray.txt"}) {
			t.Fatalf("unreverted = %v (err %v)", got, revertErr)
		}
		if info, err := os.Lstat(filepath.Join(moved, "locked")); err != nil || info.Mode().Perm() != 0o555 {
			t.Fatalf("directory behind the link mode = %v, %v; want it left 0555", info, err)
		}
	})
}

func TestRevertReportsAnUnrestorableEdit(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "docs")
	mustWrite(t, filepath.Join(dir, "edited.md"), "original\n")
	mustWrite(t, filepath.Join(dir, "deleted.md"), "original\n")
	mustWrite(t, filepath.Join(dir, "readonly.md"), "original\n")
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := Persist(root, before)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { CleanupSnap(backup) })
	mustWrite(t, filepath.Join(dir, "edited.md"), "tampered\n")
	mustWrite(t, filepath.Join(dir, "readonly.md"), "tampered\n")
	if err := os.Remove(filepath.Join(dir, "deleted.md")); err != nil {
		t.Fatal(err)
	}
	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	// A file the run made read-only is still restored in place, but a
	// non-empty directory where an edited file was cannot be removed from a
	// directory the engine cannot write to, so that edit stays unrestored.
	if err := os.Chmod(filepath.Join(dir, "readonly.md"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "edited.md")); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, "edited.md", "keep"), "x\n")
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	changes := Diff(before, after, Allowed("own-memory", "heartbeat", "run_1"))
	revertErr := Revert(root, "", backup, before, changes)
	got := Unreverted(revertErr)
	slices.Sort(got)
	if want := []string{"docs/deleted.md", "docs/edited.md"}; !slices.Equal(got, want) {
		t.Fatalf("unreverted = %v, want %v (err %v)", got, want, revertErr)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "readonly.md")); err != nil || string(b) != "original\n" {
		t.Fatalf("read-only edit not restored: %q, %v", b, err)
	}
}

func TestRevertLeavesAHardLinkedFileModeAlone(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file modes")
	}
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "tool")
	mustWrite(t, outside, "#!/bin/sh\n")
	mode := os.FileMode(0o555) | os.ModeSetuid
	if err := os.Chmod(outside, mode); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(outside); err != nil || info.Mode()&os.ModeSetuid == 0 {
		mode = 0o555
		if err := os.Chmod(outside, mode); err != nil {
			t.Fatal(err)
		}
	}
	// The second stray sits in a pre-existing directory the run made
	// read-only, so the revert unlocks that directory, never the file.
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(root, "stray"), filepath.Join(locked, "stray")} {
		if err := os.Link(outside, p); err != nil {
			t.Skipf("hard links unavailable: %v", err)
		}
	}
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	changes := Diff(before, after, Allowed("own-memory", "heartbeat", "run_1"))
	if err := Revert(root, "", nil, before, changes); err != nil {
		t.Fatalf("revert: %v", err)
	}
	for _, p := range []string{filepath.Join(root, "stray"), filepath.Join(locked, "stray")} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("stray %s survived: %v", p, err)
		}
	}
	info, err := os.Stat(outside)
	if err != nil || info.Mode() != mode {
		t.Fatalf("outside file mode = %v, %v; want %v", info, err, mode)
	}
}
