package update

import (
	"os"
	"path/filepath"
	"testing"
)

// A write in place would change the bytes under the hard-linked witness too;
// the temp-and-rename write leaves it holding the old lock.
func TestWriteLockReplacesAtomically(t *testing.T) {
	ws := t.TempDir()
	if err := WriteLock(ws, Lock{Files: map[string]string{"a": "1"}}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(ws, LockFile)
	old, _ := os.ReadFile(path)
	w := path + ".witness"
	if err := os.Link(path, w); err != nil {
		t.Skipf("hard links unsupported: %v", err)
	}
	if err := WriteLock(ws, Lock{Files: map[string]string{"a": "2"}}); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(w); string(raw) != string(old) {
		t.Fatalf("%s was rewritten in place:\n%s", LockFile, raw)
	}
}
