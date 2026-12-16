package toolchain

import "testing"

// Key changes with the tool list but not with its order, aliases or unknown
// names, and is empty when nothing has a recipe (no cache to keep).
func TestKey(t *testing.T) {
	if k := Key(nil); k != "" {
		t.Fatalf("no tools: key %q, want empty", k)
	}
	if k := Key([]string{"not-a-tool"}); k != "" {
		t.Fatalf("no recipe: key %q, want empty", k)
	}
	a := Key([]string{"semgrep", "forge"})
	if len(a) != 16 {
		t.Fatalf("key %q, want 16 hex chars", a)
	}
	if b := Key([]string{"foundry", "semgrep", "semgrep", "nope"}); b != a {
		t.Fatalf("order, aliases, duplicates and unknown names must not change the key: %q != %q", b, a)
	}
	if c := Key([]string{"semgrep"}); c == a {
		t.Fatal("a different tool list must change the key")
	}
}
