package omp

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// fakeOMPHelperEnv switches the test binary into a fake omp. The shell stub
// answers --version and execs the test binary, so the fake keeps the pid Exec
// started, and it can put a child in a process group of its own the way omp
// runs a bash tool call without depending on the shell's job control.
const fakeOMPHelperEnv = "AEON_FAKE_OMP_HELPER"

// TestFakeOMPHelper is not a test: it is the fake omp's body. It starts
// `sleep $FAKE_SLEEP` (in a new group, or in $FAKE_JOIN_PGID when set), writes
// its pid to $FAKE_CHILD, prints a final event and exits normally while the
// child is still running, holding on for $FAKE_HOLD first.
func TestFakeOMPHelper(t *testing.T) {
	if os.Getenv(fakeOMPHelperEnv) != "1" {
		return
	}
	child := exec.Command("sleep", os.Getenv("FAKE_SLEEP"))
	attr := &syscall.SysProcAttr{Setpgid: true}
	if g, err := strconv.Atoi(os.Getenv("FAKE_JOIN_PGID")); err == nil {
		attr.Pgid = g
	}
	child.SysProcAttr = attr
	if err := child.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
	}
	_ = os.WriteFile(os.Getenv("FAKE_CHILD"), []byte(strconv.Itoa(child.Process.Pid)), 0o644)
	fmt.Println(`{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"done"}]}]}`)
	hold, _ := time.ParseDuration(os.Getenv("FAKE_HOLD"))
	time.Sleep(hold)
	os.Exit(0)
}

type fakeRun struct {
	child int
	err   error
}

// runHelperOMP runs Exec against the fake omp and returns the pid of the child
// it left running. extra is appended to the fake's environment.
func runHelperOMP(t *testing.T, sleep string, extra ...string) fakeRun {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("process groups and ps as used here are darwin and linux")
	}
	if _, err := exec.LookPath("ps"); err != nil {
		t.Skip("no ps")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "omp")
	stub := "#!/bin/sh\n" +
		"[ \"$1\" = \"--version\" ] && { echo fake-omp 1.0.0; exit 0; }\n" +
		"exec \"" + self + "\" -test.run='^TestFakeOMPHelper$'\n"
	if err := os.WriteFile(bin, []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	// Pin the fake over any omp cached on this machine.
	t.Setenv(PathEnv, bin)
	childFile := filepath.Join(dir, "child")
	env := append([]string{
		fakeOMPHelperEnv + "=1",
		"FAKE_SLEEP=" + sleep,
		"FAKE_CHILD=" + childFile,
		"FAKE_HOLD=1500ms",
	}, extra...)
	_, runErr := Exec{}.Run(context.Background(), Request{Binary: bin, Workspace: dir, Prompt: "go", ExtraEnv: env})
	b, err := os.ReadFile(childFile)
	if err != nil {
		t.Fatalf("fake omp never started its child: %v (run: %v)", err, runErr)
	}
	child, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if child <= 1 {
		t.Fatalf("bad child pid %q", b)
	}
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	return fakeRun{child: child, err: runErr}
}

// alive reports whether pid is a running process (not a zombie awaiting its
// parent, which ps shows with state Z).
func alive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	return err == nil && !strings.HasPrefix(strings.TrimSpace(string(out)), "Z")
}

