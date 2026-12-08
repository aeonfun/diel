package runner

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"path/filepath"
)

// TestScorerSeesCompletedStatus pins the fix for the status-ordering bug a real
// run surfaced: the scorer must grade a completed run, not one still "running".
// The scorer prompt (the last omp call) carries "Status: <status>".
func TestScorerSeesCompletedStatus(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{
		writeOK:   filepath.Join(root, "output", "heartbeat", "status.txt"),
		text:      "Heartbeat: all checks pass",
		scoreJSON: `{"score":5,"correctness":5,"usefulness":5,"strategy_alignment":5,"evidence":5,"scope_compliance":5,"memory_hygiene":5,"channel_formatting":5,"flags":[]}`,
	}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.ScoreStatus != ledger.ScoreScored {
		t.Fatalf("expected scored, got %q", rec.ScoreStatus)
	}
	// fake.last is the final omp call: the scorer prompt.
	if !strings.Contains(fake.last.Prompt, "Status: "+ledger.StatusCompleted) {
		t.Errorf("scorer should see a completed run; prompt status line:\n%s",
			firstLineContaining(fake.last.Prompt, "Status:"))
	}
	if strings.Contains(fake.last.Prompt, "Status: "+ledger.StatusRunning) {
		t.Error("scorer must not be handed the transient running status")
	}
}

func firstLineContaining(s, sub string) string {
	for _, ln := range strings.Split(s, "\n") {
		if strings.Contains(ln, sub) {
			return ln
		}
	}
	return "(no line with " + sub + ")"
}
