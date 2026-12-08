package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/scope"
)

// TestCleanRelPaths pins the sanitizer applied to a skill's declared
// permissions.write list before it widens the scope allow-list: empty,
// absolute, and workspace-escaping (.. / .) entries are dropped so a skill
// cannot grant itself write access outside the workspace, while ordinary
// relative paths pass through cleaned.
func TestCleanRelPaths(t *testing.T) {
	t.Parallel()
	got := cleanRelPaths([]string{
		"  output/x  ",  // trimmed, kept
		"",              // dropped
		"/etc/passwd",   // absolute, dropped
		"..",            // parent, dropped
		"../secret",     // escapes, dropped
		".",             // current dir, dropped
		"a/../b",        // cleans to b, kept
		"a/../../c",     // cleans to ../c, dropped
		"skills/x/y.md", // kept
	})
	want := []string{"output/x", "b", "skills/x/y.md"}
	if len(got) != len(want) {
		t.Fatalf("cleanRelPaths = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("cleanRelPaths[%d] = %q, want %q (full %v)", i, got[i], want[i], got)
		}
	}
}

func TestDelegateRecordsParentEdge(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	// A parent skill that may delegate a run to heartbeat.
	cfg.Skills["monolith"] = config.SkillConfig{
		Delegate: config.SkillDelegate{Skills: []string{"heartbeat"}, Actions: []string{"run"}},
	}
	store := ledger.New(root)
	parent := &ledger.Record{ID: "run_parent", Skill: "monolith", Status: ledger.StatusRunning, CreatedAt: time.Now().UTC()}
	if err := store.Save(parent); err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	deps := Deps{OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC) }}

	rec, err := Delegate(context.Background(), cfg, "run_parent", "heartbeat", DelegateOptions{Action: "run"}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if rec.ParentRunID != "run_parent" {
		t.Fatalf("parent edge = %q", rec.ParentRunID)
	}
	if rec.TriggerKind != "delegate" || rec.TriggerRef != "run_parent" {
		t.Fatalf("trigger = %q ref %q", rec.TriggerKind, rec.TriggerRef)
	}
	if rec.DelegatePerm != "run" {
		t.Fatalf("permission = %q", rec.DelegatePerm)
	}
	if rec.SkillSuccess == nil || !*rec.SkillSuccess {
		t.Fatalf("child run failed: %+v", rec)
	}
	// The edge is walkable by trace.
	recs, _ := store.List()
	troot, target, err := ledger.BuildTrace(recs, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if troot.Record.ID != "run_parent" || target.ID != rec.ID {
		t.Fatalf("trace root %s target %s", troot.Record.ID, target.ID)
	}
}

func TestDelegateTypedHandoffPersistsAndReachesChild(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["monolith"] = config.SkillConfig{
		Delegate: config.SkillDelegate{Skills: []string{"heartbeat"}, Actions: []string{"run"}},
	}
	store := ledger.New(root)
	if err := store.Save(&ledger.Record{ID: "run_parent", Skill: "monolith", Status: ledger.StatusRunning, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	handoff, err := ledger.ParseHandoff([]byte(`{"type":"epoch.spec","version":1,"payload":{"spec_path":"output/spec/latest.json","requirements":["tests"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	var childReq omp.Request
	fake := &fakeOMP{text: "HEARTBEAT_OK", inspect: func(req omp.Request) error {
		if req.PromptFile != "" {
			childReq = req
		}
		return nil
	}}
	rec, err := Delegate(context.Background(), cfg, "run_parent", "heartbeat", DelegateOptions{
		Action: "run", Var: "legacy summary", Handoff: handoff,
	}, Deps{OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return time.Date(2026, 9, 28, 8, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Handoff == nil || rec.Handoff.Ref() != "epoch.spec@v1" {
		t.Fatalf("record handoff = %+v", rec.Handoff)
	}
	if !strings.Contains(childReq.Prompt, `Typed handoff epoch.spec@v1`) ||
		!strings.Contains(childReq.Prompt, `"spec_path":"output/spec/latest.json"`) {
		t.Fatalf("child prompt missing typed handoff:\n%s", childReq.Prompt)
	}
	if !strings.Contains(childReq.Prompt, "Operator var: legacy summary") {
		t.Fatalf("legacy var compatibility lost:\n%s", childReq.Prompt)
	}
	var handoffPath string
	for _, e := range childReq.ExtraEnv {
		if strings.HasPrefix(e, "AEON_HANDOFF_FILE=") {
			handoffPath = strings.TrimPrefix(e, "AEON_HANDOFF_FILE=")
		}
	}
	if handoffPath == "" {
		t.Fatalf("child env missing AEON_HANDOFF_FILE: %v", childReq.ExtraEnv)
	}
	raw, err := os.ReadFile(handoffPath)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ledger.ParseHandoff(raw)
	if err != nil || parsed.Ref() != "epoch.spec@v1" {
		t.Fatalf("handoff file = %s, err %v", raw, err)
	}
	saved, err := store.Load(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Handoff == nil || saved.Handoff.Ref() != "epoch.spec@v1" {
		t.Fatalf("ledger lost handoff: %+v", saved.Handoff)
	}
}

func TestDelegateTypedHandoffRedactedInLedger(t *testing.T) {
	const secret = "sk-ant-handoff-secret-0123456789"
	t.Setenv("ANTHROPIC_API_KEY", secret)
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["monolith"] = config.SkillConfig{
		Delegate: config.SkillDelegate{Skills: []string{"heartbeat"}, Actions: []string{"run"}},
	}
	store := ledger.New(root)
	if err := store.Save(&ledger.Record{ID: "run_parent", Skill: "monolith", Status: ledger.StatusRunning, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	handoff, err := ledger.ParseHandoff([]byte(`{"type":"epoch.spec","version":1,"payload":{"note":"token ` + secret + `"}}`))
	if err != nil {
		t.Fatal(err)
	}
	var childPrompt string
	fake := &fakeOMP{text: "HEARTBEAT_OK", inspect: func(req omp.Request) error {
		if req.PromptFile != "" {
			childPrompt = req.Prompt
		}
		return nil
	}}
	rec, err := Delegate(context.Background(), cfg, "run_parent", "heartbeat", DelegateOptions{Action: "run", Handoff: handoff},
		Deps{OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return time.Date(2026, 9, 28, 8, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(childPrompt, secret) {
		t.Fatalf("child must get the handoff as given:\n%s", childPrompt)
	}
	raw, err := os.ReadFile(store.Path(rec.ID))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) || !strings.Contains(string(raw), omp.Redacted) {
		t.Fatalf("persisted handoff not redacted:\n%s", raw)
	}
	saved, err := store.Load(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := saved.Handoff.Validate(); err != nil {
		t.Fatalf("redacted handoff no longer valid: %v", err)
	}
}

func TestDelegateDeniedWithoutGrant(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	store := ledger.New(root)
	parent := &ledger.Record{ID: "run_parent", Skill: "loner", Status: ledger.StatusRunning, CreatedAt: time.Now().UTC()}
	if err := store.Save(parent); err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	deps := Deps{OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return time.Now().UTC() }}
	if _, err := Delegate(context.Background(), cfg, "run_parent", "heartbeat", DelegateOptions{Action: "run"}, deps); err == nil {
		t.Fatal("delegation without declared targets must be denied")
	}
	if fake.calls != 0 {
		t.Fatal("denied delegation must not run the child")
	}
}

// TestDelegatedChildAllowCoversChildSurface pins that the parent-run allow-list
// extension covers exactly the write surface of runs delegated by that parent -
// each child's own-memory paths and ledger record - and nothing from unrelated
// runs.
func TestDelegatedChildAllowCoversChildSurface(t *testing.T) {
	t.Parallel()
	cfg, store, boss, recs := chainFixture(t)
	mid := recs["mid"]

	got, _ := delegatedChildAllow(cfg, store, boss)

	for _, want := range scope.Allowed("own-memory", "mid", mid.ID) {
		if !slices.Contains(got, want) {
			t.Errorf("child allow-list missing %q (got %v)", want, got)
		}
	}
	for _, e := range got {
		if strings.Contains(e, recs["other"].ID) || strings.Contains(e, "digest") || strings.Contains(e, "verify") {
			t.Errorf("child allow-list leaked unrelated run surface %q", e)
		}
	}
}

// TestParentScopeRetainsDelegatedChildWrites reproduces the delegation bug: a
// parent run's post-run scope Diff/Revert treated a completed child's ledger
// record and outputs as illegal writes and deleted them, dropping the edge from
// `aeon trace`. With the allow-list extension the child's writes are
// permitted.
func TestParentScopeRetainsDelegatedChildWrites(t *testing.T) {
	t.Parallel()
	cfg, store, boss, _ := chainFixture(t)
	root := cfg.WorkspaceDir

	before, err := scope.Take(root)
	if err != nil {
		t.Fatal(err)
	}

	child := &ledger.Record{ID: ledger.NewID("mid", boss.CreatedAt.Add(time.Second)), Skill: "mid", ParentRunID: boss.ID, DelegatePerm: "run", WriteScope: "own-memory", Status: ledger.StatusCompleted, CreatedAt: time.Now().UTC()}
	if err := store.Save(child); err != nil {
		t.Fatal(err)
	}
	for rel, body := range map[string]string{
		"output/mid/latest.md": "status: PASSED",
		"memory/mid/seen.md":   "checked " + boss.ID,
	} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	after, err := scope.Take(root)
	if err != nil {
		t.Fatal(err)
	}

	allow := scope.Allowed("", "boss", boss.ID)
	childAllow, _ := delegatedChildAllow(cfg, store, boss)
	allow = append(allow, childAllow...)

	var flagged []string
	for _, c := range scope.Diff(before, after, allow) {
		if !c.Allowed {
			flagged = append(flagged, c.Path)
		}
	}
	if len(flagged) != 0 {
		t.Fatalf("parent scope flagged delegated child writes as violations: %v", flagged)
	}
}

func TestManualRunTriggerKind(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return time.Now().UTC() },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.TriggerKind != "manual" {
		t.Fatalf("manual run trigger = %q", rec.TriggerKind)
	}
}

// TestDelegatedChildHonorsUnattendedGates: a delegated child runs unattended,
// so the daily spend cap and the medium-risk grant gate apply to it exactly as
// to a scheduled run. Before, Scheduled=false let a monolith tick bypass both.
func TestDelegatedChildHonorsUnattendedGates(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*config.File, *ledger.Store, time.Time) {
		t.Helper()
		root := t.TempDir()
		writeInstance(t, root)
		cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
		if err != nil {
			t.Fatal(err)
		}
		cfg.Skills["monolith"] = config.SkillConfig{
			Delegate: config.SkillDelegate{Skills: []string{"heartbeat"}, Actions: []string{"run"}},
		}
		now := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
		store := ledger.New(root)
		if err := store.Save(&ledger.Record{ID: "run_parent", Skill: "monolith", Status: ledger.StatusRunning, CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
		return cfg, store, now
	}

	t.Run("spend cap", func(t *testing.T) {
		cfg, store, now := setup(t)
		cfg.Scheduler.DailyCostCapUSD = 1.0
		done := now.Add(-time.Hour)
		if err := store.Save(&ledger.Record{ID: "run_prior", Skill: "digest", Status: ledger.StatusCompleted, CompletedAt: &done, Usage: ledger.Usage{CostUSD: 1.5}}); err != nil {
			t.Fatal(err)
		}
		fake := &fakeOMP{text: "should not run"}
		rec, err := Delegate(context.Background(), cfg, "run_parent", "heartbeat", DelegateOptions{Action: "run"}, Deps{OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return now }})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(rec.Error, "spend cap:") || fake.calls != 0 {
			t.Fatalf("delegated child over the daily cap must skip without invoking omp: error %q calls %d", rec.Error, fake.calls)
		}
	})

	t.Run("medium risk grants", func(t *testing.T) {
		cfg, _, now := setup(t)
		manifest := "name = \"heartbeat\"\nentrypoint = \"SKILL.md\"\nwrite_scope = \"own-memory\"\nmodel = \"small\"\nrisk = \"medium\"\ncapabilities = [\"sends_notifications\"]\ntools = [\"read\", \"write\"]\n"
		if err := os.WriteFile(filepath.Join(cfg.WorkspaceDir, "skills", "heartbeat", "skill.toml"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg.Grants = nil
		fake := &fakeOMP{text: "should not run"}
		rec, err := Delegate(context.Background(), cfg, "run_parent", "heartbeat", DelegateOptions{Action: "run"}, Deps{OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return now }})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(rec.Error, "medium skill missing grants:") || fake.calls != 0 {
			t.Fatalf("delegated medium child without grants must skip without invoking omp: error %q calls %d", rec.Error, fake.calls)
		}
	})
}

// Issue #474: a child a skill starts with `aeon delegate` runs inside the
// parent's omp process tree, which has no channel credentials (and, sandboxed,
// cannot read daemon.env). It queues its notification instead of sending, and
// the parent engine delivers it after its own omp call.
func TestDelegatedChildQueuesNotificationForParent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["monolith"] = config.SkillConfig{
		Delegate: config.SkillDelegate{Skills: []string{"heartbeat"}, Actions: []string{"run"}},
	}
	cfg.Channels.Telegram.Enabled = true
	cfg.Grants = map[string]config.Grant{"notify": {Capabilities: []string{"sends_notifications"}, Runtime: "any"}}
	store := ledger.New(root)
	now := time.Date(2026, 10, 8, 8, 0, 0, 0, time.UTC)
	parent := &ledger.Record{ID: "run_parent", Skill: "monolith", Status: ledger.StatusRunning, CreatedAt: now}
	if err := store.Save(parent); err != nil {
		t.Fatal(err)
	}
	// Someone else's queued item must not ride along with the parent's sweep.
	if err := channels.SaveOutbox(root, channels.OutboxItem{RunID: "run_other", Skill: "digest", Body: "other", Telegram: true}); err != nil {
		t.Fatal(err)
	}
	n := &tickNotifier{}
	deps := Deps{OMP: &fakeOMP{text: "HEARTBEAT_OK child result\nall checks passed"}, Git: noopGit{}, Notify: n, Now: func() time.Time { return now }}

	child, err := Delegate(context.Background(), cfg, "run_parent", "heartbeat", DelegateOptions{Action: "run", CallerRunID: "run_parent"}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if len(n.sent) != 0 {
		t.Fatalf("the child sent %d message(s) itself; it must only queue", len(n.sent))
	}
	if child.Notify != ledger.NotifyPending {
		t.Fatalf("child notify = %q, want pending", child.Notify)
	}
	queued := func() map[string]bool {
		items, err := channels.ListOutbox(root)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, it := range items {
			out[it.RunID] = true
		}
		return out
	}
	if !queued()[child.ID] {
		t.Fatal("the child's notification is not queued in the outbox")
	}

	paths := deliverChildNotifications(context.Background(), cfg, store, deps, parent, "local", now)
	if len(n.sent) != 1 || !strings.Contains(n.sent[0].Body, "HEARTBEAT_OK child result") {
		t.Fatalf("parent should send exactly the child's message, sent %+v", n.sent)
	}
	if q := queued(); q[child.ID] || !q["run_other"] {
		t.Fatalf("outbox after delivery = %v; want the child's item gone and the other kept", q)
	}
	got, err := store.Load(child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Notify != ledger.NotifyDelivered {
		t.Fatalf("child record notify = %q, want delivered", got.Notify)
	}
	if want := filepath.Join("memory", "events", child.ID+".json"); !slices.Contains(paths, want) {
		t.Fatalf("updated child record %s not returned for the parent's commit: %v", want, paths)
	}
	// Nothing left to send on a second sweep.
	if deliverChildNotifications(context.Background(), cfg, store, deps, parent, "local", now); len(n.sent) != 1 {
		t.Fatalf("a delivered child notification was sent again: %d sends", len(n.sent))
	}

	// An engine caller (heartbeat loop, follow-up) runs in-process with the
	// operator's credentials and still sends directly.
	direct, err := Delegate(context.Background(), cfg, "run_parent", "heartbeat", DelegateOptions{Action: "run", EngineParent: true}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if direct.Notify != ledger.NotifyDelivered || len(n.sent) != 2 {
		t.Fatalf("engine-parent child notify = %q after %d sends; want a direct delivery", direct.Notify, len(n.sent))
	}
}

// The parent's own run sends what its skill-issued child queued, after its omp
// call returns and before its own message.
func TestParentRunDeliversChildNotification(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "boss", "skill.toml"),
		"name = \"boss\"\nentrypoint = \"SKILL.md\"\nwrite_scope = \"own-memory\"\nmodel = \"small\"\ntools = [\"read\", \"write\"]\n")
	mustWrite(t, filepath.Join(root, "skills", "boss", "SKILL.md"), "# boss\nDelegate to heartbeat.\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["boss"] = config.SkillConfig{
		Enabled:  true,
		Delegate: config.SkillDelegate{Skills: []string{"heartbeat"}, Actions: []string{"run"}},
	}
	cfg.Channels.Telegram.Enabled = true
	cfg.Grants = map[string]config.Grant{"notify": {Capabilities: []string{"sends_notifications"}, Runtime: "any"}}
	now := time.Date(2026, 10, 8, 8, 0, 0, 0, time.UTC)
	n := &tickNotifier{}
	var childID string
	parentOMP := &fakeOMP{text: "boss result", inspect: func(req omp.Request) error {
		runID := ""
		for _, kv := range req.ExtraEnv {
			if v, ok := strings.CutPrefix(kv, RunIDEnv+"="); ok {
				runID = v
			}
		}
		if runID == "" {
			return nil // the scorer call
		}
		// What `aeon delegate heartbeat` does from the skill's shell.
		child, err := Delegate(context.Background(), cfg, runID, "heartbeat", DelegateOptions{Action: "run", CallerRunID: runID},
			Deps{OMP: &fakeOMP{text: "HEARTBEAT_OK from child\nall checks passed"}, Git: noopGit{}, Notify: n, Now: func() time.Time { return now }})
		if err != nil {
			return err
		}
		childID = child.ID
		if len(n.sent) != 0 {
			t.Errorf("the child sent %d message(s) from inside the parent's run", len(n.sent))
		}
		return nil
	}}
	rec, err := Run(context.Background(), cfg, Options{Skill: "boss", NoGit: true, NoScore: true}, Deps{
		OMP: parentOMP, Git: noopGit{}, Notify: n, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if childID == "" {
		t.Fatalf("the child never ran: %+v", rec)
	}
	if len(n.sent) != 2 || !strings.Contains(n.sent[0].Body, "HEARTBEAT_OK from child") || !strings.Contains(n.sent[1].Body, "boss result") {
		t.Fatalf("want the child's message then the parent's, sent %+v", n.sent)
	}
	got, err := ledger.New(root).Load(childID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Notify != ledger.NotifyDelivered {
		t.Fatalf("child record notify = %q, want delivered", got.Notify)
	}
}
