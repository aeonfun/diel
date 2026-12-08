package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/scope"
)

func nestedRecs(now time.Time) []*ledger.Record {
	return []*ledger.Record{
		{ID: "run_boss", Skill: "boss", Status: ledger.StatusRunning, CreatedAt: now},
		{ID: "run_mid", Skill: "mid", ParentRunID: "run_boss", WriteScope: "own-memory", Status: ledger.StatusCompleted, CreatedAt: now},
		{ID: "run_leaf", Skill: "heartbeat", ParentRunID: "run_mid", WriteScope: "own-memory", Status: ledger.StatusCompleted, CreatedAt: now},
		{ID: "run_other", Skill: "digest", Status: ledger.StatusCompleted, CreatedAt: now},
		{ID: "run_other_child", Skill: "verify", ParentRunID: "run_other", Status: ledger.StatusCompleted, CreatedAt: now},
	}
}

func ids(recs []*ledger.Record) []string {
	var out []string
	for _, r := range recs {
		out = append(out, r.ID)
	}
	slices.Sort(out)
	return out
}

func TestDescendantRunsWalksTheWholeChain(t *testing.T) {
	t.Parallel()
	recs := nestedRecs(time.Now().UTC())
	if got := ids(descendantRuns(recs, "run_boss")); !slices.Equal(got, []string{"run_leaf", "run_mid"}) {
		t.Fatalf("descendants of boss = %v, want mid and its child", got)
	}
	if got := ids(descendantRuns(recs, "run_mid")); !slices.Equal(got, []string{"run_leaf"}) {
		t.Fatalf("descendants of mid = %v", got)
	}
	if got := descendantRuns(recs, "run_leaf"); len(got) != 0 {
		t.Fatalf("a leaf has descendants: %v", ids(got))
	}
}

func TestDescendantRunsToleratesACycleAndNilRecords(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	recs := []*ledger.Record{
		nil,
		{ID: "a", ParentRunID: "c", CreatedAt: now},
		{ID: "b", ParentRunID: "a", CreatedAt: now},
		{ID: "c", ParentRunID: "b", CreatedAt: now},
		{ID: "root", CreatedAt: now},
		{ID: "x", ParentRunID: "root", CreatedAt: now},
	}
	if got := ids(descendantRuns(recs, "root")); !slices.Equal(got, []string{"x"}) {
		t.Fatalf("descendants of root = %v; a parent cycle elsewhere must not leak in or loop", got)
	}
	if got := ids(descendantRuns(recs, "a")); !slices.Equal(got, []string{"b", "c"}) {
		t.Fatalf("descendants inside a cycle = %v, want b and c once each", got)
	}
}

func TestDelegatedChildAllowAndRecordPathsCoverGrandchildren(t *testing.T) {
	t.Parallel()
	cfg, store, boss, recs := chainFixture(t)
	leaf, mid := recs["leaf"], recs["mid"]
	allow, notes := delegatedChildAllow(cfg, store, boss)
	if len(notes) != 0 {
		t.Fatalf("a real chain left notes: %v", notes)
	}
	for _, want := range scope.Allowed("own-memory", "heartbeat", leaf.ID) {
		if !slices.Contains(allow, want) {
			t.Errorf("boss allow-list misses the grandchild's %q", want)
		}
	}
	for _, e := range allow {
		if strings.Contains(e, recs["other"].ID) || strings.Contains(e, recs["other_child"].ID) {
			t.Errorf("allow-list leaked an unrelated run: %q", e)
		}
	}
	paths := delegatedChildRecordPaths(cfg, store, boss)
	for _, want := range []string{"memory/events/" + mid.ID + ".json", "memory/events/" + leaf.ID + ".json"} {
		if !paths[want] {
			t.Errorf("record paths miss %q (got %v)", want, paths)
		}
	}
	if paths["memory/events/"+recs["other_child"].ID+".json"] {
		t.Error("record paths include an unrelated run's child")
	}
}

