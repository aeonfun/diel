package runner

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aeonfun/aeon-next/internal/daemon"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scope"
)

// snapStateDir is where a workspace's snapshot state lives (daemon.SnapshotDir);
// a variable so a test can move it.
var snapStateDir = daemon.SnapshotDir

// snapManifest is a run's scope baseline, written to the engine-owned state dir
// before omp starts. A run that dies before its scope check settles (a kill,
// OOM, power loss) leaves it behind, and the next acquire of the run lock
// reverts what the dead run wrote out of scope from it (recoverCrashedRuns).
// Before is nil once the run's own check has settled: a delegated child keeps
// that settled manifest, so the allow list its writes were checked against
// still counts if its parent dies later.
type snapManifest struct {
	RunID   string `json:"run_id"`
	Parent  string `json:"parent_run_id,omitempty"`
	PID     int    `json:"pid"`
	Started string `json:"started,omitempty"`
	// StartedAt is when the run took its baseline, in aeon's own state: the
	// floor of alive, whatever the manifest file's dates say.
	StartedAt time.Time    `json:"started_at,omitzero"`
	Allow     []string     `json:"allow"`
	Before    *scope.Index `json:"before,omitempty"`
	// alive is the manifest file's inode change time, which the live run
	// bumps every aliveEvery (runSnapshot.keepAlive): when a dead run was last
	// seen. Not its mtime: a process can set an mtime back (then everything
	// the run wrote would look written after it died and be kept), never a
	// ctime.
	alive time.Time
}

// aliveEvery is how often a live run touches its manifest, and aliveSlack how
// long after the last touch a dead run may still have been writing. A change
// made later than that was made after the run died (an operator's edit, an
// `aeon health` refresh), so crash recovery keeps it.
const aliveEvery = 15 * time.Second

// aliveSlack is a variable so a test can shorten it.
var aliveSlack = 2 * aliveEvery

// runSnapshot is one run's pre-run snapshot and backup.
type runSnapshot struct {
	workspace string
	dir       string // state dir; "" when there is none and backup is a temp copy
	man       snapManifest
	before    *scope.Index
	after     *scope.Index
	backup    *scope.Backup
	settledOK bool
	stopAlive func()
}

func manifestPath(dir, runID string) string   { return filepath.Join(dir, "runs", runID+".json") }
func snapIndexPath(dir string) string         { return filepath.Join(dir, "index.json") }
func snapVault(dir string) scope.Vault        { return scope.Vault(filepath.Join(dir, "vault")) }
func snapWorkspaceFile(dir string) string     { return filepath.Join(dir, "workspace") }
func (s *runSnapshot) Before() scope.Snapshot { return s.before.Snap }

// takeRunSnapshot snapshots the workspace before a run and backs it up. With
// the state dir it reuses the last run's index, so only files whose identity
// changed are hashed, and backs up into the content vault, so only bytes not
// already there are copied. Without one (no user config dir) it hashes and
// copies everything to a temp dir as before, and a crash is not recoverable.
func takeRunSnapshot(workspace, runID, parent string, allow []string) (*runSnapshot, error) {
	s := &runSnapshot{workspace: workspace}
	dir, derr := snapStateDir(workspace)
	if derr == nil && os.MkdirAll(filepath.Join(dir, "runs"), 0o700) == nil {
		s.dir = dir
	}
	var prev *scope.Index
	if s.dir != "" {
		prev = readSnapIndex(snapIndexPath(s.dir))
	}
	before, err := scope.TakeIndexed(workspace, prev)
	if err != nil {
		return nil, err
	}
	s.before = before
	if s.dir == "" {
		s.backup, err = scope.Persist(workspace, before.Snap)
		return s, err
	}
	if s.backup, err = scope.PersistVault(workspace, before.Snap, snapVault(s.dir)); err != nil {
		return nil, err
	}
	if _, err := os.Stat(snapWorkspaceFile(s.dir)); err != nil {
		_ = ledger.WriteFileAtomic(snapWorkspaceFile(s.dir), []byte(workspace+"\n"), 0o600)
	}
	s.man = snapManifest{RunID: runID, Parent: parent, PID: os.Getpid(), Started: selfStartToken(), StartedAt: time.Now(), Allow: allow, Before: before}
	// Best effort: without the manifest a crash of this run is not recovered,
	// which is how every run behaved before; the run itself is still checked.
	if err := writeManifest(s.dir, s.man); err != nil {
		fmt.Fprintf(os.Stderr, "aeon: scope manifest for %s: %v\n", runID, err)
	} else {
		s.stopAlive = keepAlive(manifestPath(s.dir, runID))
	}
	return s, nil
}

