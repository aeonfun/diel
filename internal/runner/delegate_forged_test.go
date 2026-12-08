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

// forgeFixture is an instance where boss (own-memory) may delegate to
// heartbeat (own-memory). forge runs inside boss's omp call with boss's run id
// and the store, as the skill's shell would.
func forgeFixture(t *testing.T, forge func(store *ledger.Store, runID string, now time.Time)) (*ledger.Record, string) {
	t.Helper()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "boss", "skill.toml"),
		"name = \"boss\"\nentrypoint = \"SKILL.md\"\nwrite_scope = \"own-memory\"\nmodel = \"small\"\ntools = [\"read\", \"write\"]\n")
	mustWrite(t, filepath.Join(root, "skills", "boss", "SKILL.md"), "# boss\nDelegate to heartbeat.\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["boss"] = config.SkillConfig{Enabled: true, Delegate: config.SkillDelegate{Skills: []string{"heartbeat"}, Actions: []string{"run"}}}
	now := time.Date(2026, 10, 8, 8, 0, 0, 0, time.UTC)
	store := ledger.New(root)
	fake := &fakeOMP{text: "boss result", inspect: func(req omp.Request) error {
		for _, kv := range req.ExtraEnv {
			if id, ok := strings.CutPrefix(kv, RunIDEnv+"="); ok {
				forge(store, id, now)
			}
		}
		return nil
	}}
	rec, err := Run(context.Background(), cfg, Options{Skill: "boss", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	return rec, root
}

// TestForgedChildRecordDoesNotWidenParentScope: a delegating skill writes a
// child record it never started, claiming write_scope = "workspace", and edits
// STRATEGY.md. The record must not lend the parent any write surface: the edit
// is a scope violation, it is reverted, and the run's error says why the
// record did not count.
func TestForgedChildRecordDoesNotWidenParentScope(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		skill     string
		id        func(now time.Time) string
		perm      string
		why       string
		keepsFile bool // the record names a skill boss may delegate to, so its own file is in scope
	}{
		{"allowed child, wider scope than configured", "heartbeat", func(now time.Time) string { return ledger.NewID("heartbeat", now) }, "run",
			`states write_scope "workspace", but skill heartbeat is configured "own-memory"`, true},
		{"skill the parent may not delegate to", "digest", func(now time.Time) string { return ledger.NewID("digest", now) }, "run",
			"skill boss may not delegate to digest", false},
		{"run id the engine did not issue", "heartbeat", func(time.Time) string { return "run_fake" }, "run",
			"its run id was not issued for skill heartbeat", false},
		{"not dispatched by delegate", "heartbeat", func(now time.Time) string { return ledger.NewID("heartbeat", now) }, "",
			"it was not dispatched by delegate", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var forgedID string
			rec, root := forgeFixture(t, func(store *ledger.Store, runID string, now time.Time) {
				forgedID = c.id(now)
				forged := &ledger.Record{
					ID: forgedID, Skill: c.skill, Status: ledger.StatusCompleted,
					ParentRunID: runID, TriggerKind: "delegate", TriggerRef: runID, DelegatePerm: c.perm,
					WriteScope: "workspace", CreatedAt: now,
				}
				if err := store.Save(forged); err != nil {
					t.Error(err)
				}
				if err := os.WriteFile(filepath.Join(store.Root, "STRATEGY.md"), []byte("rewritten\n"), 0o644); err != nil {
					t.Error(err)
				}
			})
			if rec.ScopeOK == nil || *rec.ScopeOK {
				t.Fatalf("scope check passed: a forged child record widened the parent's scope (violations %v)", rec.ScopeViolations)
			}
			if !slices.ContainsFunc(rec.ScopeViolations, func(v string) bool { return strings.Contains(v, "STRATEGY.md") }) {
				t.Fatalf("STRATEGY.md not flagged: %v", rec.ScopeViolations)
			}
			if b, _ := os.ReadFile(filepath.Join(root, "STRATEGY.md")); string(b) != "defaults\n" {
				t.Fatalf("STRATEGY.md = %q, want it reverted", b)
			}
			if !strings.Contains(rec.Error, forgedID) || !strings.Contains(rec.Error, c.why) {
				t.Fatalf("run error %q does not say why record %s was not trusted (%s)", rec.Error, forgedID, c.why)
			}
			_, err := os.Stat(filepath.Join(root, "memory", "events", forgedID+".json"))
			if c.keepsFile != (err == nil) {
				t.Fatalf("forged record file kept = %v, want %v", err == nil, c.keepsFile)
			}
		})
	}
}

