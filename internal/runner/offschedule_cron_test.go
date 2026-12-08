package runner

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// offScheduleSetup is an instance whose heartbeat skill had one scheduled run
// succeed at 08:00, folded into cron-state the way the live path does. extra
// is appended to the skill's manifest. omp is never the real binary: the run
// gets a fake invoker and AEON_OMP_PATH points at nothing.
func offScheduleSetup(t *testing.T, extra string) (*config.File, *ledger.Store, map[string]ledger.CronEntry) {
	t.Helper()
	t.Setenv("AEON_OMP_PATH", filepath.Join(t.TempDir(), "no-omp"))
	t.Setenv("GITHUB_ACTIONS", "")
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	setHeartbeatManifest(t, cfg, extra)
	store := ledger.New(root)
	yes := true
	at := time.Date(2026, 10, 13, 8, 0, 0, 0, time.UTC)
	prev := &ledger.Record{ID: "run_20261013T080000Z_heartbeat_aaaaaa", Skill: "heartbeat", TriggerKind: "schedule", Status: ledger.StatusDispatched, CreatedAt: at, UpdatedAt: at}
	if err := store.Save(prev); err != nil {
		t.Fatal(err)
	}
	if err := store.TouchCron("heartbeat", prev); err != nil {
		t.Fatal(err)
	}
	done := at.Add(time.Minute)
	prev.Status, prev.SkillSuccess, prev.UpdatedAt, prev.CompletedAt = ledger.StatusCompleted, &yes, done, &done
	if err := store.Save(prev); err != nil {
		t.Fatal(err)
	}
	if err := store.TouchCron("heartbeat", prev); err != nil {
		t.Fatal(err)
	}
	before, err := store.LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	return cfg, store, before
}

func runAt(t *testing.T, cfg *config.File, opts Options, fake *fakeOMP, at time.Time) *ledger.Record {
	t.Helper()
	opts.Skill, opts.NoGit, opts.NoScore, opts.NoNotify = "heartbeat", true, true, true
	rec, err := Run(context.Background(), cfg, opts, Deps{OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return at }})
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// rebuiltEquals checks that RebuildCron reproduces the live cron-state.
func rebuiltEquals(t *testing.T, store *ledger.Store, live map[string]ledger.CronEntry) {
	t.Helper()
	if err := store.RebuildCron(); err != nil {
		t.Fatal(err)
	}
	rebuilt, err := store.LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rebuilt, live) {
		t.Fatalf("rebuilt cron-state differs from the live one:\n live    %+v\n rebuilt %+v", live, rebuilt)
	}
}

// A run started off the schedule that a gate refuses as a policy skip leaves
// cron-state exactly as it was, for every such trigger (#579, #585): the
// dispatch touch waits until the gates pass and the refusal's own touch is
// ignored, so LastDispatch, LastPolicySkip, LastRunID and LastStatus still
// describe the 08:00 scheduled run. RebuildCron agrees with the live state.
func TestOffScheduleRefusalLeavesCronStateAlone(t *testing.T) {
	for _, c := range []struct {
		kind string
		opts Options
	}{
		{"event", Options{TriggerKind: "event", TriggerRef: "issues.opened"}},
		{"manual", Options{}},
		{"resume", Options{TriggerKind: "resume", TriggerRef: "run_20261013T070000Z_heartbeat_bbbbbb"}},
		{"delegate", Options{ParentRunID: "run_20261013T095900Z_parent_cccccc"}},
	} {
		t.Run(c.kind, func(t *testing.T) {
			cfg, store, before := offScheduleSetup(t, "runtime = \"actions\"\n")
			fake := &fakeOMP{text: "should not run"}
			rec := runAt(t, cfg, c.opts, fake, time.Date(2026, 10, 13, 10, 0, 0, 0, time.UTC))
			if rec.TriggerKind != c.kind || !strings.HasPrefix(rec.Error, "runtime:") || fake.calls != 0 {
				t.Fatalf("want a %s run refused at the runtime gate: trigger %q error %q calls %d", c.kind, rec.TriggerKind, rec.Error, fake.calls)
			}
			after, err := store.LoadCron()
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(after, before) {
				t.Fatalf("refused %s run moved cron-state:\n before %+v\n after  %+v", c.kind, before["heartbeat"], after["heartbeat"])
			}
			rebuiltEquals(t, store, after)
		})
	}
}