func gone(pid int, within time.Duration) bool {
	for deadline := time.Now().Add(within); ; {
		if !alive(pid) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// startForeignGroup starts a sleep in a process group of its own that has
// nothing to do with omp, standing in for any other process on the machine.
func startForeignGroup(t *testing.T, sleep string) int {
	t.Helper()
	cmd := exec.Command("sleep", sleep)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid
}

// omp exits normally while a tool job it started in a process group of its own
// is still running. The job must not outlive the run (issue #237): once omp is
// gone the job is reparented, so it is only reachable through the group
// recorded while omp was alive. An unrelated group must be left alone.
func TestExecReapsToolGroupAfterNormalExit(t *testing.T) {
	foreign := startForeignGroup(t, "7232")
	r := runHelperOMP(t, "7231")
	if r.err != nil {
		t.Fatalf("fake omp run failed: %v", r.err)
	}
	if g, err := syscall.Getpgid(r.child); err == nil && g != r.child {
		t.Fatalf("fake omp's child is in group %d, want a group of its own", g)
	}
	if !gone(r.child, 3*time.Second) {
		t.Fatal("the tool job in its own process group outlived the omp run")
	}
	if !alive(foreign) {
		t.Fatal("an unrelated process group was killed by the reap")
	}
}

// A tool that joins a group omp's tree did not create does not make that group
// a target: the reap would otherwise kill whatever else runs in it.
func TestExecReapLeavesJoinedForeignGroup(t *testing.T) {
	foreign := startForeignGroup(t, "7234")
	r := runHelperOMP(t, "7233", "FAKE_JOIN_PGID="+strconv.Itoa(foreign))
	if r.err != nil {
		t.Fatalf("fake omp run failed: %v", r.err)
	}
	time.Sleep(200 * time.Millisecond)
	if !alive(foreign) {
		t.Fatal("a group omp's tree only joined was killed by the reap")
	}
	if g, err := syscall.Getpgid(r.child); err != nil || g != foreign {
		t.Fatalf("setup: fake omp's child is in group %d (%v), want the foreign group %d", g, err, foreign)
	}
}

// A recorded group is killed only while a recorded member, same pid and same
// start time, is still in it; a process that merely holds a recorded pid now
// (pid reuse) does not qualify.
func TestTrackerGroupsNeedRecordedMember(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("darwin and linux only")
	}
	pid := startForeignGroup(t, "7235")
	procs, err := psSnapshot()
	if err != nil {
		t.Skip("no ps")
	}
	var start string
	for _, p := range procs {
		if p.pid == pid {
			start = p.start
		}
	}
	if start == "" {
		t.Fatal("ps did not list the process just started")
	}

	tr := newGroupTracker()
	tr.members[pid] = map[int]string{pid: "Thu Jan  1 00:00:00 1970"}
	if g := tr.Groups(); len(g) != 0 {
		t.Fatalf("a member with another start time matched: %v", g)
	}
	tr.members[pid] = map[int]string{pid + 1: start}
	if g := tr.Groups(); len(g) != 0 {
		t.Fatalf("a group with no recorded member left matched: %v", g)
	}
	tr.members[pid] = map[int]string{pid: start}
	if g := tr.Groups(); len(g) != 1 || g[0] != pid {
		t.Fatalf("the recorded member's group = %v, want [%d]", g, pid)
	}
	if !alive(pid) {
		t.Fatal("Groups must only report, never kill")
	}
}

func psStart(t *testing.T, pid int) string {
	t.Helper()
	procs, err := psSnapshot()
	if err != nil {
		t.Skip("no ps")
	}
	for _, p := range procs {
		if p.pid == pid {
			return p.start
		}
	}
	t.Fatalf("ps did not list pid %d", pid)
	return ""
}

// The tracker hands its tree to the sink while omp runs, with omp's own group
// and the tool group, and tells the sink the tree is gone once the run is over.
func TestExecPublishesItsTreeThenDropsIt(t *testing.T) {
	var mu sync.Mutex
	var last map[int][]Member
	dropped := map[int]bool{}
	clear := SetTreeSink(func(root int, ms []Member) {
		mu.Lock()
		defer mu.Unlock()
		if ms == nil {
			dropped[root] = true
			return
		}
		if last == nil {
			last = map[int][]Member{}
		}
		last[root] = ms
	})
	defer clear()
	r := runHelperOMP(t, "7236")
	if r.err != nil {
		t.Fatalf("fake omp run failed: %v", r.err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(last) != 1 {
		t.Fatalf("published trees %v, want one omp tree", last)
	}
	for root, ms := range last {
		var ownGroup, toolGroup bool
		for _, m := range ms {
			if m.PGID == root && m.PID == root {
				ownGroup = true
			}
			if m.PGID == r.child && m.PID == r.child {
				toolGroup = true
			}
			if m.Start == "" {
				t.Errorf("member %+v has no start time", m)
			}
		}
		if !ownGroup || !toolGroup {
			t.Errorf("tree %+v misses omp's own group (%v) or the tool group (%v)", ms, ownGroup, toolGroup)
		}
		if !dropped[root] {
			t.Error("the tree was not dropped once the run ended")
		}
	}
}

// ReapMembers ends a recorded group left behind by a dead run, and returns once
// its members are gone.
func TestReapMembersKillsRecordedGroups(t *testing.T) {
	t.Parallel()
	a := startForeignGroup(t, "7237")
	b := startForeignGroup(t, "7238")
	got := ReapMembers([]Member{
		{PGID: a, PID: a, Start: psStart(t, a)},
		{PGID: b, PID: b, Start: psStart(t, b)},
	})
	if len(got) != 2 {
		t.Fatalf("signalled groups %v, want both", got)
	}
	if !gone(a, 3*time.Second) || !gone(b, 3*time.Second) {
		t.Fatal("a recorded group outlived the reap")
	}
}

// A recorded group is signalled only while a recorded member, same pid and same
// start, is in it. A pid that now belongs to another process, a group with no
// recorded member left, init's group and the caller's own are all left alone.
func TestReapMembersLeavesWhatItCannotProve(t *testing.T) {
	t.Parallel()
	victim := startForeignGroup(t, "7239")
	start := psStart(t, victim)
	got := ReapMembers([]Member{
		{PGID: victim, PID: victim, Start: "Thu Jan  1 00:00:00 1970"},
		{PGID: victim, PID: victim + 1, Start: start},
		{PGID: 1, PID: 1, Start: psStart(t, 1)},
		{PGID: syscall.Getpgrp(), PID: os.Getpid(), Start: psStart(t, os.Getpid())},
	})
	if len(got) != 0 {
		t.Fatalf("signalled %v on records that prove nothing", got)
	}
	time.Sleep(100 * time.Millisecond)
	if !alive(victim) {
		t.Fatal("an unproven group was killed")
	}
}

// treeWatch collects what the tracker publishes for one omp tree.
type treeWatch struct {
	mu       sync.Mutex
	maxRows  int
	rows     []int
	last     []Member
	everPIDs map[int]bool
}

func watchTree(t *testing.T) *treeWatch {
	w := &treeWatch{everPIDs: map[int]bool{}}
	clear := SetTreeSink(func(_ int, ms []Member) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.rows = append(w.rows, len(ms))
		w.last = ms
		if len(ms) > w.maxRows {
			w.maxRows = len(ms)
		}
		for _, m := range ms {
			w.everPIDs[m.PID] = true
		}
	})
	t.Cleanup(clear)
	return w
}

func fastTracker(t *testing.T) {
	oldEvery, oldGap := trackEvery, trackMinGap
	trackEvery, trackMinGap = 20*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { trackEvery, trackMinGap = oldEvery, oldGap })
}

// startTrackedRoot starts script as the stand-in for omp, a child of this
// process leading a group of its own, and tracks it until it exits.
func startTrackedRoot(t *testing.T, script string) *groupTracker {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("darwin and linux only")
	}
	cmd := exec.Command("sh", "-c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	tr := newGroupTracker()
	tr.Start(cmd.Process.Pid)
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() { <-done; tr.Stop() })
	<-done
	return tr
}