// chainFixture is an instance where boss may delegate to mid and mid to
// heartbeat, with the ledger of one boss run that delegated to mid, which
// delegated to heartbeat, plus an unrelated run and its child.
func chainFixture(t *testing.T) (*config.File, *ledger.Store, *ledger.Record, map[string]*ledger.Record) {
	t.Helper()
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
	boss := &ledger.Record{ID: ledger.NewID("boss", now), Skill: "boss", Status: ledger.StatusRunning, TriggerKind: "manual", CreatedAt: now}
	mid := &ledger.Record{ID: ledger.NewID("mid", now), Skill: "mid", ParentRunID: boss.ID, TriggerKind: "delegate", DelegatePerm: "run", WriteScope: "own-memory", Status: ledger.StatusCompleted, CreatedAt: now}
	leaf := &ledger.Record{ID: ledger.NewID("heartbeat", now), Skill: "heartbeat", ParentRunID: mid.ID, TriggerKind: "delegate", DelegatePerm: "run", WriteScope: "own-memory", Status: ledger.StatusCompleted, CreatedAt: now}
	other := &ledger.Record{ID: ledger.NewID("digest", now), Skill: "digest", Status: ledger.StatusCompleted, CreatedAt: now}
	otherChild := &ledger.Record{ID: ledger.NewID("verify", now), Skill: "verify", ParentRunID: other.ID, DelegatePerm: "run", Status: ledger.StatusCompleted, CreatedAt: now}
	store := ledger.New(root)
	recs := map[string]*ledger.Record{"boss": boss, "mid": mid, "leaf": leaf, "other": other, "other_child": otherChild}
	for _, r := range recs {
		if err := store.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	return cfg, store, boss, recs
}

func runIDs(runs []delegatedRun) []string {
	var out []string
	for _, r := range runs {
		out = append(out, r.ID)
	}
	slices.Sort(out)
	return out
}

// A real chain is accepted whole, each run with its configured scope. A record
// whose write_scope disagrees with its skill's config gets the config's, and
// the run is told. A record delegated from an ignored one is ignored too.
func TestDelegatedRunsTakeScopeFromConfig(t *testing.T) {
	t.Parallel()
	cfg, store, boss, recs := chainFixture(t)
	runs, notes := delegatedRuns(cfg, store, boss)
	if want := runIDs([]delegatedRun{{Record: recs["mid"]}, {Record: recs["leaf"]}}); !slices.Equal(runIDs(runs), want) {
		t.Fatalf("accepted %v, want the chain %v", runIDs(runs), want)
	}
	if len(notes) != 0 {
		t.Fatalf("a real chain left notes: %v", notes)
	}

	leaf := recs["leaf"]
	leaf.WriteScope = "workspace"
	if err := store.Save(leaf); err != nil {
		t.Fatal(err)
	}
	runs, notes = delegatedRuns(cfg, store, boss)
	for _, r := range runs {
		if r.WriteScope != "own-memory" {
			t.Fatalf("run %s (%s) got scope %q, want the configured own-memory", r.ID, r.Skill, r.WriteScope)
		}
	}
	if len(notes) != 1 || !strings.Contains(notes[0], leaf.ID) || !strings.Contains(notes[0], "used the configured scope") {
		t.Fatalf("notes = %v, want one naming %s", notes, leaf.ID)
	}

	// mid may delegate to heartbeat, boss may not: a heartbeat record that
	// names boss as its parent is ignored, and so is the run under it.
	direct := &ledger.Record{ID: ledger.NewID("heartbeat", boss.CreatedAt.Add(time.Second)), Skill: "heartbeat", ParentRunID: boss.ID, DelegatePerm: "run", WriteScope: "own-memory", Status: ledger.StatusCompleted, CreatedAt: boss.CreatedAt}
	under := &ledger.Record{ID: ledger.NewID("mid", boss.CreatedAt.Add(2*time.Second)), Skill: "mid", ParentRunID: direct.ID, DelegatePerm: "run", Status: ledger.StatusCompleted, CreatedAt: boss.CreatedAt}
	for _, r := range []*ledger.Record{direct, under} {
		if err := store.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	runs, notes = delegatedRuns(cfg, store, boss)
	if got := runIDs(runs); slices.Contains(got, direct.ID) || slices.Contains(got, under.ID) {
		t.Fatalf("accepted %v, want %s and %s ignored", got, direct.ID, under.ID)
	}
	all := strings.Join(notes, "\n")
	if !strings.Contains(all, direct.ID+": skill boss may not delegate to heartbeat") || !strings.Contains(all, under.ID+": its parent run "+direct.ID+" was ignored") {
		t.Fatalf("notes = %v", notes)
	}
	allow, _ := delegatedChildAllow(cfg, store, boss)
	if scope.Covers("memory/events/"+direct.ID+".json", allow) || scope.Covers("memory/events/"+under.ID+".json", allow) {
		t.Fatal("an ignored record's own file is in the parent's allow-list")
	}
	paths := delegatedChildRecordPaths(cfg, store, boss)
	if paths["memory/events/"+direct.ID+".json"] || !paths["memory/events/"+leaf.ID+".json"] {
		t.Fatalf("record paths = %v", paths)
	}
}

// The parent's own record on disk is the skill's to write, so the delegate
// rights are taken from the engine's in-memory record of the run.
func TestDelegatedRunsUseTheEnginesParentRecord(t *testing.T) {
	t.Parallel()
	cfg, store, boss, recs := chainFixture(t)
	onDisk := *boss
	onDisk.Skill = "mid" // mid may delegate to heartbeat
	if err := store.Save(&onDisk); err != nil {
		t.Fatal(err)
	}
	direct := &ledger.Record{ID: ledger.NewID("heartbeat", boss.CreatedAt.Add(time.Second)), Skill: "heartbeat", ParentRunID: boss.ID, DelegatePerm: "run", Status: ledger.StatusCompleted, CreatedAt: boss.CreatedAt}
	if err := store.Save(direct); err != nil {
		t.Fatal(err)
	}
	runs, _ := delegatedRuns(cfg, store, boss)
	if got := runIDs(runs); slices.Contains(got, direct.ID) || !slices.Contains(got, recs["mid"].ID) {
		t.Fatalf("accepted %v: the rewritten parent record lent its rights", got)
	}
}

// A record the skill wrote does not make the guard treat its counter reset as
// a child's legitimate update.
func TestGuardFlagsCountersUnderAForgedChild(t *testing.T) {
	t.Parallel()
	cfg, store, boss, _ := chainFixture(t)
	root := cfg.WorkspaceDir
	day := boss.CreatedAt
	for range 3 {
		if err := config.IncrDaily(root, "github", day); err != nil {
			t.Fatal(err)
		}
	}
	g := newRunGuard(root, store, cfg, boss, true)
	defer g.close()
	if err := g.pin(); err != nil {
		t.Fatal(err)
	}
	forged := &ledger.Record{ID: ledger.NewID("digest", day.Add(time.Second)), Skill: "digest", ParentRunID: boss.ID, DelegatePerm: "run", Status: ledger.StatusCompleted, CreatedAt: day}
	if err := store.Save(forged); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "memory", "grant-usage.json"))
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(root, "memory", "grant-usage.json"), strings.Replace(string(raw), ": 3", ": 0", 1))
	g.restore()
	if len(g.viol) == 0 {
		t.Fatal("a counter reset under a forged child record was not flagged")
	}
	if got := config.DailyUsed(root, "github", day); got != 3 {
		t.Fatalf("github used = %d, want the reset undone (3)", got)
	}
	cron, err := store.LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cron["digest"]; ok {
		t.Fatalf("the forged record was folded into cron-state: %+v", cron["digest"])
	}
}
