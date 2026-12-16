package scope

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func modeTestRoot(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("unix permission bits")
	}
	return t.TempDir()
}

func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func modeOfPath(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func snapshotAndPersist(t *testing.T, root string) (Snapshot, *Backup) {
	t.Helper()
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := Persist(root, before)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { CleanupSnap(backup) })
	return before, backup
}

func TestRevertRestoresDeletedExecutableMode(t *testing.T) {
	root := modeTestRoot(t)
	script := filepath.Join(root, "scripts", "run.sh")
	mustWrite(t, script, "#!/bin/sh\n")
	chmod(t, script, 0o755)
	before, backup := snapshotAndPersist(t, root)

	if err := os.Remove(script); err != nil {
		t.Fatal(err)
	}
	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	changes := Diff(before, after, nil)
	if err := Revert(root, "", backup, before, changes); err != nil {
		t.Fatal(err)
	}
	if got := modeOfPath(t, script); got != 0o755 {
		t.Fatalf("restored mode = %o, want 755", got)
	}
}

func TestChmodOnlyIsReportedAndReverted(t *testing.T) {
	root := modeTestRoot(t)
	script := filepath.Join(root, "scripts", "run.sh")
	mustWrite(t, script, "#!/bin/sh\n")
	chmod(t, script, 0o755)
	before, backup := snapshotAndPersist(t, root)

	for _, mode := range []os.FileMode{0o777, 0o600, 0o400, 0o755 | os.ModeSetuid} {
		chmod(t, script, mode)
		after, err := Take(root)
		if err != nil {
			t.Fatal(err)
		}
		changes := Diff(before, after, nil)
		if len(changes) != 1 || changes[0].Path != "scripts/run.sh" || changes[0].Kind != "modified" || changes[0].Allowed {
			t.Fatalf("mode %v: changes = %+v", mode, changes)
		}
		if err := Revert(root, "", backup, before, changes); err != nil {
			t.Fatal(err)
		}
		if got := modeOfPath(t, script); got != 0o755 {
			t.Fatalf("mode %v: reverted to %o, want 755", mode, got)
		}
	}
	final, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	if c := Diff(before, final, nil); len(c) != 0 {
		t.Fatalf("after reverts, changes = %+v", c)
	}
}

func TestSetuidBitIsTracked(t *testing.T) {
	root := modeTestRoot(t)
	bin := filepath.Join(root, "tool")
	mustWrite(t, bin, "x")
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	chmod(t, bin, 0o644|os.ModeSetuid)
	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	if c := Diff(before, after, nil); len(c) != 1 {
		t.Fatalf("setuid change = %+v", c)
	}
}

func TestChmodInsideScopeIsAllowed(t *testing.T) {
	root := modeTestRoot(t)
	f := filepath.Join(root, "output", "sk", "a.sh")
	mustWrite(t, f, "x")
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	chmod(t, f, 0o755)
	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	c := Diff(before, after, []string{"output/sk"})
	if len(c) != 1 || !c[0].Allowed || len(Violations(c)) != 0 {
		t.Fatalf("in-scope chmod = %+v", c)
	}
}

func TestUnchangedFilesProduceNoChanges(t *testing.T) {
	root := modeTestRoot(t)
	mustWrite(t, filepath.Join(root, "a", "b.txt"), "b")
	mustWrite(t, filepath.Join(root, "c.sh"), "c")
	chmod(t, filepath.Join(root, "c.sh"), 0o750)
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	if c := Diff(before, after, nil); len(c) != 0 {
		t.Fatalf("changes = %+v", c)
	}
}

func TestRevertRestoresDirectoryModes(t *testing.T) {
	root := modeTestRoot(t)
	dir := filepath.Join(root, "private")
	mustWrite(t, filepath.Join(dir, "k.txt"), "k")
	chmod(t, dir, 0o700)
	before, backup := snapshotAndPersist(t, root)

	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := Revert(root, "", backup, before, Diff(before, after, nil)); err != nil {
		t.Fatal(err)
	}
	if got := modeOfPath(t, dir); got != 0o700 {
		t.Fatalf("restored dir mode = %o, want 700", got)
	}
}

func TestDirectoryChmodIsNotAChange(t *testing.T) {
	root := modeTestRoot(t)
	dir := filepath.Join(root, "d")
	mustWrite(t, filepath.Join(dir, "k.txt"), "k")
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	chmod(t, dir, 0o700)
	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	if c := Diff(before, after, nil); len(c) != 0 {
		t.Fatalf("dir chmod = %+v", c)
	}
}

func TestDirWithoutOwnerAccessStillRestoresItsFiles(t *testing.T) {
	root := modeTestRoot(t)
	dir := filepath.Join(root, "locked")
	mustWrite(t, filepath.Join(dir, "k.txt"), "k")
	chmod(t, dir, 0o555)
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	before, backup := snapshotAndPersist(t, root)

	chmod(t, dir, 0o755)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := Revert(root, "", backup, before, Diff(before, after, nil)); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "k.txt")); err != nil || string(raw) != "k" {
		t.Fatalf("file not restored: %q %v", raw, err)
	}
}

