package runner

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// A run that fails closed (here: required tool work unmet) publishes none of
// the skill's own state, but its event record, the cron entry and the daily log
// are the engine's bookkeeping. On an ephemeral Actions runner they die with
// the checkout unless they are committed and pushed.
func TestFailClosedRunKeepsItsBookkeepingOnActions(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "builder", "skill.toml"),
		"name = \"builder\"\nruntime = \"any\"\nwrite_scope = \"own-memory\"\ncapabilities = [\"repository_write\"]\ntools = [\"bash\", \"task\"]\nrequired_tool_work = { task = 2 }\n")
	mustWrite(t, filepath.Join(root, "skills", "builder", "SKILL.md"), "# builder\nOpen a pull request.\n")
	initRepo(t, root)
	addOrigin(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["builder"] = config.SkillConfig{Enabled: true, Runtime: "any", WriteScope: "own-memory"}
	cfg.Grants = map[string]config.Grant{
		"repo-write": {Capabilities: []string{"repository_write"}, Targets: []string{"example-org/example-repo"}},
	}
	rec, _ := Run(context.Background(), cfg, Options{Skill: "builder", NoScore: true, NoNotify: true}, Deps{
		OMP:    registeringOMP{workspace: root, skill: "builder", body: ""},
		Git:    gitpub.Git{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC) },
	})
	if rec == nil {
		t.Fatal("no record")
	}
	if rec.Publish != ledger.PublishSkipped || rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatalf("setup: want a failed, unpublished run, got publish=%s success=%v err=%q", rec.Publish, rec.SkillSuccess, rec.Error)
	}

	event := "memory/events/" + rec.ID + ".json"
	for _, p := range []string{event, "memory/cron-state.json"} {
		if out := runGit(t, root, "ls-tree", "-r", "--name-only", "HEAD", "--", p); strings.TrimSpace(out) != p {
			t.Errorf("%s is not committed at HEAD: the failed run's bookkeeping dies with the runner", p)
		}
	}
	if dirty := runGit(t, root, "status", "--porcelain", "-uall", "--", "memory/events", "memory/cron-state.json"); strings.TrimSpace(dirty) != "" {
		t.Errorf("bookkeeping left uncommitted:\n%s", dirty)
	}
	if head, up := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD")), strings.TrimSpace(runGit(t, root, "rev-parse", "@{u}")); head != up {
		t.Errorf("the bookkeeping commit was not pushed: HEAD=%s upstream=%s", head, up)
	}
	// Nothing of the skill's own output may ride along with the bookkeeping.
	for _, p := range strings.Fields(runGit(t, root, "show", "--name-only", "--pretty=format:", "HEAD")) {
		if strings.HasPrefix(p, "output/") || strings.HasPrefix(p, "memory/skills/") {
			t.Errorf("fail-closed commit published skill state: %s", p)
		}
	}
}

// assertOnlyRecordPaths fails when a fail-closed run staged anything beyond the
// engine's own record of it: the skill's state must not ride along, and
// neither do its staged source changes under memory/proposals.
func assertOnlyRecordPaths(t *testing.T, rec *ledger.Record, staged []string) {
	t.Helper()
	allowed := map[string]bool{
		filepath.Join("memory", "events", rec.ID+".json"):                    true,
		filepath.Join("memory", "cron-state.json"):                           true,
		filepath.Join("memory", "threads"):                                   true,
		filepath.Join("memory", "outbox", rec.ID+approvalCardSuffix+".json"): true,
		filepath.FromSlash(ImproveInboxRel(rec.ID)):                          true,
	}
	for _, p := range staged {
		if !allowed[p] {
			t.Errorf("a fail-closed run staged %s; only its own record may be committed", p)
		}
	}
}

