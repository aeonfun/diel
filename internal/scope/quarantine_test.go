package scope

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// A run cannot attribute a write, so anything that appears in the workspace
// while it is in flight - including an operator editing the same checkout - is
// diffed as skill output and reverted. The workspace must still come back to
// its pre-run state, but the bytes must survive somewhere recoverable.
func TestRevertQuarantinesBeforeDestroying(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(t.TempDir(), "reverted")

	existing := filepath.Join(root, "STRATEGY.md")
	if err := os.WriteFile(existing, []byte("original\n"), 0o644); err != nil {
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
	defer CleanupSnap(backup)

	// Out-of-scope work lands mid-run: one new file, one edit to an existing file.
	added := filepath.Join(root, "skills", "operator-added", "NOTES.md")
	if err := os.MkdirAll(filepath.Dir(added), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(added, []byte("operator work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(existing, []byte("original\nedited by operator\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	allow := Allowed("own-memory", "heartbeat", "run_1")
	changes := Diff(before, after, allow)
	if len(Violations(changes)) == 0 {
		t.Fatal("expected the out-of-scope writes to be flagged")
	}
	if err := Revert(root, quarantine, backup, before, changes); err != nil {
		t.Fatal(err)
	}

	// The workspace is restored exactly - the integrity property is unchanged.
	if _, err := os.Stat(added); !os.IsNotExist(err) {
		t.Error("added path survived in the workspace; revert must still undo it")
	}
	if b, err := os.ReadFile(existing); err != nil || string(b) != "original\n" {
		t.Errorf("modified path not restored: %q, %v", string(b), err)
	}

	// ...and nothing was destroyed.
	kept, err := os.ReadFile(filepath.Join(quarantine, "skills", "operator-added", "NOTES.md"))
	if err != nil || string(kept) != "operator work\n" {
		t.Errorf("added path was destroyed instead of quarantined: %q, %v", string(kept), err)
	}
	keptEdit, err := os.ReadFile(filepath.Join(quarantine, "STRATEGY.md"))
	if err != nil || string(keptEdit) != "original\nedited by operator\n" {
		t.Errorf("overwritten content was destroyed instead of quarantined: %q, %v", string(keptEdit), err)
	}
}

// Empty quarantine keeps the old destroy-outright behavior, which is what
// chat's settings turns pass.
func TestRevertWithoutQuarantineStillDeletes(t *testing.T) {
	root := t.TempDir()
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	added := filepath.Join(root, "illegal.txt")
	if err := os.WriteFile(added, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	changes := Diff(before, after, Allowed("own-memory", "heartbeat", "run_1"))
	if err := Revert(root, "", nil, before, changes); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(added); !os.IsNotExist(err) {
		t.Error("expected the illegal add to be removed")
	}
}

func TestRevertStillRemovesIllegalWriteWhenQuarantineFails(t *testing.T) {
	root := t.TempDir()
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	illegal := filepath.Join(root, "illegal.txt")
	if err := os.WriteFile(illegal, []byte("must not survive\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	changes := Diff(before, after, Allowed("own-memory", "heartbeat", "run_1"))
	blocked := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocked, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Revert(root, blocked, nil, before, changes); err == nil {
		t.Fatal("expected quarantine error")
	}
	if _, err := os.Stat(illegal); !os.IsNotExist(err) {
		t.Fatalf("illegal write survived quarantine failure: %v", err)
	}
}

func TestRevertRedactsQuarantinedBytes(t *testing.T) {
	const secret = "secret-value-123456"
	root := t.TempDir()
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	illegal := filepath.Join(root, "illegal.txt")
	if err := os.WriteFile(illegal, []byte("token="+secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	changes := Diff(before, after, Allowed("own-memory", "heartbeat", "run_1"))
	quarantine := filepath.Join(t.TempDir(), "reverted")
	err = RevertWithOptions(root, nil, before, changes, RevertOptions{
		Quarantine: quarantine,
		Redact: func(in []byte) []byte {
			return bytes.ReplaceAll(in, []byte(secret), []byte("[REDACTED]"))
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(quarantine, "illegal.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(got, []byte(secret)) || !bytes.Contains(got, []byte("[REDACTED]")) {
		t.Fatalf("quarantine = %q, want redacted bytes", got)
	}
	info, err := os.Stat(filepath.Join(quarantine, "illegal.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("quarantine mode = %o, want 600", info.Mode().Perm())
	}
}
