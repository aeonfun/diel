package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
)

// TestEventFileCleanAfterPublish pins issue #230: off-Actions, the mid-run
// commit necessarily captures memory/events/<id>.json before this run's own
// final publish state is known (a push can still fail afterward), so
// store.Save's later rewrite of the same file used to leave the real working
// tree dirty relative to HEAD - which fails gitpub.Git's own refuseDirty check
// the moment anything in the same run (a self-evolution proposal) or a later
// run needs a clean tree. Uses the real gitpub.Git against a real git repo,
// not a fake - the bug only exists in real git plumbing.
func TestEventFileCleanAfterPublish(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, ".gitignore"), ".aeon/\n")
	runGit(t, root, "init", "-q")
	runGit(t, root, "config", "user.email", "test@example.com")
	runGit(t, root, "config", "user.name", "test")
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-q", "-m", "init")

	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoScore: true, NoNotify: true}, Deps{
		OMP:    &fakeOMP{text: "HEARTBEAT_OK"},
		Git:    gitpub.Git{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Publish != "published" {
		t.Fatalf("publish = %q, want published (no origin configured, so no push to fail)", rec.Publish)
	}

	status := runGit(t, root, "status", "--porcelain")
	if strings.TrimSpace(status) != "" {
		t.Fatalf("working tree dirty after a published run (issue #230):\n%s", status)
	}
}

// TestEventFileCleanAcrossMutationRuns extends #230 past the no-mutation proxy
// in TestEventFileCleanAfterPublish to the actual self-evolution path: a skill
// whose in-scope write to skills/ the runner treats as a mutation, so the run
// collects it, writes the memory/proposals/<id>/ bookkeeping, and takes the
// SECOND store.Save + syncEventCommit pass (runner.go ~906/912) after
// proposeMutations - the exact off-Actions window where the committed event
// file drifts a second time. It then runs the gitpub.Git.Propose precondition
// (refuseDirty) against the tree the first run left, and a full second mutation
// run, asserting neither the event file nor the proposal bookkeeping left any
// leftover dirt that would fail the next self-evolution's clean-tree check.
//
// What it does NOT cover: opening a real PR. Proposals are held with
// allow_prs=false (the default), so proposeMutations exercises collect ->
// saveProposalFiles -> restore -> second save/reconcile but returns before the
// gate and git worktree a real PR needs. That keeps this a hermetic unit test on
// the same real-git fakes TestEventFileCleanAfterPublish uses, while still
// driving the mutation bookkeeping and the second reconcile the proxy skips.
func TestEventFileCleanAcrossMutationRuns(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	root := t.TempDir()
	// A mutation-scoped skill (write_scope "skills"), unlike the own-memory
	// heartbeat in the proxy test: its write under skills/ is a self-evolution
	// proposal the runner collects rather than plain own-memory output.
	mustWrite(t, filepath.Join(root, "aeon.toml"), `version = 1
[omp]
binary = "omp"
[skills.evolve]
enabled = true
write_scope = "skills"
model = "small"
`)
	mustWrite(t, filepath.Join(root, "skills", "evolve", "skill.toml"), `name = "evolve"
entrypoint = "SKILL.md"
write_scope = "skills"
model = "small"
tools = ["read", "write"]
`)
	mustWrite(t, filepath.Join(root, "skills", "evolve", "SKILL.md"), "# evolve\nPropose a skills/ change.\n")
	mustWrite(t, filepath.Join(root, "AGENTS.md"), "Aeon Next\n")
	mustWrite(t, filepath.Join(root, "STRATEGY.md"), "defaults\n")
	mustWrite(t, filepath.Join(root, "memory", "MEMORY.md"), "index\n")
	mustWrite(t, filepath.Join(root, ".gitignore"), ".aeon/\n")
	runGit(t, root, "init", "-q")
	runGit(t, root, "config", "user.email", "test@example.com")
	runGit(t, root, "config", "user.name", "test")
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-q", "-m", "init")

	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) }

	// run drives one mutation tick: the fake writes an in-scope skills/ change
	// that the proposal filter picks up (scope.IsMutation) and proposeMutations holds
	// (allow_prs=false), then asserts the run published and left a clean tree.
	run := func(label string) string {
		rec, err := Run(context.Background(), cfg, Options{Skill: "evolve", NoScore: true, NoNotify: true}, Deps{
			OMP:    &fakeOMP{writeOK: filepath.Join(root, "skills", "evolve", "notes.md"), text: "EVOLVE_OK"},
			Git:    gitpub.Git{},
			Notify: skipNotify{},
			Now:    now,
		})
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if rec.Publish != "published" {
			t.Fatalf("%s: publish = %q, want published (no origin configured, so no push to fail)", label, rec.Publish)
		}
		if status := strings.TrimSpace(runGit(t, root, "status", "--porcelain")); status != "" {
			t.Fatalf("%s left the working tree dirty (issue #230, mutation path):\n%s", label, status)
		}
		return rec.ID
	}

	id1 := run("run 1")
	// The mutation must have been detected and its bookkeeping committed, else the
	// run collapsed to the no-mutation proxy and would prove nothing new here.
	if tracked := runGit(t, root, "ls-files", "memory/proposals/"+id1); !strings.Contains(tracked, id1) {
		t.Fatalf("run 1 did not commit proposal bookkeeping for %s; ls-files gave %q", id1, tracked)
	}

	// The precondition every self-evolution starts from: gitpub.Git.Propose runs
	// refuseDirty before it opens a branch, so the exact regression #230 fixed is a
	// second run's Propose aborting on the first run's leftover event-file or
	// proposal drift. Exercise refuseDirty directly against the tree run 1 left; an
	// empty allow-list means any residual dirt fails it.
	if _, perr := (gitpub.Git{}).Propose(root, gitpub.Proposal{Branch: "probe-refuse-dirty"}); perr != nil {
		t.Fatalf("Propose precondition (refuseDirty) failed on the tree run 1 left: %v", perr)
	}

	// And a full second mutation run against that same tree still publishes and
	// stays clean, confirming run 1 handed off a tree the next self-evolution can
	// build on.
	run("run 2")
}

// initBare makes the bare repo at path that a test pushes to; extra are more
// `git init` flags, such as "-b", "main". Every push into it runs
// receive-pack there, which drops the pusher's -c settings and can start a
// detached auto gc or maintenance that is still writing objects/ when
// t.TempDir cleanup runs ("origin.git/objects: directory not empty"). The
// engine's pushes carry only -c settings, so the switches go into the bare
// repo's own config: no push into it starts background work, whatever global
// git config the test process has.
func initBare(t *testing.T, path string, extra ...string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, path, append([]string{"init", "-q", "--bare"}, extra...)...)
	for _, kv := range [][2]string{{"gc.auto", "0"}, {"gc.autoDetach", "false"}, {"maintenance.auto", "false"}, {"maintenance.autoDetach", "false"}, {"receive.autogc", "false"}} {
		runGit(t, path, "config", kv[0], kv[1])
	}
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	// A push or commit may start `git maintenance run --auto --detach`, which
	// can still be writing objects/ when t.TempDir cleanup runs: "directory
	// not empty". The engine turns it off the same way (gitsafe.Args); so do
	// the tests' own calls. The bare remote's side is initBare's repo config
	// (and TestMain's global git config).
	args = append([]string{"-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "receive.autogc=false"}, args...)
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}
