//go:build e2e

// Publish-path E2E (gaps 6 and 7). These drive the compiled binary + real git
// against a bare remote to exercise the two publish seams the in-process A11
// (same-workspace publish lock) leaves open:
//
//   - GAP 6: two SEPARATE checkouts of one remote both publish. The publish lock
//     is a per-workspace O_EXCL dir, so it does NOT serialize two checkouts. When
//     both publish the same base, the loser's push is rejected and its pull
//     --rebase conflicts on the shared rollups (cron-state, ranking, daily log)
//     that both runs rewrite. gitpub.PushResolving hands those to the statesync
//     resolver, which regenerates them from the merged event ledger and continues
//     the rebase, so the loser CONVERGES: both runs land on the remote, intact,
//     with no wedged tree and nothing left pending. (dualsched_test reproduces the
//     raw manual-git conflict; this asserts the production self-healing outcome.)
//   - GAP 7: a run that COMMITS but fails to PUSH (the crash-between-commit-and-push
//     state) leaves a durable local commit and a `pending` publish; a later
//     publish on the same checkout carries the stranded commit to the remote, so
//     nothing is lost.
//
// Deterministic and offline: fakeOMP is the model, git is real. GITHUB_ACTIONS=false
// forces the runner's inline push (on Actions it defers to the workflow's push step).
package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// runSkill runs `aeon run <skill>` in a checkout with the inline push forced
// on (GITHUB_ACTIONS=false), so a manual run publishes to the remote like the
// local scheduler does. Returns combined output + exit code.
func runSkill(t *testing.T, bin, fakebin, ws string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(bin, append([]string{"run"}, args...)...)
	cmd.Dir = ws
	cmd.Env = hermeticEnv(fakebin, t.TempDir())
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("exec aeon run: %v", err)
	}
	return string(out), code
}

// remoteTickRecords clones the bare remote fresh and returns the tick records that
// actually reached it (proving what was published, independent of any checkout's
// local state).
func remoteTickRecords(t *testing.T, tmp, bare, name string) []recMeta {
	t.Helper()
	c := clone(t, bare, filepath.Join(tmp, name))
	return tickRecords(t, c)
}

// TestPublishRaceCrossCheckout (gap 6): two checkouts of one remote both publish
// the same slot from the same base. A publishes first; B is behind, so its push is
// rejected and the pull --rebase conflicts on the shared rollups both runs rewrite.
// gitpub.PushResolving hands the conflict to the statesync resolver, which
// regenerates those rollups from the merged event ledger and continues the rebase,
// so B CONVERGES: both runs end up on the remote (fsck-intact), B's publish reads
// published, and its checkout is not left wedged mid-rebase. A11 (same-workspace
// lock) and dualsched_test (manual git) do not exercise this real gitpub.Push
// cross-checkout self-healing.
func TestPublishRaceCrossCheckout(t *testing.T) {
	root := repoRoot(t)
	tmp := t.TempDir()
	bin := buildBinary(t, root, tmp)
	fakebin := writeFakeOMP(t, tmp)
	bare := seedRemote(t, tmp)

	a := clone(t, bare, filepath.Join(tmp, "A"))
	b := clone(t, bare, filepath.Join(tmp, "B")) // cloned at seed, before A publishes

	// A publishes first: commit + push advances the remote.
	if out, code := runSkill(t, bin, fakebin, a, "tick"); code != 0 {
		t.Fatalf("A run tick exited %d\n%s", code, out)
	}
	aRecs := tickRecords(t, a)
	if len(aRecs) != 1 {
		t.Fatalf("A should have one tick run, got %d", len(aRecs))
	}

	// B runs while behind the remote. Its push is rejected and the pull --rebase
	// conflicts on the shared rollups (cron-state, ranking, daily log). The publish
	// path's ConflictResolver (internal/statesync) regenerates those from the merged
	// event ledger and continues the rebase, so B CONVERGES and publishes rather than
	// stalling pending. The run must still exit 0.
	bOut, bCode := runSkill(t, bin, fakebin, b, "tick")
	if bCode != 0 {
		t.Fatalf("B run tick exited %d; the resolver should let it converge\n%s", bCode, bOut)
	}

	// The rebase must NOT leave B wedged mid-rebase: the resolver stages the
	// regenerated rollups and continues, so the tree ends clean (else every later
	// run in this checkout would fail "rebase in progress").
	for _, d := range []string{"rebase-merge", "rebase-apply"} {
		if _, err := os.Stat(filepath.Join(b, ".git", d)); err == nil {
			t.Errorf("B left mid-rebase (.git/%s present) after publish; the resolver must continue or abort the rebase", d)
		}
	}

	// B's own run exists on disk with a distinct id.
	var bID string
	for _, r := range tickRecords(t, b) {
		if r.ID != aRecs[0].ID {
			bID = r.ID
		}
	}
	if bID == "" {
		t.Fatalf("B's run must exist locally, no distinct tick record found\n%s", bOut)
	}
	if _, err := os.Stat(filepath.Join(b, "memory", "events", bID+".json")); err != nil {
		t.Fatalf("B's run event must exist locally, missing: %v", err)
	}
	// B converged: the resolver regenerated the conflicted rollups and landed B's
	// commit, so its publish reads published, not a stalled pending.
	var bPublish string
	for _, r := range tickRecords(t, b) {
		if r.ID == bID {
			bPublish = r.Publish
		}
	}
	if bPublish != "published" {
		t.Errorf("B should converge and publish via the resolver, got publish=%q", bPublish)
	}

	// Both runs converged onto the remote - the loser is no longer dropped, and its
	// event file rode the resolved rebase up alongside the winner's.
	got := remoteTickRecords(t, tmp, bare, "verify")
	ids := map[string]bool{}
	for _, r := range got {
		ids[r.ID] = true
	}
	if len(got) != 2 || !ids[aRecs[0].ID] || !ids[bID] {
		t.Fatalf("both A and B runs should be on the remote after the self-healing race, got %d: %+v", len(got), got)
	}
	// Remote integrity holds despite the race.
	if out, err := gitTry(bare, "fsck"); err != nil {
		t.Errorf("bare remote fsck failed after the publish race: %v\n%s", err, out)
	}
	t.Logf("[gap6] cross-checkout publish race via real gitpub.Push + statesync resolver: A and B converged (both on remote: %s, %s), no wedged tree, remote intact", aRecs[0].ID, bID)
}

