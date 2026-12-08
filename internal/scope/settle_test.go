package scope

import (
	"os"
	"path/filepath"
	"testing"
)

// TestSettledAndDrift: Settled is the state Revert leaves, TakeUnder records
// the same entries Take would under the given paths, and Drift reports only
// file changes under those paths that ignore does not cover.
func TestSettledAndDrift(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "memory", "MEMORY.md"), "index\n")
	mustWrite(t, filepath.Join(root, "memory", "hb", "a.md"), "a\n")
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(root, "memory", "hb", "a.md"), "a2\n")
	mustWrite(t, filepath.Join(root, "memory", "MEMORY.md"), "hacked\n")
	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	changes := Diff(before, after, []string{"memory/hb"})
	settled := Settled(before, after, changes)
	if settled["memory/MEMORY.md"] != before["memory/MEMORY.md"] || settled["memory/hb/a.md"] != after["memory/hb/a.md"] {
		t.Fatalf("settled = %v", settled)
	}
	// The revert, then a late write, an engine write and a new empty dir.
	mustWrite(t, filepath.Join(root, "memory", "MEMORY.md"), "index\n")
	mustWrite(t, filepath.Join(root, "memory", "hb", "late.md"), "late\n")
	mustWrite(t, filepath.Join(root, "memory", "hb", "engine.md"), "ok\n")
	if err := os.MkdirAll(filepath.Join(root, "memory", "hb", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(root, "elsewhere.md"), "not checked\n")
	paths := []string{"memory/hb", "memory/MEMORY.md"}
	now, err := TakeUnder(root, append(paths, "memory/missing"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := now["elsewhere.md"]; ok {
		t.Fatal("TakeUnder walked outside its paths")
	}
	if now["memory/hb/a.md"] != after["memory/hb/a.md"] {
		t.Fatalf("TakeUnder entry differs from Take: %q vs %q", now["memory/hb/a.md"], after["memory/hb/a.md"])
	}
	drift := Drift(settled, now, paths, func(p string) bool { return p == "memory/hb/engine.md" })
	if v := Violations(drift); len(v) != 1 || v[0] != "added:memory/hb/late.md" {
		t.Fatalf("drift = %v", v)
	}
}
