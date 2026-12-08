package omp

import (
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// killTree SIGKILLs every process group omp's descendants run in, then omp's
// own. omp starts each bash tool call in a group of its own, so killing omp's
// group alone leaves a running tool command behind that keeps writing after
// the run was stopped. The tree is read before anything is killed: once omp
// dies its children are reparented and can no longer be found from it.
func killTree(pid int) error {
	for _, g := range descendantGroups(pid) {
		_ = syscall.Kill(-g, syscall.SIGKILL)
	}
	return syscall.Kill(-pid, syscall.SIGKILL)
}

// KillTree SIGKILLs a running process started in a group of its own, every
// process group its descendants run in, and its own group. The MCP proxies
// end a backend server this way, so a browser it launched in a session of its
// own goes with it. Call it while pid is still running: once it exits, its
// children are reparented and the walk no longer finds them.
func KillTree(pid int) error {
	return killTree(pid)
}

// proc is one row of a `ps` snapshot. start is the process start time as ps
// prints it (lstart), kept opaque: it is only compared with a later snapshot
// from the same host, to tell a process from a later one that reused its pid.
type proc struct {
	pid, ppid, pgid int
	start           string
}

// psSnapshot lists every process with its parent, group and start time.
func psSnapshot() ([]proc, error) {
	cmd := exec.Command("ps", "-A", "-o", "pid=,ppid=,pgid=,lstart=")
	// One fixed locale and zone, so two snapshots print a start time the same
	// way: lstart is local time, and a holder under launchd and a reaper in a
	// shell with TZ exported would otherwise record and read different strings.
	cmd.Env = append(HelperEnv(), "LC_ALL=C", "TZ=UTC")
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var procs []proc
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		p, e1 := strconv.Atoi(f[0])
		pp, e2 := strconv.Atoi(f[1])
		g, e3 := strconv.Atoi(f[2])
		if e1 != nil || e2 != nil || e3 != nil {
			continue
		}
		procs = append(procs, proc{pid: p, ppid: pp, pgid: g, start: strings.Join(f[3:], " ")})
	}
	return procs, nil
}

// descendants returns every process below pid in the snapshot, pid excluded.
func descendants(procs []proc, pid int) []proc {
	children := map[int][]proc{}
	for _, p := range procs {
		children[p.ppid] = append(children[p.ppid], p)
	}
	visited := map[int]bool{pid: true}
	var out []proc
	queue := append([]proc(nil), children[pid]...)
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		if visited[p.pid] {
			continue
		}
		visited[p.pid] = true
		out = append(out, p)
		queue = append(queue, children[p.pid]...)
	}
	return out
}

// foreignGroup reports whether g is a group killTree and the reaper may signal
// on omp's behalf: not init's or the kernel's, not omp's own (handled last and
// separately), and never the group Aeon Next itself runs in.
func foreignGroup(g, root int) bool {
	return g > 1 && g != root && g != syscall.Getpgrp()
}

// descendantGroups returns the process groups of pid's descendants other than
// pid's own, from one `ps` snapshot. Without ps it returns nil, and killTree
// falls back to killing omp's group alone.
func descendantGroups(pid int) []int {
	procs, err := psSnapshot()
	if err != nil {
		return nil
	}
	seen := map[int]bool{}
	var groups []int
	for _, p := range descendants(procs, pid) {
		if g := p.pgid; foreignGroup(g, pid) && !seen[g] {
			seen[g] = true
			groups = append(groups, g)
		}
	}
	return groups
}

// How often the group tracker reads the process table while omp runs: at least
// every trackEvery, and at most every trackMinGap. omp's stdout pokes it in
// between, so a tool job started just before omp's last events is still seen.
var (
	trackEvery  = 2 * time.Second
	trackMinGap = 500 * time.Millisecond
)

