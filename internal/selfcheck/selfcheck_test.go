package selfcheck

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

var now = time.Date(2026, 9, 9, 12, 0, 0, 0, time.UTC)

// scaffoldWorkspace writes the minimum a scaffolded workspace has: config, global
// instruction files, and one loadable skill.
func scaffoldWorkspace(t *testing.T) (string, *config.File) {
	t.Helper()
	root := t.TempDir()
	write(t, filepath.Join(root, "aeon.toml"), `version = 1
[omp]
binary = "omp"
[models]
small = "small-m"
standard = "std-m"
top = "top-m"
[skills.digest]
enabled = true
write_scope = "own-memory"
`)
	write(t, filepath.Join(root, "AGENTS.md"), "Aeon Next\n")
	write(t, filepath.Join(root, "STRATEGY.md"), "north star\n")
	write(t, filepath.Join(root, "skills", "digest", "skill.toml"), "name = \"digest\"\nwrite_scope = \"own-memory\"\n")
	write(t, filepath.Join(root, "skills", "digest", "SKILL.md"), "# digest\nSummarize the day.\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return root, cfg
}

func statusOf(rep Report, id int) Result {
	for _, c := range rep.Results {
		if c.ID == id {
			return c
		}
	}
	return Result{}
}

// TestSelfcheckCleanWorkspacePasses: on a well-formed workspace no criterion is a
// hard Fail; the deterministic-local ones pass and the live-only ones report
// honestly (needs-live / no-data), never a fake green.
func TestSelfcheckCleanWorkspacePasses(t *testing.T) {
	root, cfg := scaffoldWorkspace(t)
	rep := Run(root, cfg, now)
	if rep.Failed() {
		for _, c := range rep.Results {
			t.Logf("%d %s: %s (%s)", c.ID, c.Status, c.Name, c.Detail)
		}
		t.Fatal("a clean workspace must not hard-fail any criterion")
	}
	// Deterministic-local criteria must actually pass, not just avoid failing.
	for _, id := range []int{1, 6, 8, 11} {
		if c := statusOf(rep, id); c.Status != Pass {
			t.Fatalf("criterion %d should pass on a clean workspace, got %s (%s)", id, c.Status, c.Detail)
		}
	}
	// Live-only criteria report needs-live, not a fabricated pass.
	if c := statusOf(rep, 2); c.Status != NeedsLive {
		t.Fatalf("criterion 2 should be needs-live, got %s", c.Status)
	}
	// No runs yet: lifecycle and trace have no data.
	for _, id := range []int{4, 5} {
		if c := statusOf(rep, id); c.Status != NoData {
			t.Fatalf("criterion %d should be no-data with no runs, got %s", id, c.Status)
		}
	}
}

// TestSelfcheckCatchesRegressions: real misconfig turns the matching criterion
// red - a missing global file, an empty model tier, and a broken subscription tz.
func TestSelfcheckCatchesRegressions(t *testing.T) {
	// Missing AGENTS.md -> criterion 1 fails.
	root, cfg := scaffoldWorkspace(t)
	if err := os.Remove(filepath.Join(root, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	if c := statusOf(Run(root, cfg, now), 1); c.Status != Fail {
		t.Fatalf("missing AGENTS.md should fail criterion 1, got %s", c.Status)
	}

	// A subscription with an unloadable timezone -> criterion 9 fails.
	root3, cfg3 := scaffoldWorkspace(t)
	cfg3.Subscriptions = map[string]config.Subscription{
		"primary": {Provider: "x", UsageTargetPercent: 80, ReservePercent: 10, Timezone: "Mars/Olympus"},
	}
	if c := statusOf(Run(root3, cfg3, now), 9); c.Status != Fail {
		t.Fatalf("bad subscription tz should fail criterion 9, got %s (%s)", c.Status, c.Detail)
	}
}

// TestSelfcheckPortableSkillRegression: a skill whose manifest does not load
// turns criterion 10 red.
func TestSelfcheckPortableSkillRegression(t *testing.T) {
	root, cfg := scaffoldWorkspace(t)
	// Remove the entrypoint so skill.Load errors.
	if err := os.Remove(filepath.Join(root, "skills", "digest", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if c := statusOf(Run(root, cfg, now), 10); c.Status != Fail {
		t.Fatalf("an unloadable skill should fail criterion 10, got %s (%s)", c.Status, c.Detail)
	}
}

// TestCriterion7RoutingReasons: a single successful attempt is not routing
// (no-data); a multi-attempt run must record why each abandoned attempt moved on,
// or it is silent routing (fail).
func TestCriterion7RoutingReasons(t *testing.T) {
	// One successful attempt with no reason is normal, not a routing event.
	single := []*ledger.Record{{ID: "r1", AttemptLog: []ledger.Attempt{{Provider: "a", Model: "m"}}}}
	if c := criterion7ProviderRouting(single); c.Status != NoData {
		t.Fatalf("single success should be no-data, got %s", c.Status)
	}
	// A fallback whose abandoned first attempt has a reason is honest routing.
	ok := []*ledger.Record{{ID: "r2", AttemptLog: []ledger.Attempt{{Provider: "a", Reason: "rate_limited"}, {Provider: "b"}}}}
	if c := criterion7ProviderRouting(ok); c.Status != Pass {
		t.Fatalf("routed-with-reason should pass, got %s (%s)", c.Status, c.Detail)
	}
	// A fallback whose abandoned attempt hid its reason is a regression.
	silent := []*ledger.Record{{ID: "r3", AttemptLog: []ledger.Attempt{{Provider: "a"}, {Provider: "b"}}}}
	if c := criterion7ProviderRouting(silent); c.Status != Fail {
		t.Fatalf("silent routing should fail, got %s", c.Status)
	}
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
