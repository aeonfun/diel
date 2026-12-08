package runner

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// snapshotGit commits and pushes cleanly and reports a fixed HEAD, so a run's
// recorded snapshot can be asserted.
type snapshotGit struct{ sha string }

func (snapshotGit) Commit(string, []string, string) (bool, error) { return true, nil }
func (g snapshotGit) HeadSHA(string) (string, error)              { return g.sha, nil }
func (snapshotGit) Push(string) error                             { return nil }

// TestRunRecordsCommitSnapshot: a published run records the commit it produced
// (J3), so it can be rewound to that exact tree later.
func TestRunRecordsCommitSnapshot(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoScore: true, NoNotify: true}, Deps{
		OMP:    &fakeOMP{text: "HEARTBEAT_OK"},
		Git:    snapshotGit{sha: "abc123def4567890abc123def4567890abc12345"},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Publish != ledger.PublishPublished {
		t.Fatalf("expected published, got %q", rec.Publish)
	}
	if rec.CommitSHA != "abc123def4567890abc123def4567890abc12345" {
		t.Fatalf("commit snapshot = %q, want the fake HEAD", rec.CommitSHA)
	}
}
