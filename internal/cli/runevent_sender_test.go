package cli

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
)

// LD-4: an issue from a stranger starts no reactive skill unless the skill
// opts in with event_authors = "any"; the operator's own local run-event
// (no payload) runs them all.
func TestEventAuthorSkillsSkipsUntrustedSender(t *testing.T) {
	cfg := &config.File{Skills: map[string]config.SkillConfig{
		"triage": {},
		"public": {EventAuthors: "any"},
	}}
	path := filepath.Join(t.TempDir(), "event.json")
	if err := os.WriteFile(path, []byte(`{"action":"opened","sender":{"login":"eve"},"repository":{"owner":{"login":"acme"}},"issue":{"number":1,"user":{"login":"eve"},"author_association":"NONE"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	run, skipped, sender := eventAuthorSkills(cfg, []string{"triage", "public"}, path)
	if !slices.Equal(run, []string{"public"}) || !slices.Equal(skipped, []string{"triage"}) || sender != "eve" {
		t.Fatalf("run %v, skipped %v, sender %q", run, skipped, sender)
	}
	if run, skipped, _ := eventAuthorSkills(cfg, []string{"triage"}, ""); !slices.Equal(run, []string{"triage"}) || skipped != nil {
		t.Fatalf("local run-event without payload: run %v, skipped %v", run, skipped)
	}
	if err := os.WriteFile(path, []byte(`{"action":"opened","sender":{"login":"acme"},"repository":{"owner":{"login":"acme"}},"issue":{"number":1,"user":{"login":"acme"},"author_association":"OWNER"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if run, _, _ := eventAuthorSkills(cfg, []string{"triage"}, path); !slices.Equal(run, []string{"triage"}) {
		t.Fatalf("owner's issue: run %v", run)
	}
}
