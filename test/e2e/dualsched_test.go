//go:build e2e

// Dual-scheduler coordination tests (gap 4). Aeon Next runs two independent
// schedulers against ONE repo: the local LaunchAgent (`run-due` every 300s in
// .aeon/checkout) and GitHub Actions (`run-due` every */15 on its own runner
// checkout). They coordinate only through git - there is no cross-machine lock
// (AcquireRunLock is a per-workspace O_EXCL dir lock). These tests reproduce two
// checkouts of one bare remote and prove:
//
//   - the git-mediated idempotency guard: when checkout B pulls A's published slot
//     before it runs, B sees the slot already done and does NOT double-run it; and
//   - the race window: when both run the slot before either publishes (neither sees
//     the other), BOTH run it - a double-run the per-checkout guard cannot prevent -
//     and the shared memory/cron-state.json is the merge hazard, while per-run
//     ledger event files merge cleanly.
//
// Deterministic and offline: fakeOMP is the model, git is real, and a daily
// schedule + a wide catch-up window pin one stable slot for both checkouts.
package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// dualWorkspaceFiles is a minimal, self-contained workspace with exactly one
// scheduled skill ("tick"), so due-ness is isolated from the scaffold's stock
// skills. The daily schedule + 48h catch-up make the top-of-day slot due on the
// first run-due and keep that slot identical for two checkouts running the same
// day (no minute/hour boundary flake).
var dualWorkspaceFiles = map[string]string{
	"aeon.toml": `version = 1
[omp]
binary = "omp"
[scheduler]
catch_up_hours = 48
[models]
top = "anthropic/claude-opus-5-5"
standard = "anthropic/claude-sonnet-5-5"
small = "anthropic/claude-haiku-4-5"
scorer = "anthropic/claude-haiku-4-5"
[skills.tick]
enabled = true
schedule = "0 0 * * *"
write_scope = "own-memory"
model = "small"
`,
	".gitignore":             ".aeon/\n",
	"AGENTS.md":              "Aeon Next control plane.\n",
	"STRATEGY.md":            "Be useful, terse, honest.\n",
	"memory/MEMORY.md":       "# index\n",
	"soul/SOUL.md":           "You are an Aeon Next skill runner.\n",
	"soul/STYLE.md":          "Plain text.\n",
	"skills/tick/skill.toml": "name = \"tick\"\nentrypoint = \"SKILL.md\"\nwrite_scope = \"own-memory\"\nmodel = \"small\"\nschedule = \"0 0 * * *\"\n",
	"skills/tick/SKILL.md":   "# tick\n\nReply with the single word OK.\n",
}

// runDue runs `aeon run-due` in a checkout, modeling the LOCAL LaunchAgent:
// GITHUB_ACTIONS=false, so the run is not shaped by the e2e suite's own Actions
// job (its job deadline, or a re-ingest of that repo's unpublished artifacts).
// Otherwise identical to cliRaw's hermetic env.
func runDue(t *testing.T, bin, fakebin, ws string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(bin, append([]string{"run-due"}, args...)...)
	cmd.Dir = ws
	cmd.Env = hermeticEnv(fakebin, t.TempDir())
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("exec aeon run-due: %v", err)
	}
	return string(out), code
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := gitTry(dir, args...); err != nil {
		t.Fatalf("git %s (in %s): %v\n%s", strings.Join(args, " "), dir, err, out)
	}
}

