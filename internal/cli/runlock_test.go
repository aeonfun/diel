package cli

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/runner"
	"github.com/aeonfun/aeon-next/internal/tickwatch"
)

// captureStdout is captureStderr for stdout.
func captureStdout(t *testing.T, fn func() int) (code int, stdout string) {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = orig }()
	code = fn()
	_ = w.Close()
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	return code, buf.String()
}

// lockWorkspace is a minimal workspace (cwd) holding one run stuck in
// "running" for two hours - what reconcile marks partial.
func lockWorkspace(t *testing.T) (ws, stuckPath string) {
	t.Helper()
	t.Setenv("GITHUB_ACTIONS", "")
	ws = t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n[omp]\nbinary = \"omp\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stuckPath = filepath.Join(ws, "memory", "events", "run_20260923T060000Z_heartbeat_abc123.json")
	if err := os.MkdirAll(filepath.Dir(stuckPath), 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	body := `{"run_id": "run_20260923T060000Z_heartbeat_abc123", "skill": "heartbeat", "status": "running", "executor": "local", "created_at": "` + old + `", "updated_at": "` + old + `"}` + "\n"
	if err := os.WriteFile(stuckPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	chdir(t, ws)
	return ws, stuckPath
}

// TestReconcileSkipsWhileARunHoldsTheLock: reconcile marks runs past the stuck
// window partial, so it must not touch the ledger while a live run holds the
// workspace (the live run is exactly such a "running" record). Busy is a clean
// skip, exit 0, like run-due; once the lock is free it reconciles.
func TestReconcileSkipsWhileARunHoldsTheLock(t *testing.T) {
	ws, stuck := lockWorkspace(t)
	before, _ := os.ReadFile(stuck)
	release, ok, err := runner.AcquireRunLock(ws, time.Now())
	if err != nil || !ok {
		t.Fatalf("take the run lock: ok=%v err=%v", ok, err)
	}
	code, out := captureStdout(t, func() int { return cmdReconcile([]string{"--no-git"}) })
	if code != 0 || !strings.Contains(out, "reconcile: another run active on this workspace, skipping") {
		t.Fatalf("busy reconcile: exit %d, stdout %q; want 0 and the busy line", code, out)
	}
	if after, _ := os.ReadFile(stuck); !bytes.Equal(after, before) {
		t.Fatalf("busy reconcile rewrote the running record:\n%s", after)
	}
	release()

	code, out = captureStdout(t, func() int { return cmdReconcile([]string{"--no-git"}) })
	if code != 0 || !strings.Contains(out, "partial=1") {
		t.Fatalf("free reconcile: exit %d, stdout %q; want the stuck run marked partial", code, out)
	}
	if _, err := os.Stat(filepath.Join(ws, ".aeon", "run.lock")); err == nil {
		t.Fatal("reconcile left the run lock held")
	}
}

// TestOperatorWritesRefuseWhileARunHoldsTheLock: an operator write a live run
// would revert at its end is refused while the lock is held, exit 1 with the
// busy line, and leaves the workspace untouched.
func TestOperatorWritesRefuseWhileARunHoldsTheLock(t *testing.T) {
	ws, stuck := lockWorkspace(t)
	before, _ := os.ReadFile(stuck)
	release, ok, err := runner.AcquireRunLock(ws, time.Now())
	if err != nil || !ok {
		t.Fatalf("take the run lock: ok=%v err=%v", ok, err)
	}
	defer release()
	for _, tc := range []struct {
		name string
		cmd  func() int
	}{
		{"react", func() int { return cmdReact([]string{"run_20260923T060000Z_heartbeat_abc123", "up", "--no-git"}) }},
		{"choose", func() int { return cmdChoose([]string{"run_20260923T060000Z_heartbeat_abc123", "a", "--no-git"}) }},
		{"approve", func() int { return cmdApprove([]string{"run_20260923T060000Z_heartbeat_abc123", "--no-git"}) }},
		{"intentions", func() int { return cmdIntentions([]string{"add", "a note"}) }},
		{"source", func() int { return cmdSource([]string{"set", "owner/repo"}) }},
		{"pack enable", func() int { return cmdPack([]string{"enable", "heartbeat"}) }},
		{"outbox", func() int { return cmdOutbox([]string{"retry"}) }},
	} {
		code, stderr := captureStderr(t, tc.cmd)
		if code != 1 || !strings.Contains(stderr, tc.name+": another run active on this workspace, not applied") {
			t.Fatalf("%s while busy: exit %d, stderr %q; want 1 and the busy line", tc.name, code, stderr)
		}
	}
	if after, _ := os.ReadFile(stuck); !bytes.Equal(after, before) {
		t.Fatalf("a refused write still rewrote the ledger:\n%s", after)
	}
	if _, err := os.Stat(filepath.Join(ws, "memory", "intentions")); err == nil {
		t.Fatal("a refused intentions add still wrote the store")
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "aeon.toml")); strings.Contains(string(b), "owner/repo") {
		t.Fatal("a refused source set still edited aeon.toml")
	}
}

// TestSyncAndRunEventRefuseWhileARunHoldsTheLock: sync's pull and run-event's
// dedupe write and runs would race a live run, so both wait for the lock. Busy
// exits 1 for both: the Actions publish step reads a failed sync as
// publication-pending, and an event is reported as not handled, never dropped.
func TestSyncAndRunEventRefuseWhileARunHoldsTheLock(t *testing.T) {
	ws, _ := lockWorkspace(t)
	sk := filepath.Join(ws, "skills", "watcher")
	if err := os.MkdirAll(sk, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sk, "SKILL.md"), []byte("# watcher\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sk, "skill.toml"), []byte("name = \"watcher\"\non = [\"issues\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(ws, "aeon.toml"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("[skills.watcher]\nenabled = true\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	t.Setenv("GITHUB_EVENT_NAME", "issues")
	t.Setenv("GITHUB_EVENT_PATH", "")
	t.Setenv("GITHUB_REPOSITORY", "")

	release, ok, err := runner.AcquireRunLock(ws, time.Now())
	if err != nil || !ok {
		t.Fatalf("take the run lock: ok=%v err=%v", ok, err)
	}
	defer release()
	for _, tc := range []struct {
		name string
		cmd  func() int
	}{
		{"sync", cmdSync},
		{"run-event", func() int { return cmdRunEvent([]string{"--no-git"}) }},
	} {
		code, stderr := captureStderr(t, tc.cmd)
		if code != 1 || !strings.Contains(stderr, tc.name+": another run active on this workspace, not applied") {
			t.Fatalf("%s while busy: exit %d, stderr %q; want 1 and the busy line", tc.name, code, stderr)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(ws, "memory", "events")); len(entries) != 1 {
		t.Fatalf("a refused run-event still recorded a run: %d event files", len(entries))
	}
}

// On Actions every job starts from its own checkout, so a held lock is never a
// tick still running. run-due used to exit 0 there, and a committed lock left a
// lab instance green and idle for about 12 hours. It now fails the job; locally
// an overlapping tick is still a clean skip.
func TestRunDueSkipFailsOnActionsOnly(t *testing.T) {
	ws, _ := lockWorkspace(t)
	release, ok, err := runner.AcquireRunLock(ws, time.Now())
	if err != nil || !ok {
		t.Fatalf("hold lock: ok=%v err=%v", ok, err)
	}
	defer release()

	code, _ := captureStderr(t, func() int { return cmdRunDue([]string{"--no-git"}) })
	if code != 0 {
		t.Fatalf("local overlapping tick: exit %d, want 0", code)
	}
	t.Setenv("GITHUB_ACTIONS", "true")
	code, stderr := captureStderr(t, func() int { return cmdRunDue([]string{"--no-git"}) })
	if code != 1 || !strings.Contains(stderr, ".aeon/run.lock") {
		t.Fatalf("actions with a held lock: exit %d stderr %q, want 1 naming the lock", code, stderr)
	}
}

// run-due records every local tick with what delivered it in the gitignored
// state dir, never under memory/, so a tick produces no commit.
func TestRunDueRecordsTheTickLocally(t *testing.T) {
	ws, _ := lockWorkspace(t)
	t.Setenv("GITHUB_EVENT_NAME", "")
	if code, _ := captureStderr(t, func() int { return cmdRunDue([]string{"--no-git"}) }); code != 0 {
		t.Fatalf("run-due exit %d", code)
	}
	ticks, err := tickwatch.LoadLocal(ws)
	if err != nil || len(ticks) != 1 || ticks[0].Source != "local" || time.Since(ticks[0].At) > time.Minute {
		t.Fatalf("recorded ticks = %+v err=%v", ticks, err)
	}
	if _, err := os.Stat(filepath.Join(ws, "memory", "ticks.json")); !os.IsNotExist(err) {
		t.Fatalf("a tick record landed under memory/: %v", err)
	}
}

// A local run-due that skips behind a held lock counts the streak in the
// gitignored state dir, and the next tick that gets the lock clears it.
func TestRunDueCountsLockSkipsLocally(t *testing.T) {
	ws, _ := lockWorkspace(t)
	release, ok, err := runner.AcquireRunLock(ws, time.Now())
	if err != nil || !ok {
		t.Fatalf("hold lock: ok=%v err=%v", ok, err)
	}
	skips := filepath.Join(ws, ".aeon", "lock-skips.json")
	for i := 0; i < 2; i++ {
		if code, _ := captureStdout(t, func() int { return cmdRunDue([]string{"--no-git"}) }); code != 0 {
			t.Fatalf("overlapping tick: exit %d", code)
		}
	}
	raw, err := os.ReadFile(skips)
	if err != nil || !strings.Contains(string(raw), `"count":2`) {
		t.Fatalf("lock skips = %q err=%v, want a count of 2", raw, err)
	}
	release()
	if code, _ := captureStderr(t, func() int { return cmdRunDue([]string{"--no-git"}) }); code != 0 {
		t.Fatalf("run-due exit %d", code)
	}
	if _, err := os.Stat(skips); !os.IsNotExist(err) {
		t.Fatalf("a tick that got the lock must end the streak: %v", err)
	}
}

// run-due runs the watchdog before skipping: a lock past its step deadline is
// reaped (here one recorded on another host, which is cleared without a kill)
// and the tick runs instead of skipping (#472).
func TestRunDueReapsALockPastItsStepDeadline(t *testing.T) {
	ws, _ := lockWorkspace(t)
	dir := filepath.Join(ws, ".aeon", "run.lock")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	info := "pid=4242\nhost=some-other-runner\nacquired=" + now.Add(-2*time.Hour).Format(time.RFC3339) +
		"\nrenewed=" + now.Add(-time.Minute).Format(time.RFC3339) +
		"\ndeadline=" + now.Add(-90*time.Minute).Format(time.RFC3339) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "info"), []byte(info), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stderr := captureStderr(t, func() int { return cmdRunDue([]string{"--no-git"}) })
	if code != 0 || !strings.Contains(stderr, "watchdog: reclaimed-foreign") {
		t.Fatalf("exit %d stderr %q, want the watchdog to clear the lock", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(ws, ".aeon", "lock-skips.json")); !os.IsNotExist(err) {
		t.Fatalf("the tick ran, so no skip is counted: %v", err)
	}
}

// TestHealthDoesNotWriteUnderALiveRun: `aeon health` rewrote
// memory/skill-health/ranking.* with no lock, so a run in flight failed its
// scope check for files it never wrote. While a run holds the workspace the
// ranking is shown, not saved; once the lock is free it is saved.
func TestHealthDoesNotWriteUnderALiveRun(t *testing.T) {
	ws, _ := lockWorkspace(t)
	ranking := filepath.Join(ws, "memory", "skill-health", "ranking.json")
	release, ok, err := runner.AcquireRunLock(ws, time.Now())
	if err != nil || !ok {
		t.Fatalf("take the run lock: ok=%v err=%v", ok, err)
	}
	if code, _ := captureStdout(t, cmdHealth); code != 0 {
		t.Fatalf("busy health exit %d", code)
	}
	if _, err := os.Stat(ranking); !os.IsNotExist(err) {
		t.Fatalf("health wrote the ranking under a live run (stat err %v)", err)
	}
	release()
	if code, _ := captureStdout(t, cmdHealth); code != 0 {
		t.Fatalf("free health exit %d", code)
	}
	if _, err := os.Stat(ranking); err != nil {
		t.Fatalf("health did not save the ranking with the lock free: %v", err)
	}
}