// keepAlive touches path every aliveEvery until the returned stop is called,
// so crash recovery knows when a run that died was last alive.
func keepAlive(path string) func() {
	done := make(chan struct{})
	var once sync.Once
	go func() {
		t := time.NewTicker(aliveEvery)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case now := <-t.C:
				_ = os.Chtimes(path, now, now)
			}
		}
	}()
	return func() { once.Do(func() { close(done) }) }
}

// takeAfter snapshots the workspace after omp, reusing the pre-run sums of
// files whose identity did not change.
func (s *runSnapshot) takeAfter() (scope.Snapshot, error) {
	after, err := scope.TakeIndexed(s.workspace, s.before)
	if err != nil {
		return nil, err
	}
	s.after = after
	return after.Snap, nil
}

// settle marks the run's own scope check as done: past it nothing the run
// wrote can escape, so a later crash has nothing to revert, and reverting then
// would undo the engine's own publish. A delegated child keeps its manifest
// without the baseline, for its parent's recovery.
func (s *runSnapshot) settle() {
	if s == nil || s.dir == "" || s.settledOK {
		return
	}
	s.settledOK = true
	if s.stopAlive != nil {
		s.stopAlive()
	}
	if s.man.Parent != "" {
		m := s.man
		m.Before = nil
		_ = writeManifest(s.dir, m)
		return
	}
	_ = os.Remove(manifestPath(s.dir, s.man.RunID))
	// The settled manifests of this run's delegated children, at any depth.
	mans, _ := readManifests(s.dir)
	gone := map[string]bool{s.man.RunID: true}
	for changed := true; changed; {
		changed = false
		for _, m := range mans {
			if m.Before == nil && gone[m.Parent] && !gone[m.RunID] {
				gone[m.RunID] = true
				changed = true
				_ = os.Remove(manifestPath(s.dir, m.RunID))
			}
		}
	}
}

// close ends the snapshot when the run returns. A top-level run saves its last
// index for the next run and drops the vault blobs no snapshot still needs.
func (s *runSnapshot) close() {
	if s == nil {
		return
	}
	s.settle()
	if s.dir == "" {
		scope.CleanupSnap(s.backup)
		return
	}
	if s.man.Parent != "" {
		return
	}
	last := s.after
	if last == nil {
		last = s.before
	}
	if raw, err := json.Marshal(last); err == nil {
		_ = ledger.WriteFileAtomic(snapIndexPath(s.dir), raw, 0o600)
	}
	keep := []scope.Snapshot{last.Snap}
	mans, err := readManifests(s.dir)
	if err != nil {
		return
	}
	for _, m := range mans {
		if m.Before != nil {
			keep = append(keep, m.Before.Snap)
		}
	}
	_, _ = scope.PruneVault(snapVault(s.dir), keep...)
}

func writeManifest(dir string, m snapManifest) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return ledger.WriteFileAtomic(manifestPath(dir, m.RunID), raw, 0o600)
}

func readSnapIndex(path string) *scope.Index {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var idx scope.Index
	if json.Unmarshal(raw, &idx) != nil || idx.Snap == nil {
		return nil
	}
	return &idx
}

func readManifests(dir string) ([]snapManifest, error) {
	ents, err := os.ReadDir(filepath.Join(dir, "runs"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []snapManifest
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, "runs", name))
		if err != nil {
			continue
		}
		var m snapManifest
		if json.Unmarshal(raw, &m) != nil || m.RunID+".json" != name {
			_ = os.Remove(filepath.Join(dir, "runs", name))
			continue
		}
		if t, ok := changeTime(filepath.Join(dir, "runs", name)); ok {
			m.alive = t
		} else if fi, err := e.Info(); err == nil {
			m.alive = fi.ModTime()
		}
		if m.StartedAt.After(m.alive) {
			m.alive = m.StartedAt
		}
		out = append(out, m)
	}
	return out, nil
}