// failClosedBuilder is the required-tool fail-closed setup of
// TestFailClosedRunKeepsItsBookkeepingOnActions: a git checkout tracking a
// bare origin, whose path it returns with the config.
func failClosedBuilder(t *testing.T, root string) (*config.File, string) {
	t.Helper()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "builder", "skill.toml"),
		"name = \"builder\"\nruntime = \"any\"\nwrite_scope = \"own-memory\"\ncapabilities = [\"repository_write\"]\ntools = [\"bash\", \"task\"]\nrequired_tool_work = { task = 2 }\n")
	mustWrite(t, filepath.Join(root, "skills", "builder", "SKILL.md"), "# builder\nOpen a pull request.\n")
	initRepo(t, root)
	bare := addOrigin(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["builder"] = config.SkillConfig{Enabled: true, Runtime: "any", WriteScope: "own-memory"}
	cfg.Grants = map[string]config.Grant{
		"repo-write": {Capabilities: []string{"repository_write"}, Targets: []string{"example-org/example-repo"}},
	}
	return cfg, bare
}

// A delegated child that fails closed commits its record but does not push:
// HEAD may hold commits the parent skill made before it delegated, which only
// the parent's guard may vet, the same rule the published path keeps.
func TestFailClosedChildRunDoesNotPush(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	root := t.TempDir()
	cfg, bare := failClosedBuilder(t, root)
	// The parent's own work, committed but not yet vetted or pushed.
	mustWrite(t, filepath.Join(root, "memory", "parent-work.md"), "unvetted\n")
	runGit(t, root, "add", "memory/parent-work.md")
	runGit(t, root, "commit", "-q", "-m", "parent work")
	origin := strings.TrimSpace(runGit(t, bare, "rev-parse", "HEAD"))
	rec, _ := Run(context.Background(), cfg, Options{Skill: "builder", NoScore: true, NoNotify: true, ParentRunID: "run_parent", QueueNotify: true}, Deps{
		OMP:    registeringOMP{workspace: root, skill: "builder", body: ""},
		Git:    gitpub.Git{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC) },
	})
	if rec == nil || rec.Publish != ledger.PublishSkipped || rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatalf("setup: want a failed, unpublished child run, got %+v", rec)
	}
	event := "memory/events/" + rec.ID + ".json"
	if out := runGit(t, root, "ls-tree", "-r", "--name-only", "HEAD", "--", event); strings.TrimSpace(out) != event {
		t.Errorf("%s is not committed locally", event)
	}
	if got := strings.TrimSpace(runGit(t, bare, "rev-parse", "HEAD")); got != origin {
		t.Fatalf("a fail-closed child pushed: origin moved %s -> %s", origin, got)
	}
}

// A stopped run commits its record locally and does not push it, like the
// published path: the local commit is what survives the kill window.
func TestFailClosedRecordOfAStoppedRunIsNotPushed(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	for _, stopped := range []bool{true, false} {
		root := t.TempDir()
		writeInstance(t, root)
		initRepo(t, root)
		bare := addOrigin(t, root)
		cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
		if err != nil {
			t.Fatal(err)
		}
		store := ledger.New(root)
		now := time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC)
		rec := &ledger.Record{ID: "run_20260921T120000Z_heartbeat_abcdef", Skill: "heartbeat", Status: ledger.StatusCompleted, SkillSuccess: ledger.Bool(false), Publish: ledger.PublishSkipped, CreatedAt: now, CompletedAt: &now}
		if err := store.Save(rec); err != nil {
			t.Fatal(err)
		}
		if err := store.TouchCron("heartbeat", rec); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		if stopped {
			cancel()
		}
		origin := strings.TrimSpace(runGit(t, bare, "rev-parse", "HEAD"))
		commitFailClosedRecord(ctx, Options{}, store, Deps{Git: gitpub.Git{}}, cfg, rec, nil)
		cancel()
		event := "memory/events/" + rec.ID + ".json"
		if out := runGit(t, root, "ls-tree", "-r", "--name-only", "HEAD", "--", event); strings.TrimSpace(out) != event {
			t.Errorf("stopped=%v: %s is not committed locally", stopped, event)
		}
		pushed := strings.TrimSpace(runGit(t, bare, "rev-parse", "HEAD")) != origin
		if pushed == stopped {
			t.Errorf("stopped=%v: pushed=%v, want a push only from a live run", stopped, pushed)
		}
	}
}

