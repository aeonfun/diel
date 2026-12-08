package skill

import (
	"strings"
	"testing"
)

func TestCheckProposal(t *testing.T) {
	present := func(string) bool { return true }
	absent := func(string) bool { return false }

	// Entrypoint resolves: passes.
	if err := CheckProposal([]byte("name = \"digest\"\n"), "digest", present); err != nil {
		t.Fatalf("good proposal: %v", err)
	}
	// Doubled entrypoint (the reported bug): the entrypoint file does not resolve.
	err := CheckProposal([]byte("name = \"inventory-brief\"\nentrypoint = \"inventory-brief/SKILL.md\"\n"), "inventory-brief", func(rel string) bool {
		return rel == "SKILL.md" // only the correct, un-doubled path exists
	})
	if err == nil || !strings.Contains(err.Error(), "entrypoint") {
		t.Fatalf("doubled entrypoint: want entrypoint error, got %v", err)
	}
	// Name mismatch is caught before the entrypoint check even with a present file.
	if err := CheckProposal([]byte("name = \"other\"\n"), "digest", present); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("name mismatch: got %v", err)
	}
	// Missing name.
	if err := CheckProposal([]byte("risk = \"low\"\n"), "digest", present); err == nil || !strings.Contains(err.Error(), "missing the required 'name'") {
		t.Fatalf("missing name: got %v", err)
	}
	// Unknown capability.
	if err := CheckProposal([]byte("name = \"digest\"\ncapabilities = [\"not_a_cap\"]\n"), "digest", present); err == nil || !strings.Contains(err.Error(), "capability") {
		t.Fatalf("bad capability: got %v", err)
	}
	// model_credentials is granted in aeon.toml, never declared by a skill.
	if err := CheckProposal([]byte("name = \"digest\"\ncapabilities = [\"model_credentials\"]\n"), "digest", present); err == nil || !strings.Contains(err.Error(), "grant capability") {
		t.Fatalf("grant-only capability: got %v", err)
	}
	// A correct manifest whose entrypoint file is missing everywhere is held.
	if err := CheckProposal([]byte("name = \"digest\"\n"), "digest", absent); err == nil || !strings.Contains(err.Error(), "entrypoint") {
		t.Fatalf("absent entrypoint: got %v", err)
	}
}