// groupTracker records, while omp is alive, the process groups its tool
// commands run in, so reapProcessGroup can kill them after omp exits (issue
// #237). A walk from omp's pid only works while omp lives: once it exits its
// children are reparented (to init, launchd or a subreaper) and nothing leads
// from omp to them anymore, so a job omp backgrounded in a group of its own
// used to outlive the run.
//
// Safety, since these groups are killed after omp is gone:
//   - A group is recorded only when its leader (the process whose pid is the
//     pgid) is a descendant of omp, so every recorded group was created by
//     omp's tree. A tool that joined some pre-existing group does not make
//     that group a target.
//   - Each member is recorded with its start time. After omp exits a group is
//     killed only if a recorded member, same pid and same start, is still in
//     it. A group id is not reused while the group has a member, so that group
//     is the one omp's tree made, not a later one that took the same number.
//   - omp's pid is walked only while it is still Aeon Next's child with the
//     start time first seen, so a sample taken after omp was reaped cannot
//     walk from an unrelated process that reused the pid.
//   - foreignGroup applies throughout: never init's group, omp's or Aeon Next's.
//
// The record holds only processes present in the latest snapshot. A process
// that exited can never qualify for a reap, and a long run that spawns
// short-lived children would otherwise grow the record past what the reader
// accepts.
type groupTracker struct {
	root    int
	rootAt  string // omp's start time, from the first sample that saw it
	poke    chan struct{}
	stop    chan struct{}
	done    chan struct{}
	mu      sync.Mutex
	members map[int]map[int]string // pgid -> member pid -> start
}

func newGroupTracker() *groupTracker {
	return &groupTracker{
		poke:    make(chan struct{}, 1),
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
		members: map[int]map[int]string{},
	}
}

// Write pokes the tracker. It sits on omp's stdout, so each event omp prints
// prompts a fresh look at its tree.
func (t *groupTracker) Write(p []byte) (int, error) {
	t.Poke()
	return len(p), nil
}

// Poke asks for a sample soon, without blocking.
func (t *groupTracker) Poke() {
	select {
	case t.poke <- struct{}{}:
	default:
	}
}

// Start begins sampling the tree under root, omp's pid.
func (t *groupTracker) Start(root int) {
	t.root = root
	go t.loop()
}

// finish tells the tree sink this tracker's tree is done: omp has exited and
// its groups were reaped, so there is nothing left for a later reclaim to find.
func (t *groupTracker) finish() {
	if t.root != 0 {
		publishTree(t.root, nil)
	}
}

// Stop ends sampling and waits out a sample in progress. Safe without Start.
func (t *groupTracker) Stop() {
	select {
	case <-t.stop:
		return
	default:
	}
	close(t.stop)
	if t.root != 0 {
		<-t.done
	}
}

func (t *groupTracker) loop() {
	defer close(t.done)
	t.sample()
	for {
		select {
		case <-t.stop:
			return
		case <-t.poke:
		case <-time.After(trackEvery):
		}
		t.sample()
		select {
		case <-t.stop:
			return
		case <-time.After(trackMinGap):
		}
	}
}

// sample records every group led by one of omp's descendants, with all of its
// current members.
func (t *groupTracker) sample() {
	procs, err := psSnapshot()
	if err != nil {
		return
	}
	var root *proc
	for i := range procs {
		if procs[i].pid == t.root {
			root = &procs[i]
			break
		}
	}
	if root == nil || root.ppid != os.Getpid() {
		return
	}
	if t.rootAt == "" {
		t.rootAt = root.start
	} else if root.start != t.rootAt {
		return
	}
	desc := map[int]bool{}
	for _, p := range descendants(procs, t.root) {
		desc[p.pid] = true
	}
	t.mu.Lock()
	live := map[int]map[int]string{}
	for _, p := range procs {
		g := p.pgid
		// A group whose leader has exited is no longer led by a descendant, so
		// one already recorded stays tracked through the members seen before and
		// any new descendant of omp. A stranger that took over the group id
		// qualifies on neither.
		known := t.members[g] != nil && (t.members[g][p.pid] == p.start || desc[p.pid])
		if !(desc[g] && foreignGroup(g, t.root)) && g != t.root && !known {
			continue
		}
		if live[g] == nil {
			live[g] = map[int]string{}
		}
		live[g][p.pid] = p.start
	}
	changed := !sameMembers(t.members, live)
	t.members = live
	var snap []Member
	if changed {
		snap = t.snapshotLocked()
	}
	t.mu.Unlock()
	if changed {
		publishTree(t.root, snap)
	}
}

func sameMembers(a, b map[int]map[int]string) bool {
	if len(a) != len(b) {
		return false
	}
	for g, ms := range a {
		if len(ms) != len(b[g]) {
			return false
		}
		for pid, start := range ms {
			if s, ok := b[g][pid]; !ok || s != start {
				return false
			}
		}
	}
	return true
}

