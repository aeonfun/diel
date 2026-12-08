package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/due"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// failPushGit commits successfully but every push fails, so the only thing that
// decides the ledger publish state is whether aeon pushes inline.
type failPushGit struct{}

func (failPushGit) Commit(string, []string, string) (bool, error) { return true, nil }
func (failPushGit) Push(string) error                             { return fmt.Errorf("boom push") }

func runHeartbeatPublish(t *testing.T) *ledger.Record {
	t.Helper()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoScore: true, NoNotify: true}, Deps{
		OMP:    &fakeOMP{text: "HEARTBEAT_OK"},
		Git:    failPushGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// Off Actions (laptop daemon / local run) aeon owns the push, so a failed
// push must surface as pending.
func TestPublishPendingOnInlinePushFailure(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	rec := runHeartbeatPublish(t)
	if rec.Publish != ledger.PublishPending {
		t.Fatalf("publish = %q, want pending (inline push failed off-Actions)", rec.Publish)
	}
}

// On Actions each run pushes as it finishes, so a later skill that runs the
// job past its timeout cannot take it down too. A run is published only once
// its commit is on origin: a failed push leaves it pending, as off Actions.
func TestPublishPendingOnActionsUntilPushed(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	rec := runHeartbeatPublish(t)
	if rec.Publish != ledger.PublishPending {
		t.Fatalf("publish = %q, want pending (the push failed)", rec.Publish)
	}
	if !strings.Contains(rec.Error, "push: boom push") {
		t.Fatalf("the failed push must be on the record, error = %q", rec.Error)
	}
}

// pushCountGit commits and pushes, counting the pushes.
type pushCountGit struct{ pushes int }

func (g *pushCountGit) Commit(string, []string, string) (bool, error) { return true, nil }
func (g *pushCountGit) Push(string) error                             { g.pushes++; return nil }

func TestPublishPushesInlineOnActions(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	g := &pushCountGit{}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoScore: true, NoNotify: true}, Deps{
		OMP: &fakeOMP{text: "HEARTBEAT_OK"}, Git: g, Notify: skipNotify{},
		Now: func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Publish != ledger.PublishPublished || g.pushes == 0 {
		t.Fatalf("publish = %q after %d push(es), want published after an inline push", rec.Publish, g.pushes)
	}
}

// capturingGit records the on-disk publish state of the run's event file at the
// instant Commit is called - the exact snapshot a real `git commit` captures.
// It catches a run that upgrades publish AFTER committing the event file, which
// makes the committed copy (the only record on an ephemeral Actions runner) lie.
type capturingGit struct{ atCommit string }

func (g *capturingGit) Commit(dir string, paths []string, _ string) (bool, error) {
	for _, p := range paths {
		if !strings.Contains(p, filepath.Join("memory", "events")) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, p))
		if err != nil {
			continue
		}
		var r ledger.Record
		if json.Unmarshal(b, &r) == nil && r.Publish != "" {
			g.atCommit = r.Publish
		}
	}
	return true, nil
}
func (g *capturingGit) Push(string) error { return nil }

// The committed event file - not just the in-memory record - must show published
// on a successful Actions run. Guards the false-pending regression where publish
// was upgraded only after the event file had already been committed.
func TestCommittedEventPublishedOnActions(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	g := &capturingGit{}
	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoScore: true, NoNotify: true}, Deps{
		OMP:    &fakeOMP{text: "HEARTBEAT_OK"},
		Git:    g,
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	}); err != nil {
		t.Fatal(err)
	}
	if g.atCommit != ledger.PublishPublished {
		t.Fatalf("committed event publish = %q, want published (the committed snapshot must not lag the record)", g.atCommit)
	}
}

// pathCaptureGit records every path list passed to Commit so a test can assert
// which files the publish step actually stages.
type pathCaptureGit struct{ paths []string }

func (g *pathCaptureGit) Commit(_ string, paths []string, _ string) (bool, error) {
	g.paths = append(g.paths, paths...)
	return true, nil
}
func (g *pathCaptureGit) Push(string) error { return nil }