// TestPartialPublishRecovery (gap 7): a run commits but its push fails (the
// crash-between-commit-and-push state), leaving a durable local commit and a
// `pending` publish. A later publish on the same checkout carries the stranded
// commit to the remote, so the interrupted run is not lost.
func TestPartialPublishRecovery(t *testing.T) {
	root := repoRoot(t)
	tmp := t.TempDir()
	bin := buildBinary(t, root, tmp)
	fakebin := writeFakeOMP(t, tmp)
	bare := seedRemote(t, tmp)
	a := clone(t, bare, filepath.Join(tmp, "A"))

	// Run 1 publishes normally.
	if out, code := runSkill(t, bin, fakebin, a, "tick"); code != 0 {
		t.Fatalf("run 1 exited %d\n%s", code, out)
	}
	run1 := tickRecords(t, a)
	if len(run1) != 1 {
		t.Fatalf("run 1 should produce one tick record, got %d", len(run1))
	}

	// Break the remote so the next publish COMMITS locally but cannot PUSH - the
	// partial-publish / crash-mid-publish state.
	dead := filepath.Join(tmp, "nonexistent.git")
	gitRun(t, a, "remote", "set-url", "origin", dead)

	if out, code := runSkill(t, bin, fakebin, a, "tick"); code != 0 {
		// A failed push is `pending`, not a run failure; the run itself still succeeds.
		t.Fatalf("run 2 (push should fail but run succeed) exited %d\n%s", code, out)
	}
	// The stranded run committed locally but is NOT on the remote yet.
	var run2 recMeta
	for _, r := range tickRecords(t, a) {
		if r.ID != run1[0].ID {
			run2 = r
		}
	}
	if run2.ID == "" {
		t.Fatal("run 2 produced no new tick record")
	}
	if run2.Publish != "pending" {
		t.Fatalf("run 2 publish = %q, want %q (committed but push failed)", run2.Publish, "pending")
	}
	if onRemote := remoteTickRecords(t, tmp, bare, "mid"); len(onRemote) != 1 {
		t.Fatalf("the stranded run must NOT be on the remote yet, remote has %d: %+v", len(onRemote), onRemote)
	}

	// Restore the remote and publish again: git push carries the stranded run 2
	// commit alongside run 3, so nothing is lost.
	gitRun(t, a, "remote", "set-url", "origin", bare)
	if out, code := runSkill(t, bin, fakebin, a, "tick"); code != 0 {
		t.Fatalf("run 3 exited %d\n%s", code, out)
	}

	got := remoteTickRecords(t, tmp, bare, "final")
	ids := map[string]bool{}
	for _, r := range got {
		ids[r.ID] = true
	}
	if len(got) != 3 || !ids[run1[0].ID] || !ids[run2.ID] {
		t.Fatalf("after recovery the remote must carry all 3 runs incl. the stranded run 2 (%s), got %d: %+v",
			run2.ID, len(got), got)
	}
	if out, err := gitTry(bare, "fsck"); err != nil {
		t.Errorf("bare remote fsck failed after recovery: %v\n%s", err, out)
	}
	t.Logf("[gap7] partial-publish recovery: run 2 committed but its push failed (pending, off the remote); a later publish carried the stranded commit - all 3 runs durable")
}
