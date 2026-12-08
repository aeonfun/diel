package runner

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/aeonfun/aeon-next/internal/omp"
)

// treeRecordMax bounds what is read from a tree record, and treeRecordRows how
// many members it may name: the engine writes one row per process omp's tree
// holds right now, which stays far below both.
const (
	treeRecordMax  = 1 << 20
	treeRecordRows = 4096
)

// treeRecordPath is where the omp tree of the process holding the workspace run
// lock is kept, beside the holder record and for the same reason: it is under
// EnvRoot, which a sandboxed run can neither read nor write, so a run cannot
// name a process group for the engine to kill.
func treeRecordPath(workspace string) (string, error) {
	p, err := holderRecordPath(workspace)
	if err != nil {
		return "", err
	}
	return p + ".tree", nil
}

// treeRecorder keeps the omp trees of one lock acquisition on disk while they
// run. omp, its tool groups and any job it backgrounded outlive the engine
// process when it is killed, and the tracker that knows them lives in that
// process; this copy is what a later reclaim or the watchdog reads to find them.
type treeRecorder struct {
	workspace string
	token     string
	dev, ino  uint64

	mu    sync.Mutex
	trees map[int][]omp.Member
}

func newTreeRecorder(workspace string, held *os.File, token string) *treeRecorder {
	fi, err := held.Stat()
	if err != nil {
		return nil
	}
	dev, ino, ok := dirIdentity(fi)
	if !ok {
		return nil
	}
	return &treeRecorder{workspace: workspace, token: token, dev: dev, ino: ino, trees: map[int][]omp.Member{}}
}

// sink is the omp.TreeSink: it stores omp's tree, or drops it when members is
// nil, and rewrites the record. A failed write only costs the crash cover for
// this run, so it never fails the run.
func (r *treeRecorder) sink(root int, members []omp.Member) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if members == nil {
		delete(r.trees, root)
	} else {
		r.trees[root] = members
	}
	_ = r.writeLocked()
}

func (r *treeRecorder) writeLocked() error {
	path, err := treeRecordPath(r.workspace)
	if err != nil {
		return err
	}
	var all []omp.Member
	for _, ms := range r.trees {
		all = append(all, ms...)
	}
	if len(all) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].PGID != all[j].PGID {
			return all[i].PGID < all[j].PGID
		}
		return all[i].PID < all[j].PID
	})
	var b strings.Builder
	fmt.Fprintf(&b, "token=%s\ndev=%d\nino=%d\n", r.token, r.dev, r.ino)
	for _, m := range all {
		root := 0
		if m.Root {
			root = 1
		}
		fmt.Fprintf(&b, "m=%d %d %d %s\n", m.PGID, m.PID, root, m.Start)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tree-*")
	if err != nil {
		return err
	}
	_, err = f.WriteString(b.String())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

type treeRecord struct {
	token    string
	dev, ino uint64
	members  []omp.Member
}

// readTreeRecord reads the workspace's tree record. ok is false when there is
// none, or it is unreadable or incomplete.
func readTreeRecord(workspace string) (treeRecord, bool) {
	path, err := treeRecordPath(workspace)
	if err != nil {
		return treeRecord{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return treeRecord{}, false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return treeRecord{}, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, treeRecordMax))
	if err != nil {
		return treeRecord{}, false
	}
	var rec treeRecord
	for _, line := range strings.Split(string(raw), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch k {
		case "token":
			rec.token = strings.TrimSpace(v)
		case "dev":
			rec.dev, _ = strconv.ParseUint(strings.TrimSpace(v), 10, 64)
		case "ino":
			rec.ino, _ = strconv.ParseUint(strings.TrimSpace(v), 10, 64)
		case "m":
			// Rows past the cap are dropped rather than the whole record: a
			// partial reap beats none.
			if len(rec.members) >= treeRecordRows {
				continue
			}
			// The start time holds spaces, so it is the last field.
			parts := strings.SplitN(v, " ", 4)
			if len(parts) != 4 {
				continue
			}
			pgid, e1 := strconv.Atoi(parts[0])
			pid, e2 := strconv.Atoi(parts[1])
			if e1 != nil || e2 != nil || pgid <= 1 || pid <= 1 || parts[3] == "" || (parts[2] != "0" && parts[2] != "1") {
				continue
			}
			rec.members = append(rec.members, omp.Member{PGID: pgid, PID: pid, Root: parts[2] == "1", Start: parts[3]})
		}
	}
	if rec.token == "" || rec.ino == 0 || len(rec.members) == 0 {
		return treeRecord{}, false
	}
	return rec, true
}

// removeTreeRecord removes the workspace's tree record while it is still the
// one for token.
func removeTreeRecord(workspace, token string) {
	if token == "" {
		return
	}
	rec, ok := readTreeRecord(workspace)
	if !ok || rec.token != token {
		return
	}
	if path, err := treeRecordPath(workspace); err == nil {
		_ = os.Remove(path)
	}
}

// reapRecordedTree kills what the lock judged here left running: the omp tree
// the engine recorded for that very lock (same owner token, same run.lock
// directory), then drops the record. A record left by another lock names
// nothing of this one and is ignored. It returns the groups it signalled.
func reapRecordedTree(workspace, token string, judgedDir os.FileInfo) []int {
	if token == "" {
		return nil
	}
	rec, ok := readTreeRecord(workspace)
	if !ok || rec.token != token {
		return nil
	}
	dev, ino, ok := dirIdentity(judgedDir)
	if !ok || rec.dev != dev || rec.ino != ino {
		return nil
	}
	groups := omp.ReapMembers(rec.members)
	removeTreeRecord(workspace, token)
	return groups
}

// holderGone reports whether the engine's own record of a lock holder names a
// process that no longer runs: not alive, or alive with another start time (its
// pid went to a later process). Anything it cannot tell counts as still alive,
// so the tree of a holder that may be running is never touched.
func holderGone(rec holderRecord) bool {
	if !processAlive(rec.pid) {
		return true
	}
	now, err := processStartToken(rec.pid)
	return err == nil && rec.started != "" && now != rec.started
}

// reapDeadHolderTree is the reclaim step: before a dead holder's run.lock is
// taken over, kill the omp tree it left behind, so the next run does not start
// beside it. Only a holder the engine's record shows gone is acted on. It
// returns how many process groups it ended.
func reapDeadHolderTree(workspace, lockPath string) int {
	dir, err := openLockDir(lockPath)
	if err != nil {
		return 0
	}
	defer dir.Close()
	st, err := dir.Stat()
	if err != nil {
		return 0
	}
	token := readLockOwnerAt(dir)
	rec, ok := trustedHolder(workspace, token, st)
	if !ok || !holderGone(rec) {
		return 0
	}
	return len(reapRecordedTree(workspace, token, st))
}

// orphanReapNote is the line the acquire path prints when it ended what a dead
// holder left running, or "" when it ended nothing.
func orphanReapNote(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("aeon: ended %d orphaned omp group(s) left by the previous run\n", n)
}