// A per-skill write grant must extend the COMMIT staging set, not just the scope
// allow-list. Regression for the bug where a skill granted write to another
// skill's memory (e.g. a shared disclosure dir or ledger file) had its new files
// kept by scope/revert but silently dropped at commit - the grant path was never
// git-added, so the file lingered untracked and never published.
func TestGrantedWritePathsAreStaged(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	// Grant heartbeat write access to another skill's shared state (a dir and a
	// file), mirroring vuln-scanner's aeon.toml grant.
	sc := cfg.Skills["heartbeat"]
	sc.Permissions.Write = []string{"memory/pending-disclosures", "memory/vuln-scanned.json"}
	cfg.Skills["heartbeat"] = sc

	granted := filepath.Join(root, "memory", "pending-disclosures", "awslabs-mcp.md")
	g := &pathCaptureGit{}
	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoScore: true, NoNotify: true}, Deps{
		OMP:    &fakeOMP{text: "HEARTBEAT_OK", writeOK: granted},
		Git:    g,
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	}); err != nil {
		t.Fatal(err)
	}

	// The file the skill wrote under the granted dir must survive scope revert...
	if _, err := os.Stat(granted); err != nil {
		t.Fatalf("granted file was reverted, want kept: %v", err)
	}
	// ...and both grant paths must be in the staged set, or the file never commits.
	staged := strings.Join(g.paths, "\n")
	for _, want := range []string{filepath.Join("memory", "pending-disclosures"), filepath.Join("memory", "vuln-scanned.json")} {
		found := false
		for _, p := range g.paths {
			if p == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("grant path %q not staged for commit; staged:\n%s", want, staged)
		}
	}
}

// A shared-memory skill's candidate row must be staged, not just kept. Scope
// grants memory/candidates (scope.go: shared-memory), so the file survives
// revert - but if the publish set omits it the row is never committed and an
// ephemeral Actions runner discards it, so `aeon rank` sees a queue that no
// scheduled run can ever fill. Same class as the granted-write bug above.
func TestCandidateQueueIsStaged(t *testing.T) {
	assertSharedMemoryWriteStaged(t,
		filepath.Join("memory", "candidates", "sc-audit-example.json"),
		filepath.Join("memory", "candidates"))
}

// assertSharedMemoryWriteStaged runs a shared-memory skill that writes rel
// (relative to the instance root) and fails unless the file survives revert
// and want is in the committed path set.
func assertSharedMemoryWriteStaged(t *testing.T, rel, want string) {
	t.Helper()
	t.Setenv("GITHUB_ACTIONS", "true")
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	sc := cfg.Skills["heartbeat"]
	sc.WriteScope = "shared-memory"
	cfg.Skills["heartbeat"] = sc

	path := filepath.Join(root, rel)
	g := &pathCaptureGit{}
	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoScore: true, NoNotify: true}, Deps{
		OMP:    &fakeOMP{text: "HEARTBEAT_OK", writeOK: path},
		Git:    g,
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 9, 30, 6, 0, 0, 0, time.UTC) },
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("%s was reverted, want kept: %v", rel, err)
	}
	for _, p := range g.paths {
		if p == want {
			return
		}
	}
	t.Fatalf("%s was not staged, so the write never commits; staged: %v", want, g.paths)
}

// run-event writes the event's dedupe record before the triggered skills run,
// and nothing else commits it, so on Actions it was lost with the runner and the
// same subject re-ran on the next event (#397). The run that follows stages it.
func TestEventDedupeRecordIsStaged(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 2, 6, 0, 0, 0, time.UTC)
	if _, err := due.NewDedupeStore(root).Seen("issue-acme-demo-42", "acme/demo#42", now, 0); err != nil {
		t.Fatal(err)
	}
	g := &pathCaptureGit{}
	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoScore: true, NoNotify: true}, Deps{
		OMP:    &fakeOMP{text: "HEARTBEAT_OK"},
		Git:    g,
		Notify: skipNotify{},
		Now:    func() time.Time { return now },
	}); err != nil {
		t.Fatal(err)
	}
	for _, p := range g.paths {
		if p == filepath.Join("memory", "dedupe") {
			return
		}
	}
	t.Fatalf("memory/dedupe was not staged; staged: %v", g.paths)
}