// A root that spawns one short-lived child after another never holds more than
// a couple of processes at once. The tree published for it must say so: every
// process ever sampled used to stay in the record, which grew without bound
// and was refused whole once the reader's row cap was passed.
func TestTrackerPublishesOnlyLiveProcesses(t *testing.T) {
	fastTracker(t)
	w := watchTree(t)
	startTrackedRoot(t, `i=0; while [ $i -lt 120 ]; do sleep 0.03; i=$((i+1)); done`)
	w.mu.Lock()
	defer w.mu.Unlock()
	t.Logf("distinct processes seen: %d, most rows in one published tree: %d", len(w.everPIDs), w.maxRows)
	if len(w.everPIDs) < 20 {
		t.Fatalf("only %d processes were ever published; the run did not exercise the tracker", len(w.everPIDs))
	}
	if w.maxRows > 6 {
		t.Fatalf("a tree of at most 2 live processes was published with %d rows", w.maxRows)
	}
}

// The published tree shrinks again when children exit, so a removal is
// published as well as an addition.
func TestTrackerPublishesWhenProcessesExit(t *testing.T) {
	fastTracker(t)
	w := watchTree(t)
	startTrackedRoot(t, `sleep 0.4 & sleep 0.4 & sleep 0.4 & sleep 1.5`)
	w.mu.Lock()
	defer w.mu.Unlock()
	peak, shrunk := 0, false
	for _, n := range w.rows {
		if n > peak {
			peak = n
		}
		if peak >= 4 && n <= 2 {
			shrunk = true
		}
	}
	if !shrunk {
		t.Fatalf("published row counts %v never fell back after the children exited", w.rows)
	}
}

