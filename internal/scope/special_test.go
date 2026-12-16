package scope

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// mkfifo plants a FIFO at path, creating its parent.
func mkfifo(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
}

// within fails the test if fn has not returned in a few seconds: opening a
// FIFO with no writer blocks forever, which is the bug these tests pin.
func within(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s hung on a FIFO", what)
	}
}

// TestTakeRecordsFIFOWithoutOpening: a FIFO anywhere in the workspace is
// recorded by type, not opened, so a skill cannot hang the post-run snapshot
// by leaving one behind. Persist skips it the same way.
func TestTakeRecordsFIFOWithoutOpening(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "diel.toml"), "version = 1\n")
	mkfifo(t, filepath.Join(root, "memory", "pipe"))
	var snap Snapshot
	var err error
	within(t, "Take", func() { snap, err = Take(root) })
	if err != nil {
		t.Fatal(err)
	}
	if got := snap["memory/pipe"]; got != "special:fifo" {
		t.Fatalf("memory/pipe = %q, want special:fifo", got)
	}
	var backup *Backup
	within(t, "Persist", func() { backup, err = Persist(root, snap) })
	if err != nil {
		t.Fatal(err)
	}
	CleanupSnap(backup)
}

// TestHashFileReportsSwappedFIFO: a path the walk saw as a regular file but
// that is a FIFO by the time it is opened is reported by type, unread.
func TestHashFileReportsSwappedFIFO(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	mkfifo(t, p)
	var sum string
	var special bool
	var err error
	within(t, "hashFile", func() { sum, special, err = hashFile(p) })
	if err != nil || !special || sum != "special:fifo" {
		t.Fatalf("hashFile = %q, %v, %v", sum, special, err)
	}
}

// TestDiffRevertRemovesAddedSpecialFile: a FIFO a run adds is a violation even
// inside its own write scope, and Revert removes it; one put in place of a
// tracked file is replaced by the original content.
func TestDiffRevertRemovesAddedSpecialFile(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "output", "heartbeat", "status.txt"), "ok\n")
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := Persist(root, before)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { CleanupSnap(backup) })

	added := filepath.Join(root, "output", "heartbeat", "pipe")
	mkfifo(t, added)
	swapped := filepath.Join(root, "output", "heartbeat", "status.txt")
	if err := os.Remove(swapped); err != nil {
		t.Fatal(err)
	}
	mkfifo(t, swapped)

	var after Snapshot
	within(t, "Take", func() { after, err = Take(root) })
	if err != nil {
		t.Fatal(err)
	}
	allow := Allowed("own-memory", "heartbeat", "run_1")
	changes := Diff(before, after, allow)
	v := Violations(changes)
	want := map[string]bool{"added:output/heartbeat/pipe": true, "modified:output/heartbeat/status.txt": true}
	if len(v) != len(want) || !want[v[0]] || !want[v[1]] {
		t.Fatalf("violations = %v, want %v", v, want)
	}
	quarantine := filepath.Join(t.TempDir(), "q")
	within(t, "Revert", func() { err = Revert(root, quarantine, backup, before, changes) })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(added); !os.IsNotExist(err) {
		t.Fatalf("added FIFO not removed: %v", err)
	}
	if b, err := os.ReadFile(swapped); err != nil || string(b) != "ok\n" {
		t.Fatalf("status.txt = %q, %v", b, err)
	}
}

// TestRevertRemovesReplacedSpecialFile: a special file that existed before the
// run is not recreated, but a different entry the run put in its place is
// removed.
func TestRevertRemovesReplacedSpecialFile(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "diel.pipe")
	mkfifo(t, p)
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, p, "planted\n")
	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	changes := Diff(before, after, nil)
	if err := Revert(root, "", nil, before, changes); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(p); !os.IsNotExist(err) {
		t.Fatalf("planted file not removed: %v", err)
	}
}
