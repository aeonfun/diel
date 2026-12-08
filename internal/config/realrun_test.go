package config

import (
	"strings"
	"testing"
)

// refusal is a cascade reason an operator opts in to; no default family
// covers it.
func TestCascadeOnAcceptsRefusal(t *testing.T) {
	f, err := ParseBytes([]byte("version = 1\n[cascade]\non = [\"unavailable\", \"refusal\"]\n"), t.TempDir())
	if err != nil {
		t.Fatalf("refusal should validate: %v", err)
	}
	if !f.Cascade.Allows("refusal") {
		t.Fatal("refusal listed but not allowed")
	}
	def, err := ParseBytes([]byte("version = 1\n"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if def.Cascade.Allows("refusal") {
		t.Fatal("the default cascade must not move refused work")
	}
}

// cost_cap_basis defaults to billed and takes only billed or list.
func TestCostCapBasis(t *testing.T) {
	for in, want := range map[string]string{"": "billed", "billed": "billed", "list": "list"} {
		raw := "version = 1\n"
		if in != "" {
			raw += "[scheduler]\ncost_cap_basis = \"" + in + "\"\n"
		}
		f, err := ParseBytes([]byte(raw), t.TempDir())
		if err != nil || f.Scheduler.CostCapBasis != want {
			t.Errorf("%q: basis %q err %v, want %q", in, f.Scheduler.CostCapBasis, err, want)
		}
	}
	if _, err := ParseBytes([]byte("version = 1\n[scheduler]\ncost_cap_basis = \"estimate\"\n"), t.TempDir()); err == nil || !strings.Contains(err.Error(), "cost_cap_basis") {
		t.Fatalf("a bad basis must be refused: %v", err)
	}
}