// A group whose leader exited while a member lives on stays tracked: the leader
// no longer leads from a descendant, but the member was recorded while it did.
func TestTrackerKeepsAGroupWhoseLeaderExited(t *testing.T) {
	if _, err := exec.LookPath("perl"); err != nil {
		t.Skip("no perl")
	}
	fastTracker(t)
	w := watchTree(t)
	root := startTrackedRoot(t, `perl -e 'if (!fork) { setpgrp(0, 0); if (!fork) { exec("sleep", "3") } select(undef, undef, undef, 0.3); exit 0 } wait'; sleep 1.2`)
	w.mu.Lock()
	defer w.mu.Unlock()
	var orphaned bool
	for _, m := range w.last {
		if m.PGID != root.root && m.PGID != m.PID {
			orphaned = true
		}
	}
	if !orphaned {
		t.Fatalf("final tree %+v lost the group whose leader exited (rows %v)", w.last, w.rows)
	}
}

// ps prints lstart in local time; two processes with different TZ must still
// read the same string for the same process.
func TestPsSnapshotStartIsZoneIndependent(t *testing.T) {
	pid := startForeignGroup(t, "7251")
	t.Setenv("TZ", "UTC")
	utc := psStart(t, pid)
	t.Setenv("TZ", "Asia/Tokyo")
	tokyo := psStart(t, pid)
	if utc != tokyo {
		t.Fatalf("start time reads %q under UTC and %q under Asia/Tokyo", utc, tokyo)
	}
}

// Clearing a sink puts back the one it replaced, so nested holders in one
// process keep the outer one's crash cover.
func TestSetTreeSinkRestoresThePreviousSink(t *testing.T) {
	t.Parallel()
	var got []string
	mk := func(name string) TreeSink {
		return func(int, []Member) { got = append(got, name) }
	}
	clearA := SetTreeSink(mk("A"))
	clearB := SetTreeSink(mk("B"))
	publishTree(1, nil)
	clearB()
	publishTree(1, nil)
	clearA()
	publishTree(1, nil)
	if want := []string{"B", "A"}; len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("sinks that received a publish = %v, want %v (and none after both are cleared)", got, want)
	}
}

// omp's own group is signalled before its tool groups, so omp cannot react to
// a tool group dying by starting more work between the kills.
func TestReapMembersSignalsTheRootGroupFirst(t *testing.T) {
	t.Parallel()
	tool := startForeignGroup(t, "7252")
	root := startForeignGroup(t, "7253")
	got := ReapMembers([]Member{
		{PGID: tool, PID: tool, Start: psStart(t, tool)},
		{PGID: root, PID: root, Start: psStart(t, root), Root: true},
	})
	if len(got) != 2 || got[0] != root || got[1] != tool {
		t.Fatalf("groups signalled in order %v, want root %d then tool %d", got, root, tool)
	}
	if !gone(tool, 3*time.Second) || !gone(root, 3*time.Second) {
		t.Fatal("a recorded group outlived the reap")
	}
}

func TestRootGroupFirstKeepsTheRestInOrder(t *testing.T) {
	t.Parallel()
	got := rootGroupFirst([]int{5, 9, 7, 3}, map[int]bool{7: true})
	want := []int{7, 5, 9, 3}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}