// recordCaptureGit records each commit's paths, the event file it carries and
// the planned source file as they stand when the commit is made.
type recordCaptureGit struct {
	root    string
	commits []recordCommit
}

type recordCommit struct {
	paths         []string
	event, source string
}

func (g *recordCaptureGit) Commit(_ string, paths []string, _ string) (bool, error) {
	c := recordCommit{paths: append([]string(nil), paths...)}
	for _, p := range paths {
		if strings.HasPrefix(filepath.ToSlash(p), "memory/events/") {
			b, _ := os.ReadFile(filepath.Join(g.root, p))
			c.event = string(b)
		}
	}
	b, _ := os.ReadFile(filepath.Join(g.root, "internal", "x.go"))
	c.source = string(b)
	g.commits = append(g.commits, c)
	return true, nil
}

func (g *recordCaptureGit) Push(string) error { return nil }

// hashTamperNotify corrupts the coder run's result while delivering, so the run
// fails closed on its hash, and with drop it also deletes a planned source
// file so staging the run's mutations then fails.
type hashTamperNotify struct {
	root string
	drop bool
}

func (n hashTamperNotify) Send(_ context.Context, _ channels.Message) channels.Result {
	_ = filepath.WalkDir(filepath.Join(n.root, "output", "coder"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".md") {
			_ = os.WriteFile(p, []byte("tampered\n"), 0o644)
		}
		return nil
	})
	if n.drop {
		_ = os.Remove(filepath.Join(n.root, "internal", "x.go"))
	}
	return channels.Result{Status: "delivered"}
}

// The fail-closed record is committed once the run's source mutations are
// staged: the skill's edits are already put back, memory/proposals/<id> (the
// staged source changes) stays out of the commit, and a staging failure is in
// the committed record rather than only in the local one.
func TestFailClosedRecordIsCommittedAfterStaging(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	for _, drop := range []bool{false, true} {
		root := t.TempDir()
		writeInstance(t, root)
		mustWrite(t, filepath.Join(root, "go.mod"), "module example.com/app\n\ngo 1.24\n")
		mustWrite(t, filepath.Join(root, "internal/keep.go"), "package x\n")
		mustWrite(t, filepath.Join(root, "skills/coder/skill.toml"), "name = \"coder\"\nwrite_scope = \"workspace\"\nrole = \"worker\"\n")
		mustWrite(t, filepath.Join(root, "skills/coder/SKILL.md"), "Improve the engine source.\n")
		cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
		if err != nil {
			t.Fatal(err)
		}
		cfg.Skills["coder"] = config.SkillConfig{Enabled: true, WriteScope: "workspace", Role: "worker"}
		cfg.Channels.Telegram.Enabled = true
		cfg.Grants = map[string]config.Grant{"notify": {Capabilities: []string{"sends_notifications"}}}
		g := &recordCaptureGit{root: root}
		rec, _ := Run(context.Background(), cfg, Options{Skill: "coder", NoScore: true}, Deps{
			OMP: workspaceSourceOMP{}, Git: g, Notify: hashTamperNotify{root: root, drop: drop},
		})
		if rec == nil || !strings.Contains(rec.Error, "result hash mismatch") {
			t.Fatalf("drop=%v: want a run failed closed on its hash, got %+v", drop, rec)
		}
		if len(g.commits) != 1 {
			t.Fatalf("drop=%v: commits = %d, want the one record commit", drop, len(g.commits))
		}
		c := g.commits[0]
		assertOnlyRecordPaths(t, rec, c.paths)
		if drop {
			if !strings.Contains(c.event, "stage mutations:") {
				t.Fatalf("committed record lacks the staging failure: %s", c.event)
			}
			continue
		}
		if strings.Contains(c.source, "Injected") {
			t.Fatalf("the record was committed with the skill's source edit still in the tree: %q", c.source)
		}
		if _, err := os.Stat(filepath.Join(root, "memory", "proposals", rec.ID)); err != nil {
			t.Fatalf("setup: want the staged proposal on disk: %v", err)
		}
	}
}