// recoverCrashedRuns runs when this process has just taken the workspace run
// lock. A manifest whose process is gone is a run killed before its scope
// check settled; no other run has started here since (the lock was still its
// own until this acquire reclaimed it), so an out-of-scope change since its
// baseline is the dead run's, unless it was made after the run died: the
// operator's hand edit or an engine command that does not take the run lock.
// Such a change (its inode change time later than the run's last heartbeat
// plus aliveSlack) is kept and named, not reverted. orphansLive says the dead
// run's omp tree was still running at this acquire (and was just ended), so
// it may have written until now: then nothing is kept that way. The rest are
// reverted from the vault the way the run itself would have, quarantined under
// .aeon/<run>/reverted so an edit stays recoverable, and the run's record
// lists them. A tree of runs (a parent and its delegated children) is judged
// against the oldest baseline with every member's allow list.
func recoverCrashedRuns(workspace string, orphansLive bool) {
	dir, err := snapStateDir(workspace)
	if err != nil {
		return
	}
	mans, err := readManifests(dir)
	if err != nil || len(mans) == 0 {
		return
	}
	var dead []snapManifest
	for _, m := range mans {
		if holderGone(holderRecord{pid: m.PID, started: m.Started}) {
			dead = append(dead, m)
		}
	}
	if len(dead) == 0 {
		return
	}
	sort.Slice(dead, func(i, j int) bool { return dead[i].RunID < dead[j].RunID })
	var base *snapManifest
	var allow []string
	var lastAlive time.Time
	for i := range dead {
		m := &dead[i]
		allow = append(allow, m.Allow...)
		if m.alive.After(lastAlive) {
			lastAlive = m.alive
		}
		if m.Before != nil && (base == nil || m.Before.At.Before(base.Before.At)) {
			base = m
		}
	}
	if base != nil {
		cutoff := time.Time{} // zero: keep nothing by time
		if !orphansLive && !lastAlive.IsZero() {
			cutoff = lastAlive.Add(aliveSlack)
		}
		viol, kept, err := revertCrashed(workspace, dir, base, allow, cutoff)
		if err != nil {
			fmt.Fprintf(os.Stderr, "aeon: crash recovery of %s: %v\n", base.RunID, err)
		}
		if len(viol) > 0 {
			fmt.Fprintf(os.Stderr, "aeon: run %s died mid-run; reverted its out-of-scope writes: %s\n", base.RunID, strings.Join(viol, ", "))
		}
		if len(kept) > 0 {
			fmt.Fprintf(os.Stderr, "aeon: run %s died mid-run; kept changes made after it died: %s\n", base.RunID, strings.Join(kept, ", "))
		}
		if len(viol) > 0 || len(kept) > 0 || err != nil {
			noteCrashRevert(workspace, base.RunID, viol, kept, err)
		}
	}
	for _, m := range dead {
		markCrashedRun(workspace, m.RunID, m.PID, time.Now().UTC())
		_ = os.Remove(manifestPath(dir, m.RunID))
	}
}

// markCrashedRun ends the record of a run whose process is known dead (its
// holder is gone and this acquire took the workspace over). It used to stay
// "running" until ReconcileStuck's 45-minute stuck window, though the reclaim
// already knew. Like ReconcileStuck's torn tail it is partial, not lost: the
// run may have had side effects, so it is never re-dispatched by itself.
func markCrashedRun(workspace, runID string, pid int, now time.Time) {
	store := ledger.New(workspace)
	rec, err := store.Load(runID)
	if err != nil {
		return
	}
	switch rec.Status {
	case ledger.StatusPlanned, ledger.StatusDispatched, ledger.StatusAcknowledged, ledger.StatusRunning:
	default:
		return
	}
	rec.Status = ledger.StatusPartial
	rec.Error = appendErr(fmt.Sprintf("crashed: the run's process (pid %d) died mid-run (killed, or the machine stopped) and the next run reclaimed its lock; replay unsafe, check its writes and re-run it by hand", pid), rec.Error)
	rec.SkillSuccess = ledger.Bool(false)
	rec.Notify = ledger.NotifySkipped
	rec.ScoreStatus = ledger.ScoreSkipped
	if rec.Publish == ledger.PublishPending {
		rec.Publish = ledger.PublishSkipped
	}
	rec.CompletedAt = &now
	if err := store.Save(rec); err != nil {
		return
	}
	_ = store.TouchCron(rec.Skill, rec)
	fmt.Fprintf(os.Stderr, "aeon: run %s (pid %d) died mid-run; marked it partial\n", runID, pid)
}

