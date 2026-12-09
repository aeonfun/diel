package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scope"
)

func useSnapState(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := snapStateDir
	snapStateDir = func(string) (string, error) { return dir, nil }
	t.Cleanup(func() { snapStateDir = old })
	return dir
}

func writeWSFile(t *testing.T, ws, rel, body string) {
	t.Helper()
	p := filepath.Join(ws, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A run killed between its snapshot and its scope check (core-03) used to
// leave its out-of-scope writes for the next run to adopt as its baseline. The
// next acquire of the run lock now reverts them from the dead run's manifest,
// keeps its in-scope writes, quarantines what it undid and notes it on the
// record.
func TestCrashedRunWritesRevertedOnNextAcquire(t *testing.T) {
	ws := t.TempDir()
	state := useSnapState(t)
	writeWSFile(t, ws, "aeon.toml", "version = 1\n")
	writeWSFile(t, ws, "skills/other/SKILL.md", "# other\n")
	id := ledger.NewID("alpha", time.Now())
	store := ledger.New(ws)
	if err := store.Save(&ledger.Record{ID: id, Skill: "alpha", Status: ledger.StatusRunning, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	snap, err := takeRunSnapshot(ws, id, "", scope.Allowed("own-memory", "alpha", id))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(manifestPath(state, id)); err != nil {
		t.Fatalf("no manifest written before the run: %v", err)
	}
	// The run writes, then dies: its manifest names a process that is gone.
	writeWSFile(t, ws, "skills/other/SKILL.md", "# hijacked\n")
	writeWSFile(t, ws, "evil.txt", "nope\n")
	writeWSFile(t, ws, "output/alpha/result.md", "kept\n")
	m := snap.man
	m.Started = "not-this-process"
	if err := writeManifest(state, m); err != nil {
		t.Fatal(err)
	}

	release, ok, err := AcquireRunLock(ws, time.Now())
	if err != nil || !ok {
		t.Fatalf("acquire: %v %v", ok, err)
	}
	release()

	if raw, _ := os.ReadFile(filepath.Join(ws, "skills/other/SKILL.md")); string(raw) != "# other\n" {
		t.Fatalf("out-of-scope edit survived the crash: %q", raw)
	}
	if _, err := os.Stat(filepath.Join(ws, "evil.txt")); !os.IsNotExist(err) {
		t.Fatal("out-of-scope file survived the crash")
	}
	if raw, _ := os.ReadFile(filepath.Join(ws, "output/alpha/result.md")); string(raw) != "kept\n" {
		t.Fatal("in-scope write was reverted")
	}
	if raw, err := os.ReadFile(filepath.Join(ws, ".aeon", id, "reverted", "skills/other/SKILL.md")); err != nil || string(raw) != "# hijacked\n" {
		t.Fatalf("reverted bytes not quarantined: %q %v", raw, err)
	}
	rec, _ := store.Load(id)
	if rec.ScopeOK == nil || *rec.ScopeOK || len(rec.ScopeViolations) == 0 {
		t.Fatalf("record does not show the revert: %+v", rec)
	}
	// The dead run is ended at once, not left "running" for the 45-minute
	// stuck window.
	if rec.Status != ledger.StatusPartial || rec.CompletedAt == nil || !strings.Contains(rec.Error, "crashed:") || rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatalf("dead run not marked crashed: status %s, error %q", rec.Status, rec.Error)
	}
	if _, err := os.Stat(manifestPath(state, id)); !os.IsNotExist(err) {
		t.Fatal("dead run's manifest left behind")
	}
}

// A live run's manifest is never acted on, and a run that settles leaves none,
// saves its index and keeps only the vault blobs its snapshot needs.
func TestRunSnapshotLifecycle(t *testing.T) {
	ws := t.TempDir()
	state := useSnapState(t)
	writeWSFile(t, ws, "aeon.toml", "version = 1\n")
	writeWSFile(t, ws, "skills/other/SKILL.md", "# other\n")
	id := ledger.NewID("alpha", time.Now())
	snap, err := takeRunSnapshot(ws, id, "", scope.Allowed("own-memory", "alpha", id))
	if err != nil {
		t.Fatal(err)
	}
	writeWSFile(t, ws, "skills/other/SKILL.md", "# edited by the operator while the run is live\n")
	recoverCrashedRuns(ws, false)
	if raw, _ := os.ReadFile(filepath.Join(ws, "skills/other/SKILL.md")); string(raw) == "# other\n" {
		t.Fatal("a live run's manifest was recovered")
	}
	if _, err := snap.takeAfter(); err != nil {
		t.Fatal(err)
	}
	snap.close()
	if mans, _ := readManifests(state); len(mans) != 0 {
		t.Fatalf("manifests left after a settled run: %d", len(mans))
	}
	idx := readSnapIndex(snapIndexPath(state))
	if idx == nil || len(idx.Stats) == 0 {
		t.Fatal("no index saved for the next run")
	}
	var blobs int
	_ = filepath.WalkDir(filepath.Join(state, "vault"), func(_ string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			blobs++
		}
		return nil
	})
	// aeon.toml's blob is still named by the last snapshot; the old SKILL.md
	// bytes are not, and the edited ones were never backed up.
	if blobs != 1 {
		t.Fatalf("vault keeps %d blobs, want 1", blobs)
	}
}

func TestPruneRunDirsKeepsWhatARunNeeds(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	store := ledger.New(ws)
	now := time.Now()
	old := now.Add(-runDirKeep - 24*time.Hour)
	mk := func(skill, status, publish string, at time.Time) string {
		id := ledger.NewID(skill, at)
		if err := store.Save(&ledger.Record{ID: id, Skill: skill, Status: status, Publish: publish, CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
		d := filepath.Join(ws, ".aeon", id)
		writeWSFile(t, ws, ".aeon/"+id+"/omp.jsonl", "{}\n")
		_ = os.Chtimes(d, at, at)
		return id
	}
	gone := mk("digest", ledger.StatusCompleted, ledger.PublishPublished, old)
	partial := mk("digest", ledger.StatusPartial, ledger.PublishSkipped, old)
	pending := mk("digest", ledger.StatusCompleted, ledger.PublishPending, old)
	fresh := mk("digest", ledger.StatusCompleted, ledger.PublishPublished, now)
	writeWSFile(t, ws, ".aeon/checkout/README", "not a run dir\n")
	_ = os.Chtimes(filepath.Join(ws, ".aeon", "checkout"), old, old)

	if n := pruneRunDirs(ws, store, now); n != 1 {
		t.Fatalf("pruned %d dirs, want 1", n)
	}
	for id, want := range map[string]bool{gone: false, partial: true, pending: true, fresh: true, "checkout": true} {
		_, err := os.Stat(filepath.Join(ws, ".aeon", id))
		if (err == nil) != want {
			t.Fatalf("%s present=%v, want %v", id, err == nil, want)
		}
	}
}

func TestSweepStaleScratchRemovesOnlyOldRunScratch(t *testing.T) {
	ws := t.TempDir()
	// A workspace that never ran has no state dir, and the sweep must not make
	// one (every test workspace would leave an empty dir in the config dir).
	state := filepath.Join(t.TempDir(), "snapshots", "ws")
	prevDir := snapStateDir
	snapStateDir = func(string) (string, error) { return state, nil }
	t.Cleanup(func() { snapStateDir = prevDir })
	defer func() {
		if _, err := os.Stat(state); !os.IsNotExist(err) {
			t.Fatal("the sweep made a state dir for a workspace without one")
		}
	}()
	tmp := os.TempDir() // the package's isolated TMPDIR
	old := time.Now().Add(-staleScratchAge - time.Hour)
	mk := func(name string, at time.Time) string {
		p := filepath.Join(tmp, name)
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, at, at)
		t.Cleanup(func() { os.RemoveAll(p) })
		return p
	}
	stale := mk("aeon-scan-vuln-scanner-sweeptest", old)
	live := mk("aeon-snap-sweeptest", time.Now())
	shared := mk("aeon-omp-home-sweeptest", old)
	sweepStaleScratch(ws, time.Now())
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("stale scan scratch kept")
	}
	for _, p := range []string{live, shared} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s removed", p)
		}
	}
}

