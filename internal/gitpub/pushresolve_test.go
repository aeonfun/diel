package gitpub_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/providerpause"
	"github.com/aeonfun/aeon-next/internal/statesync"
)

// TestPushResolvingConvergesDivergedRollup drives the real bidirectional-sync
// conflict: a "remote" run and a "local" run advance from the same base, both
// rewriting the derived cron-state rollup. A plain push would fail non-fast-
// forward; PushResolving with statesync.Resolve regenerates cron-state from the
// merged event ledger, continues the rebase, and pushes - so the two converge
// with every run's event file present and no wedged rebase left behind.
func TestPushResolvingConvergesDivergedRollup(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	local := filepath.Join(root, "local")
	other := filepath.Join(root, "other")

	gitInitBare(t, remote)
	gitClone(t, remote, local)
	gitConfig(t, local)

	// base commit: one run + its cron rollup, pushed to the remote.
	saveRun(t, local, "run_base", "base")
	rebuildAndCommit(t, local, "base")
	gitPush(t, local)

	// "remote side" (another checkout) runs a different skill and publishes.
	gitClone(t, remote, other)
	gitConfig(t, other)
	saveRun(t, other, "run_other", "other")
	rebuildAndCommit(t, other, "other run")
	gitPush(t, other)

	// "local side" runs its own skill from the SAME base, diverging - not pushed.
	saveRun(t, local, "run_local", "local")
	rebuildAndCommit(t, local, "local run")

	// A plain push here would be rejected non-fast-forward; the resolver converges.
	if err := (gitpub.Git{}).PushResolving(local, statesync.Resolve); err != nil {
		t.Fatalf("PushResolving did not converge: %v", err)
	}

	// No wedged rebase left behind.
	for _, d := range []string{"rebase-merge", "rebase-apply"} {
		if _, err := os.Stat(filepath.Join(local, ".git", d)); err == nil {
			t.Fatalf("left a rebase in progress: %s", d)
		}
	}
	// Every run's event file survived the merge.
	for _, id := range []string{"run_base", "run_other", "run_local"} {
		if _, err := os.Stat(filepath.Join(local, "memory", "events", id+".json")); err != nil {
			t.Fatalf("event %s missing after converge: %v", id, err)
		}
	}
	// cron-state was rebuilt from the union of all three events.
	cron, err := ledger.New(local).LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	for _, skill := range []string{"base", "other", "local"} {
		if _, ok := cron[skill]; !ok {
			t.Fatalf("cron-state missing %q after rebuild: %+v", skill, cron)
		}
	}
	// Local and remote converged to the same tip.
	if localHead(t, local) != remoteHead(t, local) {
		t.Fatal("local and remote did not converge to the same HEAD")
	}
}

