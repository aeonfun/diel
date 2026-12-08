package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/due"
)

// Maintain prunes event dedupe keys last seen beyond the 72h window, keeps a
// fresh one, and names memory/dedupe in the reconcile commit so the removal
// is published.
func TestMaintainPrunesExpiredDedupeKeys(t *testing.T) {
	cfg := tickCfg(t, 0, false)
	now := time.Now().UTC()
	store := due.NewDedupeStore(cfg.WorkspaceDir)
	if _, err := store.Seen("old", "issue #1", now.Add(-73*time.Hour), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Seen("fresh", "issue #2", now.Add(-1*time.Hour), 0); err != nil {
		t.Fatal(err)
	}
	g := &pathCaptureGit{}
	if _, _, _, _, err := Maintain(context.Background(), cfg, Options{}, Deps{Git: g, Notify: &tickNotifier{}, Now: func() time.Time { return now }}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(cfg.WorkspaceDir, "memory", "dedupe")
	if _, err := os.Stat(filepath.Join(dir, "old.json")); !os.IsNotExist(err) {
		t.Fatalf("the 73h-old key survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "fresh.json")); err != nil {
		t.Fatalf("the 1h-old key was pruned: %v", err)
	}
	if !slices.Contains(g.paths, "memory/dedupe") {
		t.Fatalf("reconcile commit paths %v miss memory/dedupe", g.paths)
	}
}

// A skill that writes outside its own memory does not run unattended while
// maintenance is off: a scheduled run and an event-triggered run are both
// skipped before omp starts (issue #540).
func TestMaintenanceGateSkipsUnattendedRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		opts Options
	}{
		{"scheduled", Options{Scheduled: true}},
		{"event", Options{TriggerKind: "event", TriggerRef: "issues.opened"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeInstance(t, root)
			cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
			if err != nil {
				t.Fatal(err)
			}
			sc := cfg.Skills["heartbeat"]
			sc.WriteScope = "workspace"
			cfg.Skills["heartbeat"] = sc
			cfg.Maintenance.Enabled = false
			now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)

			fake := &fakeOMP{text: "should not run"}
			opts := tc.opts
			opts.Skill, opts.NoGit, opts.NoScore, opts.NoNotify = "heartbeat", true, true, true
			rec, err := Run(context.Background(), cfg, opts, Deps{
				OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return now },
			})
			if err != nil {
				t.Fatal(err)
			}
			if rec.Error != "maintenance disabled" || fake.calls != 0 {
				t.Fatalf("want a maintenance skip without invoking omp: error %q calls %d", rec.Error, fake.calls)
			}
		})
	}
}