func gitTry(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = gitEnv()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// seedRemote writes the workspace into seedDir, makes it a git repo on main, and
// pushes it to a fresh bare remote. Returns the bare remote path.
func seedRemote(t *testing.T, tmp string) string {
	t.Helper()
	bare := filepath.Join(tmp, "origin.git")
	gitRun(t, tmp, "init", "--bare", bare)
	// A push to a path remote runs receive-pack in this repo, and receive-pack
	// drops the pusher's -c settings (the engine's maintenance.auto=false), so
	// after each push it starts `git maintenance run --auto --detach` here. That
	// background job can pack and delete loose objects while a test's fsck or
	// clone is still reading them ("unable to mmap ... No such file"). Git 2.55,
	// the CI runner's, guesses the loose-object count from one sample folder and
	// repacks once that folder holds two, so even a repo this small hits it by
	// chance. Only this repo's own config reaches receive-pack, so set it here.
	gitRun(t, bare, "config", "maintenance.auto", "false")
	seed := filepath.Join(tmp, "seed")
	for rel, content := range dualWorkspaceFiles {
		p := filepath.Join(seed, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitRun(t, seed, "init", "-b", "main")
	gitRun(t, seed, "config", "user.email", "test@aeon.local")
	gitRun(t, seed, "config", "user.name", "aeon-test")
	gitRun(t, seed, "add", "-A")
	gitRun(t, seed, "commit", "-q", "-m", "seed")
	gitRun(t, seed, "remote", "add", "origin", bare)
	gitRun(t, seed, "push", "-u", "origin", "main")
	return bare
}

// clone makes a working checkout of the bare remote with a git identity set.
func clone(t *testing.T, bare, dst string) string {
	t.Helper()
	gitRun(t, filepath.Dir(dst), "clone", "-q", "--", bare, dst)
	gitRun(t, dst, "config", "user.email", "test@aeon.local")
	gitRun(t, dst, "config", "user.name", "aeon-test")
	return dst
}

type recMeta struct {
	ID      string `json:"run_id"`
	Key     string `json:"idempotency_key"`
	Skil    string `json:"skill"`
	Publish string `json:"publish"`
}

// tickRecords returns metadata for every tick ledger record in a checkout.
func tickRecords(t *testing.T, ws string) []recMeta {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(ws, "memory", "events", "*_tick_*.json"))
	var out []recMeta
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var m recMeta
		if json.Unmarshal(b, &m) == nil && m.Skil == "tick" {
			out = append(out, m)
		}
	}
	return out
}

// TestDualSchedulerSerializedNoDoubleRun: checkout B pulls A's published slot
// before it runs, so B sees the slot already done and skips it - the git-mediated
// idempotency guard holding across two checkouts (the common case, since ticks are
// minutes apart and a run takes seconds).
func TestDualSchedulerSerializedNoDoubleRun(t *testing.T) {
	root := repoRoot(t)
	tmp := t.TempDir()
	bin := buildBinary(t, root, tmp)
	fakebin := writeFakeOMP(t, tmp)
	bare := seedRemote(t, tmp)

	a := clone(t, bare, filepath.Join(tmp, "A"))
	b := clone(t, bare, filepath.Join(tmp, "B"))

	// A runs the due slot and publishes (pushes) it to the shared remote.
	if out, code := runDue(t, bin, fakebin, a); code != 0 {
		t.Fatalf("A run-due exited %d\n%s", code, out)
	}
	aRecs := tickRecords(t, a)
	if len(aRecs) != 1 {
		t.Fatalf("A should have run the tick slot exactly once, got %d records", len(aRecs))
	}
	slotKey := aRecs[0].Key
	if slotKey == "" {
		t.Fatal("A's scheduled tick record carries no idempotency key")
	}

	// B runs after A published: run-due pulls first, so B sees the slot done (via
	// cron-state and the pulled record) and must NOT run it again.
	out, code := runDue(t, bin, fakebin, b)
	if code != 0 {
		t.Fatalf("B run-due exited %d\n%s", code, out)
	}
	if !strings.Contains(out, "no skills due") {
		t.Errorf("B should find nothing due after pulling A's slot, got:\n%s", out)
	}
	bRecs := tickRecords(t, b)
	if len(bRecs) != 1 {
		t.Fatalf("B must not double-run the slot: want 1 tick record (A's, pulled), got %d: %+v", len(bRecs), bRecs)
	}
	if bRecs[0].ID != aRecs[0].ID {
		t.Errorf("B's only tick record should be A's pulled run %s, got %s", aRecs[0].ID, bRecs[0].ID)
	}
	t.Logf("[dual/serialized] B pulled A's slot %q and skipped it; no double-run", slotKey)
}

// TestDualSchedulerRaceDoubleRuns: both checkouts run the same slot before either
// publishes (neither sees the other), so BOTH run it - the double-run the
// per-checkout guard cannot prevent. It then reconciles via git and shows the
// consequence: per-run ledger event files merge cleanly (both survive, so the
// double-run is durable), while the shared memory/cron-state.json is a merge
// conflict that has to be resolved (here favoring the upstream copy, silently
// dropping B's cron update).
func TestDualSchedulerRaceDoubleRuns(t *testing.T) {
	root := repoRoot(t)
	tmp := t.TempDir()
	bin := buildBinary(t, root, tmp)
	fakebin := writeFakeOMP(t, tmp)
	bare := seedRemote(t, tmp)

	a := clone(t, bare, filepath.Join(tmp, "A"))
	b := clone(t, bare, filepath.Join(tmp, "B"))

	// Both run the slot WITHOUT publishing (--no-git skips the push), so neither
	// sees the other: the tight race between pull and publish that a per-checkout
	// lock cannot close.
	if out, code := runDue(t, bin, fakebin, a, "--no-git"); code != 0 {
		t.Fatalf("A run-due exited %d\n%s", code, out)
	}
	if out, code := runDue(t, bin, fakebin, b, "--no-git"); code != 0 {
		t.Fatalf("B run-due exited %d\n%s", code, out)
	}

	aRecs, bRecs := tickRecords(t, a), tickRecords(t, b)
	if len(aRecs) != 1 || len(bRecs) != 1 {
		t.Fatalf("each checkout should run the slot once offline: A=%d B=%d", len(aRecs), len(bRecs))
	}
	// The finding: same slot key, different run IDs = the slot ran twice.
	if aRecs[0].Key != bRecs[0].Key {
		t.Fatalf("both should target the same slot, got A=%q B=%q", aRecs[0].Key, bRecs[0].Key)
	}
	if aRecs[0].ID == bRecs[0].ID {
		t.Fatalf("a genuine double-run needs distinct run IDs, both are %s", aRecs[0].ID)
	}
	t.Logf("[dual/race][FINDING] slot %q ran on BOTH checkouts (%s and %s): the per-checkout idempotency guard cannot prevent a double-run when neither has published yet",
		aRecs[0].Key, aRecs[0].ID, bRecs[0].ID)

	// Reconcile via git, mirroring what gitpub.Push does (pull --rebase then push).
	// A publishes first.
	gitRun(t, a, "add", "memory", "output")
	gitRun(t, a, "commit", "-q", "-m", "A: tick")
	gitRun(t, a, "push", "-q", "origin", "main")

	// B commits its own slot run, then rebases onto A. Per-run event files have
	// distinct names and merge with no conflict; shared single-writer files
	// (memory/cron-state.json, output/tick/latest.md) were edited by both from the
	// same base, so they conflict. First a plain rebase to observe the conflict, then
	// a last-writer-wins auto-resolution (-X theirs) so the reconcile completes.
	gitRun(t, b, "add", "memory", "output")
	gitRun(t, b, "commit", "-q", "-m", "B: tick")
	var conflicts []string
	if _, err := gitTry(b, "pull", "--rebase", "origin", "main"); err != nil {
		unmerged, _ := gitTry(b, "diff", "--name-only", "--diff-filter=U")
		for _, f := range strings.Fields(unmerged) {
			conflicts = append(conflicts, f)
		}
		gitRun(t, b, "rebase", "--abort")
		// Reconcile with a deterministic last-writer-wins policy.
		gitRun(t, b, "pull", "--rebase", "-X", "theirs", "origin", "main")
	}
	cronConflicted := false
	for _, f := range conflicts {
		if strings.Contains(f, "cron-state.json") {
			cronConflicted = true
		}
	}

	// After reconciliation BOTH tick records survive in B's history: the double-run
	// is durable, not deduplicated by the merge.
	merged := tickRecords(t, b)
	if len(merged) != 2 {
		t.Fatalf("after merge both slot runs should persist (double-run is durable), got %d: %+v", len(merged), merged)
	}
	ids := map[string]bool{}
	for _, r := range merged {
		if r.Key != aRecs[0].Key {
			t.Errorf("merged record has unexpected key %q, want %q", r.Key, aRecs[0].Key)
		}
		ids[r.ID] = true
	}
	if !ids[aRecs[0].ID] || !ids[bRecs[0].ID] {
		t.Errorf("merged history should contain both run IDs %s and %s, got %+v", aRecs[0].ID, bRecs[0].ID, merged)
	}
	if out, err := gitTry(b, "fsck"); err != nil {
		t.Errorf("git fsck failed after reconcile: %v\n%s", err, out)
	}
	t.Logf("[dual/race] reconcile: 2 durable ledger records for slot %q; shared-file conflicts=%v (cron-state.json conflict=%v), resolved last-writer-wins", aRecs[0].Key, conflicts, cronConflicted)
}