// TestBareSumComparesByContent: an entry written before modes were recorded
// carries only the sha256. It must not read as changed against a moded entry
// of the same content, in either direction, and must still flag a content change.
func TestBareSumComparesByContent(t *testing.T) {
	root := modeTestRoot(t)
	f := filepath.Join(root, "a.sh")
	mustWrite(t, f, "x")
	chmod(t, f, 0o755)
	moded, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	bare := Snapshot{"a.sh": ContentSum(moded["a.sh"])}
	if bare["a.sh"] == moded["a.sh"] {
		t.Fatal("test needs a moded entry")
	}
	if c := Diff(bare, moded, nil); len(c) != 0 {
		t.Fatalf("bare -> moded = %+v", c)
	}
	if c := Diff(moded, bare, nil); len(c) != 0 {
		t.Fatalf("moded -> bare = %+v", c)
	}
	if c := Diff(Snapshot{"a.sh": "other"}, moded, nil); len(c) != 1 {
		t.Fatalf("content change = %+v", c)
	}
	if c := Diff(Snapshot{"d": "dir"}, Snapshot{"d": "dir@0700"}, nil); len(c) != 0 {
		t.Fatalf("bare dir = %+v", c)
	}
}

func TestBareSumRestoreKeepsBackupMode(t *testing.T) {
	root := modeTestRoot(t)
	f := filepath.Join(root, "a.sh")
	mustWrite(t, f, "x")
	chmod(t, f, 0o750)
	moded, backup := snapshotAndPersist(t, root)
	bare := Snapshot{"a.sh": ContentSum(moded["a.sh"])}
	if err := os.Remove(f); err != nil {
		t.Fatal(err)
	}
	if err := Revert(root, "", backup, bare, Diff(bare, Snapshot{}, nil)); err != nil {
		t.Fatal(err)
	}
	if got := modeOfPath(t, f); got != 0o750 {
		t.Fatalf("mode = %o, want 750", got)
	}
}

func TestContentSumAndWithContent(t *testing.T) {
	if got := ContentSum("abc@0755"); got != "abc" {
		t.Fatalf("ContentSum = %q", got)
	}
	if got := WithContent("abc@0755", "def"); got != "def@0755" {
		t.Fatalf("WithContent = %q", got)
	}
	if got := WithContent("abc", "def"); got != "def" {
		t.Fatalf("WithContent bare = %q", got)
	}
	if got := ContentSum("link:a@b"); got != "link:a@b" {
		t.Fatalf("link entry changed: %q", got)
	}
}

// A run that swaps a tracked file for a hard link to a file outside the
// workspace must not get the revert to write or chmod through that link: the
// outside file keeps its bytes and mode, and the tracked path gets a fresh
// file with the recorded content and mode.
func TestRevertDoesNotWriteThroughHardLink(t *testing.T) {
	root := modeTestRoot(t)
	outside := filepath.Join(t.TempDir(), "secret")
	mustWrite(t, outside, "outside secret\n")
	chmod(t, outside, 0o600)
	tracked := filepath.Join(root, "docs", "notes.md")
	mustWrite(t, tracked, "tracked notes\n")
	chmod(t, tracked, 0o644)
	before, backup := snapshotAndPersist(t, root)

	if err := os.Remove(tracked); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, tracked); err != nil {
		t.Skipf("hard link: %v", err)
	}
	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	changes := Diff(before, after, nil)
	if len(changes) != 1 || changes[0].Path != "docs/notes.md" || changes[0].Kind != "modified" {
		t.Fatalf("changes = %+v", changes)
	}
	if err := Revert(root, "", backup, before, changes); err != nil {
		t.Fatal(err)
	}

	if got, err := os.ReadFile(outside); err != nil || string(got) != "outside secret\n" {
		t.Fatalf("outside file = %q, %v; want its own bytes", got, err)
	}
	if got := modeOfPath(t, outside); got != 0o600 {
		t.Fatalf("outside mode = %o, want 600", got)
	}
	if got, err := os.ReadFile(tracked); err != nil || string(got) != "tracked notes\n" {
		t.Fatalf("tracked file = %q, %v; want the recorded bytes", got, err)
	}
	if got := modeOfPath(t, tracked); got != 0o644 {
		t.Fatalf("tracked mode = %o, want 644", got)
	}
	oi, err := os.Stat(outside)
	if err != nil {
		t.Fatal(err)
	}
	ti, err := os.Stat(tracked)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(oi, ti) {
		t.Fatal("tracked path is still a hard link to the outside file")
	}
	final, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	if c := Diff(before, final, nil); len(c) != 0 {
		t.Fatalf("after revert, changes = %+v", c)
	}
}

// The engine's own writes into a run's tree go through the same path: a hard
// link a run planted there gets a new file, not the engine's bytes written
// into the file it links to.
func TestWriteFileNoFollowDoesNotWriteThroughHardLink(t *testing.T) {
	root := modeTestRoot(t)
	outside := filepath.Join(t.TempDir(), "secret")
	mustWrite(t, outside, "outside secret\n")
	chmod(t, outside, 0o600)
	latest := filepath.Join(root, "output", "skill", "latest.md")
	if err := os.MkdirAll(filepath.Dir(latest), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, latest); err != nil {
		t.Skipf("hard link: %v", err)
	}
	if _, err := WriteFileNoFollow(root, "output/skill/latest.md", []byte("engine\n")); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "outside secret\n" {
		t.Fatalf("outside file = %q, %v; want its own bytes", got, err)
	}
	if got := modeOfPath(t, outside); got != 0o600 {
		t.Fatalf("outside mode = %o, want 600", got)
	}
	if got, err := os.ReadFile(latest); err != nil || string(got) != "engine\n" {
		t.Fatalf("latest.md = %q, %v", got, err)
	}
}
