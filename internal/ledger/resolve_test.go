package ledger

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestResolveRunIDs (issue #471): status printed ids cut to 28 columns and
// every command opened memory/events/<id>.json by exact name, so the id the
// tool showed was one it did not know. Resolve takes the exact id, else a
// unique prefix, and names the problem otherwise.
func TestResolveRunIDs(t *testing.T) {
	s := New(t.TempDir())
	if _, err := s.Resolve("run_20261008T212441Z_heartbe"); err == nil || !strings.Contains(err.Error(), `no run "run_20261008T212441Z_heartbe" (list runs: aeon status)`) {
		t.Fatalf("empty ledger: err = %v, want the no-run hint", err)
	}
	ids := []string{
		"run_20261008T212441Z_heartbeat_00474f",
		"run_20261008T212441Z_heartbeat_00474",
		"run_20261008T213550Z_followup-patrol_6d3e6e",
		"run_20261008T213550Z_followup-patrol_9a1b2c",
	}
	for _, id := range ids {
		if err := s.Save(&Record{ID: id, Skill: "x", Status: StatusCompleted}); err != nil {
			t.Fatal(err)
		}
	}
	// A temp file from WriteFileAtomic is never a run.
	if err := os.WriteFile(filepath.Join(s.EventsDir(), ".tmp-run_20261008T213550Z_followup-patrol_6d3e6e.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ in, want, err string }{
		// Exact wins even though it is also a prefix of another id.
		{in: ids[1], want: ids[1]},
		{in: ids[0], want: ids[0]},
		{in: "run_20261008T213550Z_followup-patrol_6", want: ids[2]},
		{in: "run_20261008T213550Z_followup-patrol_", err: `run "run_20261008T213550Z_followup-patrol_" matches 2 runs`},
		{in: "run_20261008T999999Z", err: `no run "run_20261008T999999Z" (list runs: aeon status)`},
		{in: "../cron-state", err: "invalid run id"},
		// The short id the TUI shows: the hash tail, whole or a prefix of it.
		{in: "6d3e6e", want: ids[2]},
		{in: "9a1b", want: ids[3]},
		// A whole tail wins over a longer tail it is a prefix of.
		{in: "00474", want: ids[1]},
		{in: "6d3e6f", err: `no run "6d3e6f"`},
	} {
		r, err := s.Resolve(tc.in)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("Resolve(%q) err = %v, want %q", tc.in, err, tc.err)
			}
			continue
		}
		if err != nil || r.ID != tc.want {
			t.Errorf("Resolve(%q) = %v, %v; want %s", tc.in, r, err, tc.want)
		}
	}
	// Load stays exact for engine callers.
	if _, err := s.Load("run_20261008T213550Z_followup-patrol_6"); !os.IsNotExist(err) {
		t.Fatalf("Load must not resolve a prefix, err = %v", err)
	}
}