// A run killed mid-flight, then an operator edit (or an `aeon health` refresh)
// before the next run: recovery used to diff against the dead run's baseline
// and revert the later edit too, blaming the dead run. A change made after the
// run's last heartbeat plus aliveSlack is kept and named; the run's own
// out-of-scope write is still reverted.
func TestCrashRecoveryKeepsChangesMadeAfterTheRunDied(t *testing.T) {
	ws := t.TempDir()
	state := useSnapState(t)
	old := aliveSlack
	aliveSlack = 0
	t.Cleanup(func() { aliveSlack = old })
	writeWSFile(t, ws, "aeon.toml", "version = 1\n")
	writeWSFile(t, ws, "STRATEGY.md", "# plan\n")
	id := ledger.NewID("slow", time.Now())
	store := ledger.New(ws)
	if err := store.Save(&ledger.Record{ID: id, Skill: "slow", Status: ledger.StatusRunning, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	snap, err := takeRunSnapshot(ws, id, "", scope.Allowed("own-memory", "slow", id))
	if err != nil {
		t.Fatal(err)
	}
	snap.stopAlive()
	writeWSFile(t, ws, "evil.txt", "the run's write\n")
	m := snap.man
	m.Started = "not-this-process"
	if err := writeManifest(state, m); err != nil { // last heartbeat, then the kill
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	writeWSFile(t, ws, "memory/skill-health/ranking.json", "{}\n")
	writeWSFile(t, ws, "STRATEGY.md", "# plan, edited by hand\n")

	recoverCrashedRuns(ws, false)
	if _, err := os.Stat(filepath.Join(ws, "evil.txt")); !os.IsNotExist(err) {
		t.Fatal("the dead run's out-of-scope write survived")
	}
	if raw, _ := os.ReadFile(filepath.Join(ws, "STRATEGY.md")); string(raw) != "# plan, edited by hand\n" {
		t.Fatalf("operator edit after the crash reverted: %q", raw)
	}
	if _, err := os.Stat(filepath.Join(ws, "memory/skill-health/ranking.json")); err != nil {
		t.Fatalf("health refresh after the crash removed: %v", err)
	}
	rec, _ := store.Load(id)
	if len(rec.ScopeViolations) != 1 || rec.ScopeViolations[0] != "added:evil.txt" {
		t.Fatalf("violations = %v, want only the run's write", rec.ScopeViolations)
	}
	if !strings.Contains(rec.Error, "kept changes made after the run died") || !strings.Contains(rec.Error, "STRATEGY.md") {
		t.Fatalf("record does not name the kept changes: %q", rec.Error)
	}
}

// When the dead run's omp tree was still running at the acquire, it may have
// written until then: nothing is kept by time.
func TestCrashRecoveryWithLiveOrphansRevertsAll(t *testing.T) {
	ws := t.TempDir()
	state := useSnapState(t)
	old := aliveSlack
	aliveSlack = 0
	t.Cleanup(func() { aliveSlack = old })
	writeWSFile(t, ws, "aeon.toml", "version = 1\n")
	id := ledger.NewID("slow", time.Now())
	snap, err := takeRunSnapshot(ws, id, "", scope.Allowed("own-memory", "slow", id))
	if err != nil {
		t.Fatal(err)
	}
	snap.stopAlive()
	m := snap.man
	m.Started = "not-this-process"
	if err := writeManifest(state, m); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	writeWSFile(t, ws, "late.txt", "an orphan's write\n")
	recoverCrashedRuns(ws, true)
	if _, err := os.Stat(filepath.Join(ws, "late.txt")); !os.IsNotExist(err) {
		t.Fatal("a write made while the dead run's tree was alive was kept")
	}
}

// A dead run's last heartbeat is read from the manifest's ctime, floored by
// the start time aeon recorded in it, never from its mtime: an unsandboxed
// skill that set the manifest's mtime back an hour would otherwise make its
// own writes look made after it died, and recovery would keep them.
func TestCrashRecoveryIgnoresABackDatedManifest(t *testing.T) {
	ws := t.TempDir()
	state := useSnapState(t)
	old := aliveSlack
	aliveSlack = 0
	t.Cleanup(func() { aliveSlack = old })
	writeWSFile(t, ws, "aeon.toml", "version = 1\n")
	id := ledger.NewID("slow", time.Now())
	snap, err := takeRunSnapshot(ws, id, "", scope.Allowed("own-memory", "slow", id))
	if err != nil {
		t.Fatal(err)
	}
	snap.stopAlive()
	m := snap.man
	m.Started = "not-this-process"
	if err := writeManifest(state, m); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	writeWSFile(t, ws, "evil.txt", "the run's write\n")
	time.Sleep(50 * time.Millisecond)
	back := time.Now().Add(-time.Hour)
	if err := os.Chtimes(manifestPath(state, id), back, back); err != nil {
		t.Fatal(err)
	}
	recoverCrashedRuns(ws, false)
	if _, err := os.Stat(filepath.Join(ws, "evil.txt")); !os.IsNotExist(err) {
		t.Fatal("a back-dated manifest mtime kept the dead run's write")
	}
}