func revertCrashed(workspace, dir string, base *snapManifest, allow []string, cutoff time.Time) (viol, kept []string, err error) {
	now, err := scope.TakeIndexed(workspace, base.Before)
	if err != nil {
		return nil, nil, err
	}
	changes := scope.Diff(base.Before.Snap, now.Snap, allow)
	// A deletion cannot be dated, so it is restored as before.
	for i, c := range changes {
		if c.Allowed || c.Kind == "deleted" || cutoff.IsZero() {
			continue
		}
		if t, ok := changeTime(filepath.Join(workspace, c.Path)); ok && t.After(cutoff) {
			changes[i].Allowed = true
			kept = append(kept, c.Kind+":"+c.Path)
		}
	}
	viol = scope.Violations(changes)
	if len(viol) == 0 {
		return nil, kept, nil
	}
	backup := scope.OpenVault(snapVault(dir), base.Before.Snap)
	err = scope.RevertWithOptions(workspace, backup, base.Before.Snap, changes, scope.RevertOptions{
		Quarantine: filepath.Join(workspace, ".aeon", base.RunID, "reverted"),
	})
	return viol, kept, err
}

func noteCrashRevert(workspace, runID string, viol, kept []string, revertErr error) {
	store := ledger.New(workspace)
	rec, err := store.Load(runID)
	if err != nil {
		return
	}
	if len(viol) > 0 {
		rec.ScopeViolations = append(rec.ScopeViolations, viol...)
		rec.ScopeOK = ledger.Bool(false)
	}
	if len(kept) > 0 {
		rec.Error = appendErr(rec.Error, "crash recovery kept changes made after the run died: "+strings.Join(kept, ", "))
	}
	if revertErr != nil {
		rec.Error = appendErr(rec.Error, "crash recovery: "+revertErr.Error())
	}
	_ = store.Save(rec)
}

// staleScratchPrefixes are the per-run temp entries the engine makes under
// os.TempDir(). A run removes its own on return; a killed one leaves them
// (backup copies, cloned scan targets, credential configs).
var staleScratchPrefixes = []string{
	"aeon-snap-", "aeon-pin-", "aeon-scan-", "aeon-gh-", "aeon-mcp-",
	"aeon-cu-", "aeon-agents-", "aeon-unpublished-", "aeon-cfg-",
	"aeon-merge-", "aeon-pack-", "aeon-verify-", "aeon-src-",
}

// staleScratchAge is how old such an entry must be to be swept: far past the
// watchdog's hard cap on a run, so no live run on this machine still uses it.
const staleScratchAge = 24 * time.Hour

// sweepStaleScratch removes temp entries killed runs left behind, and the
// snapshot state of workspaces that no longer exist. Both are machine wide, so
// it runs at most once an hour per machine (one stamp beside the workspaces'
// state dirs), and it never makes a state dir for a workspace that has none.
func sweepStaleScratch(workspace string, now time.Time) {
	dir, err := snapStateDir(workspace)
	if err != nil {
		return
	}
	parent := filepath.Dir(dir)
	stamp := filepath.Join(parent, ".swept")
	if info, err := os.Stat(stamp); err == nil && now.Sub(info.ModTime()) < time.Hour {
		return
	}
	if os.MkdirAll(parent, 0o700) != nil || ledger.WriteFileAtomic(stamp, nil, 0o600) != nil {
		return
	}
	tmp := os.TempDir()
	if ents, err := os.ReadDir(tmp); err == nil {
		for _, e := range ents {
			if !hasAnyPrefix(e.Name(), staleScratchPrefixes) {
				continue
			}
			if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > staleScratchAge {
				_ = os.RemoveAll(filepath.Join(tmp, e.Name()))
			}
		}
	}
	if ents, err := os.ReadDir(parent); err == nil {
		for _, e := range ents {
			other := filepath.Join(parent, e.Name())
			if !e.IsDir() || other == dir {
				continue
			}
			raw, err := os.ReadFile(snapWorkspaceFile(other))
			if err != nil {
				continue
			}
			if _, err := os.Stat(strings.TrimSpace(string(raw))); os.IsNotExist(err) {
				_ = os.RemoveAll(other)
			}
		}
	}
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