func TestRunGuardChildRunsIncludeGrandchildren(t *testing.T) {
	t.Parallel()
	cfg, store, boss, recs := chainFixture(t)
	g := newRunGuard(cfg.WorkspaceDir, store, cfg, boss, true)
	want := []string{recs["leaf"].ID, recs["mid"].ID}
	slices.Sort(want)
	if got := ids(g.childRuns()); !slices.Equal(got, want) {
		t.Fatalf("guard children = %v, want the whole delegated chain %v", got, want)
	}
}

// boss delegates to mid, and mid delegates to heartbeat, all inside boss's one
// omp call. The grandchild's record, outputs and cron entry belong to the
// delegated chain: boss must keep them and must not fail for them.
func TestNestedDelegationKeepsTheGrandchildsRecord(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	for _, name := range []string{"boss", "mid"} {
		mustWrite(t, filepath.Join(root, "skills", name, "skill.toml"),
			"name = \""+name+"\"\nentrypoint = \"SKILL.md\"\nwrite_scope = \"own-memory\"\nmodel = \"small\"\ntools = [\"read\", \"write\"]\n")
		mustWrite(t, filepath.Join(root, "skills", name, "SKILL.md"), "# "+name+"\nDelegate.\n")
	}
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["boss"] = config.SkillConfig{Enabled: true, Delegate: config.SkillDelegate{Skills: []string{"mid"}, Actions: []string{"run"}}}
	cfg.Skills["mid"] = config.SkillConfig{Enabled: true, Delegate: config.SkillDelegate{Skills: []string{"heartbeat"}, Actions: []string{"run"}}}
	now := time.Date(2026, 10, 8, 8, 0, 0, 0, time.UTC)
	runIDOf := func(req omp.Request) string {
		for _, kv := range req.ExtraEnv {
			if v, ok := strings.CutPrefix(kv, RunIDEnv+"="); ok {
				return v
			}
		}
		return ""
	}
	var midID, leafID string
	midOMP := &fakeOMP{text: "mid result", inspect: func(req omp.Request) error {
		runID := runIDOf(req)
		if runID == "" {
			return nil
		}
		leaf, err := Delegate(context.Background(), cfg, runID, "heartbeat", DelegateOptions{Action: "run", CallerRunID: runID},
			Deps{OMP: &fakeOMP{text: "HEARTBEAT_OK from the grandchild"}, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return now }})
		if err != nil {
			return err
		}
		leafID = leaf.ID
		return nil
	}}
	bossOMP := &fakeOMP{text: "boss result", inspect: func(req omp.Request) error {
		runID := runIDOf(req)
		if runID == "" {
			return nil
		}
		mid, err := Delegate(context.Background(), cfg, runID, "mid", DelegateOptions{Action: "run", CallerRunID: runID},
			Deps{OMP: midOMP, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return now }})
		if err != nil {
			return err
		}
		midID = mid.ID
		return nil
	}}
	rec, err := Run(context.Background(), cfg, Options{Skill: "boss", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: bossOMP, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if midID == "" || leafID == "" {
		t.Fatalf("the chain did not run: mid=%q leaf=%q rec=%+v", midID, leafID, rec)
	}
	if rec.SkillSuccess == nil || !*rec.SkillSuccess || rec.ScopeOK == nil || !*rec.ScopeOK {
		t.Fatalf("boss failed for its delegated chain: success=%v scope_ok=%v error=%q", rec.SkillSuccess, rec.ScopeOK, rec.Error)
	}
	store := ledger.New(root)
	if _, err := store.Load(leafID); err != nil {
		t.Fatalf("the grandchild's record was erased: %v", err)
	}
	cron, err := store.LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	if e := cron["heartbeat"]; e.TotalRuns != 1 {
		t.Fatalf("heartbeat cron entry = %+v, want the grandchild's run counted once", e)
	}
	if e := cron["mid"]; e.TotalRuns != 1 {
		t.Fatalf("mid cron entry = %+v, want the direct child's run counted once", e)
	}
	if _, err := os.Stat(filepath.Join(root, "memory", "events", leafID+".json")); err != nil {
		t.Fatalf("grandchild record file missing: %v", err)
	}
}

// A delegated run cannot send, so what its own child queued stays in the outbox
// for the run that holds the credentials. That run must send it, or the
// grandchild's result never reaches the operator.
func TestNestedDelegationDeliversTheGrandchildsNotification(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	for _, name := range []string{"boss", "mid"} {
		mustWrite(t, filepath.Join(root, "skills", name, "skill.toml"),
			"name = \""+name+"\"\nentrypoint = \"SKILL.md\"\nwrite_scope = \"own-memory\"\nmodel = \"small\"\ntools = [\"read\", \"write\"]\n")
		mustWrite(t, filepath.Join(root, "skills", name, "SKILL.md"), "# "+name+"\nDelegate.\n")
	}
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["boss"] = config.SkillConfig{Enabled: true, Delegate: config.SkillDelegate{Skills: []string{"mid"}, Actions: []string{"run"}}}
	cfg.Skills["mid"] = config.SkillConfig{Enabled: true, Delegate: config.SkillDelegate{Skills: []string{"heartbeat"}, Actions: []string{"run"}}}
	cfg.Channels.Telegram.Enabled = true
	cfg.Grants = map[string]config.Grant{"notify": {Capabilities: []string{"sends_notifications"}, Runtime: "any"}}
	now := time.Date(2026, 10, 8, 8, 0, 0, 0, time.UTC)
	n := &tickNotifier{}
	runIDOf := func(req omp.Request) string {
		for _, kv := range req.ExtraEnv {
			if v, ok := strings.CutPrefix(kv, RunIDEnv+"="); ok {
				return v
			}
		}
		return ""
	}
	var leafID string
	midOMP := &fakeOMP{text: "mid result", inspect: func(req omp.Request) error {
		runID := runIDOf(req)
		if runID == "" {
			return nil
		}
		leaf, err := Delegate(context.Background(), cfg, runID, "heartbeat", DelegateOptions{Action: "run", CallerRunID: runID},
			Deps{OMP: &fakeOMP{text: "HEARTBEAT_OK from the grandchild\nall checks passed"}, Git: noopGit{}, Notify: n, Now: func() time.Time { return now }})
		leafID = ""
		if leaf != nil {
			leafID = leaf.ID
		}
		return err
	}}
	bossOMP := &fakeOMP{text: "boss result", inspect: func(req omp.Request) error {
		runID := runIDOf(req)
		if runID == "" {
			return nil
		}
		_, err := Delegate(context.Background(), cfg, runID, "mid", DelegateOptions{Action: "run", CallerRunID: runID},
			Deps{OMP: midOMP, Git: noopGit{}, Notify: n, Now: func() time.Time { return now }})
		return err
	}}
	if _, err := Run(context.Background(), cfg, Options{Skill: "boss", NoGit: true, NoScore: true}, Deps{
		OMP: bossOMP, Git: noopGit{}, Notify: n, Now: func() time.Time { return now },
	}); err != nil {
		t.Fatal(err)
	}
	var bodies []string
	for _, m := range n.sent {
		bodies = append(bodies, m.Body)
	}
	all := strings.Join(bodies, "\n")
	for _, want := range []string{"HEARTBEAT_OK from the grandchild", "mid result", "boss result"} {
		if !strings.Contains(all, want) {
			t.Errorf("the operator never got %q; sent %q", want, bodies)
		}
	}
	got, err := ledger.New(root).Load(leafID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Notify != ledger.NotifyDelivered {
		t.Fatalf("grandchild record notify = %q, want delivered", got.Notify)
	}
}
