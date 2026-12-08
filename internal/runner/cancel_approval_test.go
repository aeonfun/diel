package runner

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// finishedOMP reports when the wrapped skill run has returned, so a test can
// cancel the run's context in the window after the model finished.
type finishedOMP struct {
	inner    registeringOMP
	finished bool
}

func (*finishedOMP) Fake() {}

func (o *finishedOMP) Run(ctx context.Context, req omp.Request) (omp.Result, error) {
	res, err := o.inner.Run(ctx, req)
	o.finished = true
	return res, err
}

// A skill's registered pull request is held for approval, but its decision
// card must not go out for a run cancelled after the model finished: the
// run's commit is only local then, and a tap on the card would resolve a run
// whose state is not on origin. The card is queued for the next tick's drain,
// which sends it once the state has landed.
func TestCancelledRunQueuesRegisteredPRApprovalCard(t *testing.T) {
	const url = "https://github.com/example-org/example-repo/pull/96"
	t.Setenv("GITHUB_ACTIONS", "true")
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "builder", "skill.toml"),
		"name = \"builder\"\nruntime = \"any\"\nwrite_scope = \"own-memory\"\ncapabilities = [\"repository_write\"]\n")
	mustWrite(t, filepath.Join(root, "skills", "builder", "SKILL.md"), "# builder\nOpen a pull request.\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["builder"] = config.SkillConfig{Enabled: true, Runtime: "any", WriteScope: "own-memory"}
	cfg.Channels.Telegram.Enabled = true
	cfg.Grants = map[string]config.Grant{
		"repo-write": {Capabilities: []string{"repository_write"}, Targets: []string{"example-org/example-repo"}},
		"notify":     {Capabilities: []string{"sends_notifications"}},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o := &finishedOMP{inner: registeringOMP{workspace: root, skill: "builder", body: validBody(url)}}
	notify := &recordingNotify{}
	g := &commitPushGit{}
	now := time.Date(2026, 10, 9, 20, 1, 0, 0, time.UTC)
	rec, _ := Run(ctx, cfg, Options{Skill: "builder"}, Deps{
		OMP: o, Git: g, Notify: notify,
		Now: func() time.Time {
			if pc, _, _, ok := runtime.Caller(1); ok && o.finished && strings.HasSuffix(runtime.FuncForPC(pc).Name(), ".runOnce") {
				cancel()
			}
			return now
		},
	})
	if rec == nil {
		t.Fatal("no record")
	}
	if strings.Contains(rec.Error, "interrupted") {
		t.Fatalf("cancel landed before omp returned; the test no longer covers the post-run window: %q", rec.Error)
	}
	if rec.Approval == nil || rec.Approval.State != ledger.ApprovalPending {
		t.Fatalf("approval = %+v, want pending", rec.Approval)
	}
	if g.pushes != 0 || rec.Publish != ledger.PublishPending {
		t.Fatalf("pushes = %d, publish = %q; want no push and pending", g.pushes, rec.Publish)
	}
	if cards := approvalCards(notify); len(cards) != 0 {
		t.Fatalf("a cancelled run sent its approval card before its state was pushed: %+v", cards)
	}
	items, err := channels.ListOutbox(root)
	if err != nil {
		t.Fatal(err)
	}
	var queued bool
	for _, it := range items {
		if it.RunID == rec.ID+approvalCardSuffix && it.Approval != nil {
			queued = true
		}
	}
	if !queued {
		t.Fatalf("outbox = %+v, want the approval card queued", items)
	}

	if !committedPath(g, "memory/outbox/"+rec.ID+approvalCardSuffix+".json") {
		t.Fatalf("the queued card is not in a local commit, so the bundle step would lose it: %v", g.commits)
	}
	store := ledger.New(root)
	if n, err := DrainOutbox(context.Background(), cfg, store, Deps{Notify: notify}); err != nil || n != 2 {
		t.Fatalf("drain = %d, %v; want the result card and the approval card sent", n, err)
	}
	cards := approvalCards(notify)
	if len(cards) != 1 || cards[0].Approval.RunID != rec.ID || cards[0].Approval.PRURL != url {
		t.Fatalf("cards after drain = %+v", cards)
	}
}

func committedPath(g *commitPushGit, rel string) bool {
	for _, paths := range g.commits {
		for _, p := range paths {
			if filepath.ToSlash(p) == rel {
				return true
			}
		}
	}
	return false
}

// A stopped run that fails closed (here: required tool work unmet) still adopts
// the pull request its skill opened and queues the card for it. The fail-closed
// record commit must carry that card, or on Actions it dies with the runner and
// the pull request is left with no card for the operator to act on.
func TestCancelledFailClosedRunCommitsItsQueuedApprovalCard(t *testing.T) {
	const url = "https://github.com/example-org/example-repo/pull/96"
	t.Setenv("GITHUB_ACTIONS", "true")
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "builder", "skill.toml"),
		"name = \"builder\"\nruntime = \"any\"\nwrite_scope = \"own-memory\"\ncapabilities = [\"repository_write\"]\ntools = [\"bash\", \"task\"]\nrequired_tool_work = { task = 2 }\n")
	mustWrite(t, filepath.Join(root, "skills", "builder", "SKILL.md"), "# builder\nOpen a pull request.\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["builder"] = config.SkillConfig{Enabled: true, Runtime: "any", WriteScope: "own-memory"}
	cfg.Channels.Telegram.Enabled = true
	cfg.Grants = map[string]config.Grant{
		"repo-write": {Capabilities: []string{"repository_write"}, Targets: []string{"example-org/example-repo"}},
		"notify":     {Capabilities: []string{"sends_notifications"}},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o := &finishedOMP{inner: registeringOMP{workspace: root, skill: "builder", body: validBody(url)}}
	notify := &recordingNotify{}
	g := &commitPushGit{}
	now := time.Date(2026, 10, 9, 20, 1, 0, 0, time.UTC)
	rec, _ := Run(ctx, cfg, Options{Skill: "builder", NoScore: true}, Deps{
		OMP: o, Git: g, Notify: notify,
		Now: func() time.Time {
			if pc, _, _, ok := runtime.Caller(1); ok && o.finished && strings.HasSuffix(runtime.FuncForPC(pc).Name(), ".runOnce") {
				cancel()
			}
			return now
		},
	})
	if rec == nil {
		t.Fatal("no record")
	}
	if strings.Contains(rec.Error, "interrupted") {
		t.Fatalf("cancel landed before omp returned; the test no longer covers the post-run window: %q", rec.Error)
	}
	if rec.Publish != ledger.PublishSkipped || rec.Approval == nil || rec.Approval.State != ledger.ApprovalPending {
		t.Fatalf("setup: want a fail-closed run holding its pull request, got publish=%q approval=%+v err=%q", rec.Publish, rec.Approval, rec.Error)
	}
	if cards := approvalCards(notify); len(cards) != 0 {
		t.Fatalf("a cancelled run sent its approval card before its state was pushed: %+v", cards)
	}
	if g.pushes != 0 {
		t.Fatalf("pushes = %d, want none from a stopped run", g.pushes)
	}
	if !committedPath(g, "memory/outbox/"+rec.ID+approvalCardSuffix+".json") {
		t.Fatalf("the queued card is not in the fail-closed record commit, so the bundle step would lose it: %v", g.commits)
	}
}
