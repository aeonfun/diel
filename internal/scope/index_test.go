package scope

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func countFiles(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			n++
		}
		return nil
	})
	return n
}

// TestTakeIndexedReusesOnlyUnchangedIdentity: a file whose identity is the one
// prev recorded keeps prev's sum without a read (shown by a sum the bytes do
// not have), and a write that restores the file's size and modification time
// still moves its change time, so it is hashed again.
func TestTakeIndexedReusesOnlyUnchangedIdentity(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "kept.md"), "same\n")
	mustWrite(t, filepath.Join(root, "edited.md"), "aaaa\n")
	prev, err := TakeIndexed(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(prev.Stats) != 2 {
		t.Skipf("no stat identity on this platform: %v", prev.Stats)
	}
	// Pretend the walk ran long after both files settled, and poison kept.md's
	// sum: only a reuse can return it.
	prev.At = time.Now().Add(time.Hour)
	fake := WithContent(prev.Snap["kept.md"], "00"+prev.Snap["kept.md"][2:64])
	prev.Snap["kept.md"] = fake
	info, _ := os.Stat(filepath.Join(root, "edited.md"))
	// Linux stamps ctime from a coarse clock (one tick is a few ms), so a
	// rewrite in the same tick keeps it. A real walk is guarded by the racy
	// window that the fake At above turns off; let the clock tick instead.
	time.Sleep(50 * time.Millisecond)
	mustWrite(t, filepath.Join(root, "edited.md"), "bbbb\n")
	if err := os.Chtimes(filepath.Join(root, "edited.md"), info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}

	next, err := TakeIndexed(root, prev)
	if err != nil {
		t.Fatal(err)
	}
	if next.Snap["kept.md"] != fake {
		t.Fatalf("unchanged file was hashed again: %s", next.Snap["kept.md"])
	}
	plain, _ := Take(root)
	if next.Snap["edited.md"] != plain["edited.md"] || next.Snap["edited.md"] == prev.Snap["edited.md"] {
		t.Fatalf("a write that kept size and mtime was not seen: %s", next.Snap["edited.md"])
	}

	// A walk that started right after a file changed does not trust it.
	prev.At = time.Now()
	if again, _ := TakeIndexed(root, prev); again.Snap["kept.md"] == fake {
		t.Fatal("a racy identity was trusted")
	}
}

// TestPersistVaultCopiesOnlyNewContent: a second backup of the same tree adds
// nothing to the vault, a modified file is restored from it, a tampered blob
// fails the read rather than being written back, and PruneVault keeps only what
// a live snapshot names.
func TestPersistVaultCopiesOnlyNewContent(t *testing.T) {
	root := t.TempDir()
	vault := Vault(filepath.Join(t.TempDir(), "vault"))
	mustWrite(t, filepath.Join(root, "diel.toml"), "version = 1\n")
	mustWrite(t, filepath.Join(root, "memory", "MEMORY.md"), "index\n")
	mustWrite(t, filepath.Join(root, "memory", "copy.md"), "index\n")
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := PersistVault(root, before, vault)
	if err != nil {
		t.Fatal(err)
	}
	if n := countFiles(t, string(vault)); n != 2 {
		t.Fatalf("vault holds %d blobs, want 2 (identical files share one)", n)
	}
	if _, err := PersistVault(root, before, vault); err != nil || countFiles(t, string(vault)) != 2 {
		t.Fatalf("second backup copied again: %v", err)
	}

	mustWrite(t, filepath.Join(root, "diel.toml"), "hacked\n")
	after, _ := Take(root)
	changes := Diff(before, after, Allowed("own-memory", "x", "run_1"))
	if err := Revert(root, "", backup, before, changes); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(root, "diel.toml")); string(raw) != "version = 1\n" {
		t.Fatalf("diel.toml not restored from the vault: %q", raw)
	}

	sum := ContentSum(before["diel.toml"])
	if err := os.WriteFile(vault.blob(sum), []byte("planted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.Read("diel.toml"); err == nil {
		t.Fatal("a blob that does not match its sum was read back")
	}

	keep := Snapshot{"memory/MEMORY.md": before["memory/MEMORY.md"]}
	if n, err := PruneVault(vault, keep); err != nil || n != 1 {
		t.Fatalf("pruned %d (%v), want the one unreferenced blob", n, err)
	}
	if _, err := backup.Read("memory/MEMORY.md"); err != nil {
		t.Fatalf("kept blob gone: %v", err)
	}
}