// A scheduled run refused by the same gate still uses up its slot: it moves
// LastDispatch and stamps LastPolicySkip, live and rebuilt alike.
func TestScheduledRefusalStillStampsCronState(t *testing.T) {
	cfg, store, _ := offScheduleSetup(t, "runtime = \"actions\"\n")
	at := time.Date(2026, 10, 13, 10, 0, 0, 0, time.UTC)
	rec := runAt(t, cfg, Options{Scheduled: true}, &fakeOMP{text: "should not run"}, at)
	if rec.TriggerKind != "schedule" || !strings.HasPrefix(rec.Error, "runtime:") {
		t.Fatalf("want a scheduled run refused at the runtime gate: trigger %q error %q", rec.TriggerKind, rec.Error)
	}
	live, err := store.LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	e := live["heartbeat"]
	if e.LastRunID != rec.ID || e.LastDispatch == nil || !e.LastDispatch.Equal(at) || e.LastPolicySkip == nil || !e.LastPolicySkip.Equal(at) {
		t.Fatalf("scheduled policy skip did not stamp its slot: %+v", e)
	}
	rebuiltEquals(t, store, live)
}

// An event run that passes its gates still moves cron-state as before: the
// deferred touch happens once it starts, and the finished run is folded in.
func TestOffScheduleRunThatStartsStillTouchesCronState(t *testing.T) {
	cfg, store, _ := offScheduleSetup(t, "")
	at := time.Date(2026, 10, 13, 10, 0, 0, 0, time.UTC)
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	rec := runAt(t, cfg, Options{TriggerKind: "event", TriggerRef: "issues.opened"}, fake, at)
	if fake.calls == 0 || rec.Deadline == nil {
		t.Fatalf("event run did not start: error %q calls %d", rec.Error, fake.calls)
	}
	live, err := store.LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	e := live["heartbeat"]
	if e.LastRunID != rec.ID || e.LastStatus != rec.Status || e.LastDispatch == nil || !e.LastDispatch.Equal(at) || e.TotalRuns != 2 || e.LastPolicySkip != nil {
		t.Fatalf("started event run not folded into cron-state: %+v", e)
	}
	rebuiltEquals(t, store, live)
}

// A cron-state that no longer parses (conflict markers from a bad merge) is
// rebuilt from the run records, so the run still completes instead of
// returning early at its first cron touch.
func TestRunRebuildsUnparseableCronState(t *testing.T) {
	cfg, store, before := offScheduleSetup(t, "")
	if err := os.WriteFile(store.CronPath(), []byte("<<<<<<< HEAD\n{}\n=======\n{}\n>>>>>>> origin/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 10, 13, 10, 0, 0, 0, time.UTC)
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	rec := runAt(t, cfg, Options{}, fake, at)
	if fake.calls != 1 || rec.Status != ledger.StatusCompleted {
		t.Fatalf("run should complete: calls %d status %q error %q", fake.calls, rec.Status, rec.Error)
	}
	after, err := store.LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	if after["heartbeat"].TotalRuns != before["heartbeat"].TotalRuns+1 || after["heartbeat"].LastRunID != rec.ID {
		t.Fatalf("rebuilt state lost history: before %+v after %+v", before["heartbeat"], after["heartbeat"])
	}
	kept, _ := filepath.Glob(filepath.Join(cfg.WorkspaceDir, ".aeon", "cron-state.corrupt-*.json"))
	if len(kept) != 1 {
		t.Fatalf("want one kept copy, got %v", kept)
	}
}