// TestPushResolvingStagesOnlyTrackedFiles: resolving the conflict must not
// sweep an untracked file into the replayed commit. A skill can leave one
// anywhere in the checkout (outside every path a run publishes), and a
// `git add -A` here would push it with the engine's own state.
func TestPushResolvingStagesOnlyTrackedFiles(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	local := filepath.Join(root, "local")
	other := filepath.Join(root, "other")

	gitInitBare(t, remote)
	gitClone(t, remote, local)
	gitConfig(t, local)
	saveRun(t, local, "run_base", "base")
	rebuildAndCommit(t, local, "base")
	gitPush(t, local)

	gitClone(t, remote, other)
	gitConfig(t, other)
	saveRun(t, other, "run_other", "other")
	rebuildAndCommit(t, other, "other run")
	gitPush(t, other)

	saveRun(t, local, "run_local", "local")
	rebuildAndCommit(t, local, "local run")
	planted := filepath.Join(local, "planted.txt")
	if err := os.WriteFile(planted, []byte("left by a skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := (gitpub.Git{}).PushResolving(local, statesync.Resolve); err != nil {
		t.Fatalf("PushResolving did not converge: %v", err)
	}
	if tree := gitOut(t, local, "ls-tree", "-r", "--name-only", "origin/main"); strings.Contains(tree, "planted.txt") {
		t.Fatalf("an untracked file was pushed with the resolved commit:\n%s", tree)
	}
	if _, err := os.Stat(planted); err != nil {
		t.Fatalf("the untracked file should be left alone in the checkout: %v", err)
	}
}

// TestPushResolvingMergesProviderPause drives the two-writer case for the
// provider pause record: a local daemon and an Actions run each pause a
// different provider from the same base. Both rewrite memory/provider-pause.json,
// so the rebase conflicts; PushResolving with statesync.Resolve merges the two
// records and pushes instead of aborting, and neither pause is lost.
func TestPushResolvingMergesProviderPause(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	local := filepath.Join(root, "local")
	other := filepath.Join(root, "other")
	now := time.Now().UTC()

	gitInitBare(t, remote)
	gitClone(t, remote, local)
	gitConfig(t, local)
	setPauseAndCommit(t, local, "base", now, "base")
	gitPush(t, local)

	gitClone(t, remote, other)
	gitConfig(t, other)
	setPauseAndCommit(t, other, "openai-codex", now, "other pause")
	gitPush(t, other)

	setPauseAndCommit(t, local, "xai-oauth", now, "local pause")

	if err := (gitpub.Git{}).PushResolving(local, statesync.Resolve); err != nil {
		t.Fatalf("PushResolving did not converge: %v", err)
	}
	for _, d := range []string{"rebase-merge", "rebase-apply"} {
		if _, err := os.Stat(filepath.Join(local, ".git", d)); err == nil {
			t.Fatalf("left a rebase in progress: %s", d)
		}
	}
	got := providerpause.Active(local, now)
	for _, p := range []string{"base", "openai-codex", "xai-oauth"} {
		if _, ok := got[p]; !ok {
			t.Fatalf("pause for %s lost in the merge: %v", p, got)
		}
	}
	if localHead(t, local) != remoteHead(t, local) {
		t.Fatal("local and remote did not converge to the same HEAD")
	}
}

// TestPushResolvingMergesGrantUsage drives the two-writer case for the grant
// daily counters: a local daemon and an Actions run each use the notify grant
// from the same base. Both rewrite memory/grant-usage.json, so the rebase
// conflicts; PushResolving with statesync.Resolve adds both sides' increments
// and pushes instead of aborting, so the daily cap still sees every action.
func TestPushResolvingMergesGrantUsage(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	local := filepath.Join(root, "local")
	other := filepath.Join(root, "other")
	now := time.Now().UTC()

	gitInitBare(t, remote)
	gitClone(t, remote, local)
	gitConfig(t, local)
	useGrantAndCommit(t, local, "notify", 1, now, "base")
	gitPush(t, local)

	gitClone(t, remote, other)
	gitConfig(t, other)
	useGrantAndCommit(t, other, "notify", 2, now, "other run")
	useGrantAndCommit(t, other, "github", 1, now, "other github")
	gitPush(t, other)

	useGrantAndCommit(t, local, "notify", 1, now, "local run")

	// The two sides really conflict on the counters: a plain rebase stops on it.
	gitRun(t, local, "fetch", "-q", "origin")
	probe := exec.Command("git", "rebase", "origin/main")
	probe.Dir = local
	if probe.Run() == nil {
		t.Fatal("setup: the rebase did not conflict")
	}
	gitRun(t, local, "rebase", "--abort")

	if err := (gitpub.Git{}).PushResolving(local, statesync.Resolve); err != nil {
		t.Fatalf("PushResolving did not converge: %v", err)
	}
	for _, d := range []string{"rebase-merge", "rebase-apply"} {
		if _, err := os.Stat(filepath.Join(local, ".git", d)); err == nil {
			t.Fatalf("left a rebase in progress: %s", d)
		}
	}
	// base 1 + other's 2 + local's 1.
	if got := config.DailyUsed(local, "notify", now); got != 4 {
		t.Fatalf("notify used = %d after converge, want 4", got)
	}
	if got := config.DailyUsed(local, "github", now); got != 1 {
		t.Fatalf("github used = %d after converge, want 1", got)
	}
	if localHead(t, local) != remoteHead(t, local) {
		t.Fatal("local and remote did not converge to the same HEAD")
	}
}

func useGrantAndCommit(t *testing.T, ws, grant string, n int, now time.Time, msg string) {
	t.Helper()
	for i := 0; i < n; i++ {
		if err := config.IncrDaily(ws, grant, now); err != nil {
			t.Fatal(err)
		}
	}
	gitRun(t, ws, "add", "-A")
	gitRun(t, ws, "commit", "-m", msg)
}

func setPauseAndCommit(t *testing.T, ws, provider string, now time.Time, msg string) {
	t.Helper()
	if err := providerpause.Set(ws, provider, providerpause.RateLimited, now.Add(time.Hour), now); err != nil {
		t.Fatal(err)
	}
	gitRun(t, ws, "add", "-A")
	gitRun(t, ws, "commit", "-m", msg)
}

func saveRun(t *testing.T, ws, id, skill string) {
	t.Helper()
	yes := true
	now := time.Now().UTC()
	r := &ledger.Record{ID: id, Skill: skill, Status: ledger.StatusCompleted, SkillSuccess: &yes, CreatedAt: now, CompletedAt: &now}
	if err := ledger.New(ws).Save(r); err != nil {
		t.Fatal(err)
	}
}

func rebuildAndCommit(t *testing.T, ws, msg string) {
	t.Helper()
	if err := ledger.New(ws).RebuildCron(); err != nil {
		t.Fatal(err)
	}
	gitRun(t, ws, "add", "-A")
	gitRun(t, ws, "commit", "-m", msg)
}

func gitInitBare(t *testing.T, dir string) {
	t.Helper()
	gitRun(t, "", "init", "--bare", "-b", "main", dir)
}
func gitClone(t *testing.T, src, dst string) {
	t.Helper()
	gitRun(t, "", "clone", "-q", src, dst)
}
func gitConfig(t *testing.T, ws string) {
	t.Helper()
	gitRun(t, ws, "config", "user.name", "aeon")
	gitRun(t, ws, "config", "user.email", "aeon@users.noreply.github.com")
}
func gitPush(t *testing.T, ws string) {
	t.Helper()
	gitRun(t, ws, "push", "-q", "-u", "origin", "main")
}

func localHead(t *testing.T, ws string) string { t.Helper(); return gitOut(t, ws, "rev-parse", "HEAD") }
func remoteHead(t *testing.T, ws string) string {
	t.Helper()
	return gitOut(t, ws, "rev-parse", "origin/main")
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}