// Groups returns, from a fresh snapshot, the recorded groups that still hold a
// recorded member. Call it once omp has exited and Stop has returned.
func (t *groupTracker) Groups() []int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.members) == 0 {
		return nil
	}
	procs, err := psSnapshot()
	if err != nil {
		return nil
	}
	seen := map[int]bool{}
	var groups []int
	for _, p := range procs {
		start, ok := t.members[p.pgid][p.pid]
		if !ok || start != p.start || seen[p.pgid] || !foreignGroup(p.pgid, t.root) {
			continue
		}
		seen[p.pgid] = true
		groups = append(groups, p.pgid)
	}
	return groups
}

// Member is one process of an omp tree as the tracker saw it: the group it ran
// in, its pid, and its start time as ps prints it. The start time is what tells
// the recorded process from a later one that reused its pid. Root marks the
// members of omp's own group, which a reap ends before the tool groups.
type Member struct {
	PGID, PID int
	Start     string
	Root      bool
}

// TreeSink receives omp's tree whenever its set of live members changes, with
// the pid of omp it belongs to. A nil members slice means that omp's tree is
// finished and its record can be dropped.
type TreeSink func(root int, members []Member)

var treeSink atomic.Pointer[TreeSink]

// SetTreeSink installs where the tracker publishes omp trees, and returns a
// function that puts the previous sink back, so a nested acquire in the same
// process does not drop the outer one's crash cover. The runner uses it to keep the tree of a live
// run somewhere a crash cannot erase, because the tracker's own copy lives in
// the process that dies.
func SetTreeSink(f TreeSink) (clear func()) {
	prev := treeSink.Swap(&f)
	return func() { treeSink.CompareAndSwap(&f, prev) }
}

func publishTree(root int, members []Member) {
	if f := treeSink.Load(); f != nil && *f != nil {
		(*f)(root, members)
	}
}

func (t *groupTracker) snapshotLocked() []Member {
	var out []Member
	for g, ms := range t.members {
		for pid, start := range ms {
			out = append(out, Member{PGID: g, PID: pid, Start: start, Root: g == t.root})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PGID != out[j].PGID {
			return out[i].PGID < out[j].PGID
		}
		return out[i].PID < out[j].PID
	})
	return out
}

// reapWait bounds how long ReapMembers waits for killed processes to go.
var reapWait = 2 * time.Second

// ReapMembers SIGKILLs the process groups of a recorded omp tree that a dead
// run left behind, and returns the groups it signalled. It signals a group only
// while a recorded member of it, same pid and same start time, is still in it.
// A group id is not reused while the group has a member, so that group is the
// one the tree made and not a later one that took the number. Init's group and
// the caller's own are never signalled. It then waits briefly for the recorded
// members to exit, so a caller that goes on to start a new run does not start
// beside the old one.
func ReapMembers(members []Member) []int {
	if len(members) == 0 {
		return nil
	}
	procs, err := psSnapshot()
	if err != nil {
		return nil
	}
	recorded := map[[2]int]string{}
	rootGroups := map[int]bool{}
	for _, m := range members {
		recorded[[2]int{m.PGID, m.PID}] = m.Start
		if m.Root {
			rootGroups[m.PGID] = true
		}
	}
	seen := map[int]bool{}
	var groups []int
	for _, p := range procs {
		start, ok := recorded[[2]int{p.pgid, p.pid}]
		if !ok || start != p.start || seen[p.pgid] || p.pgid <= 1 || p.pgid == syscall.Getpgrp() {
			continue
		}
		seen[p.pgid] = true
		groups = append(groups, p.pgid)
	}
	groups = rootGroupFirst(groups, rootGroups)
	for _, g := range groups {
		_ = syscall.Kill(-g, syscall.SIGKILL)
	}
	deadline := time.Now().Add(reapWait)
	for len(groups) > 0 && time.Now().Before(deadline) {
		procs, err := psSnapshot()
		if err != nil || !anyRecordedAlive(procs, recorded) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	return groups
}

func anyRecordedAlive(procs []proc, recorded map[[2]int]string) bool {
	for _, p := range procs {
		if start, ok := recorded[[2]int{p.pgid, p.pid}]; ok && start == p.start {
			return true
		}
	}
	return false
}

// rootGroupFirst orders groups so omp's own comes before its tool groups: omp
// left alive could react to a tool group dying, by starting more work, between
// the kills.
func rootGroupFirst(groups []int, root map[int]bool) []int {
	out := make([]int, 0, len(groups))
	for _, g := range groups {
		if root[g] {
			out = append(out, g)
		}
	}
	for _, g := range groups {
		if !root[g] {
			out = append(out, g)
		}
	}
	return out
}
