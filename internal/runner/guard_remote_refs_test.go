package runner

import (
	"os/exec"
	"slices"
	"testing"

	"github.com/aeonfun/aeon-next/internal/gitpub"
)

func remoteGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	c.Env = append(c.Environ(), "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@a", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@a")
	if o, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, o)
	}
}

// The engine decides what is unpublished from refs/remotes/<upstream>..HEAD. A
// run with git can move that ref to HEAD, after which the unpublished-commit
// bundle and the push logic see nothing to carry and a pending record reads as
// published. The guard pins and restores it with the heads and tags.
func TestGuardRestoresRemoteTrackingRefs(t *testing.T) {
	t.Parallel()
	ws := remoteWorkspace(t)
	g := newRunGuard(ws, nil, nil, nil, false)
	if err := g.pin(); err != nil {
		t.Fatal(err)
	}
	remoteGit(t, ws, "update-ref", "refs/remotes/origin/main", "HEAD") // what the run does
	g.restore()

	if ahead, _, _ := gitpub.AheadBehind(ws); ahead != 1 {
		t.Errorf("after the run ahead = %d: the guard let a run make an unpublished commit look published", ahead)
	}
	if !slices.Contains(g.viol, ".git/refs/remotes/origin/main") {
		t.Errorf("moving a remote-tracking ref was not reported: violations %v", g.viol)
	}
}

// remoteWorkspace is a clone of a bare origin with main pushed and one engine
// commit on top that is not published yet.
func remoteWorkspace(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	initBare(t, d+"/remote.git", "-b", "main")
	remoteGit(t, d, "clone", "-q", d+"/remote.git", "ws")
	ws := d + "/ws"
	remoteGit(t, ws, "checkout", "-q", "-b", "main")
	remoteGit(t, ws, "commit", "-q", "--allow-empty", "-m", "base")
	remoteGit(t, ws, "push", "-q", "-u", "origin", "main")
	remoteGit(t, ws, "commit", "-q", "--allow-empty", "-m", "engine commit, not yet published")
	if ahead, _, _ := gitpub.AheadBehind(ws); ahead != 1 {
		t.Fatalf("setup: ahead = %d, want 1", ahead)
	}
	return ws
}

// git 2.48+ creates the symbolic ref refs/remotes/origin/HEAD on a plain fetch
// when it is missing. Deleting it without --no-deref would delete
// refs/remotes/origin/main, the ref it names, after which AheadBehind finds no
// upstream and reports 0 with no error: the unpushed commit reads as published.
func TestGuardRestoreKeepsUpstreamThroughSymbolicRefs(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]func(t *testing.T, ws string){
		"fetch": func(t *testing.T, ws string) {
			remoteGit(t, ws, "fetch", "-q", "origin")
		},
		"set-head": func(t *testing.T, ws string) {
			remoteGit(t, ws, "remote", "set-head", "origin", "main")
		},
		"fetch and set-head": func(t *testing.T, ws string) {
			remoteGit(t, ws, "fetch", "-q", "origin")
			remoteGit(t, ws, "remote", "set-head", "origin", "main")
		},
	} {
		t.Run(name, func(t *testing.T) {
			ws := remoteWorkspace(t)
			main, err := guardGit(ws, "rev-parse", "refs/remotes/origin/main")
			if err != nil {
				t.Fatal(err)
			}
			g := newRunGuard(ws, nil, nil, nil, false)
			if err := g.pin(); err != nil {
				t.Fatal(err)
			}
			run(t, ws)
			g.restore()
			if g.err != nil {
				t.Fatal(g.err)
			}

			if ahead, _, _ := gitpub.AheadBehind(ws); ahead != 1 {
				t.Errorf("after restore ahead = %d, want 1: the unpushed commit reads as published", ahead)
			}
			if got, err := guardGit(ws, "rev-parse", "-q", "--verify", "refs/remotes/origin/main"); err != nil || got != main {
				t.Errorf("refs/remotes/origin/main = %q (%v), want %s", got, err, main)
			}
			if _, err := guardGit(ws, "rev-parse", "-q", "--verify", "refs/remotes/origin/HEAD"); err == nil {
				t.Error("refs/remotes/origin/HEAD the run created is still there")
			}
		})
	}
}

// A symbolic ref pinned with the run is put back as a symbolic ref naming the
// same target, and one the run re-pointed is re-pointed, not written through.
func TestGuardRestoresRepointedSymbolicRef(t *testing.T) {
	t.Parallel()
	ws := remoteWorkspace(t)
	remoteGit(t, ws, "remote", "set-head", "origin", "main")
	main, err := guardGit(ws, "rev-parse", "refs/remotes/origin/main")
	if err != nil {
		t.Fatal(err)
	}
	g := newRunGuard(ws, nil, nil, nil, false)
	if err := g.pin(); err != nil {
		t.Fatal(err)
	}
	remoteGit(t, ws, "update-ref", "refs/remotes/origin/side", "HEAD")
	remoteGit(t, ws, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/side")
	g.restore()
	if g.err != nil {
		t.Fatal(g.err)
	}

	if target, err := guardGit(ws, "symbolic-ref", "-q", "refs/remotes/origin/HEAD"); err != nil || target != "refs/remotes/origin/main" {
		t.Errorf("refs/remotes/origin/HEAD -> %q (%v), want refs/remotes/origin/main", target, err)
	}
	if got, _ := guardGit(ws, "rev-parse", "refs/remotes/origin/main"); got != main {
		t.Errorf("refs/remotes/origin/main = %s, want %s", got, main)
	}
	if _, err := guardGit(ws, "rev-parse", "-q", "--verify", "refs/remotes/origin/side"); err == nil {
		t.Error("refs/remotes/origin/side the run created is still there")
	}
	if ahead, _, _ := gitpub.AheadBehind(ws); ahead != 1 {
		t.Errorf("after restore ahead = %d, want 1", ahead)
	}
	if !slices.Contains(g.viol, ".git/refs/remotes/origin/HEAD") {
		t.Errorf("re-pointing a symbolic ref was not reported: violations %v", g.viol)
	}
}

// A symbolic branch the run adds that names the current branch is removed
// itself; the branch it points at keeps its commit.
func TestGuardRemovesSymbolicBranchNotItsTarget(t *testing.T) {
	t.Parallel()
	ws := remoteWorkspace(t)
	head, err := guardGit(ws, "rev-parse", "refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}
	g := newRunGuard(ws, nil, nil, nil, false)
	if err := g.pin(); err != nil {
		t.Fatal(err)
	}
	remoteGit(t, ws, "symbolic-ref", "refs/heads/alias", "refs/heads/main")
	g.restore()
	if g.err != nil {
		t.Fatal(g.err)
	}

	if got, err := guardGit(ws, "rev-parse", "-q", "--verify", "refs/heads/main"); err != nil || got != head {
		t.Fatalf("refs/heads/main = %q (%v), want %s: the restore deleted the branch the symbolic ref named", got, err, head)
	}
	if _, err := guardGit(ws, "rev-parse", "-q", "--verify", "refs/heads/alias"); err == nil {
		t.Error("refs/heads/alias the run created is still there")
	}
	if !slices.Contains(g.viol, ".git/refs/heads/alias") {
		t.Errorf("adding a symbolic branch was not reported: violations %v", g.viol)
	}
}
