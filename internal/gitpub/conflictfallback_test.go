package gitpub_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/statesync"
)

// diverged sets up a remote and two clones from one base commit, and returns
// the bare remote, the local clone and the other clone.
func diverged(t *testing.T) (remote, local, other string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	remote = filepath.Join(root, "remote.git")
	local = filepath.Join(root, "local")
	other = filepath.Join(root, "other")
	gitInitBare(t, remote)
	gitClone(t, remote, local)
	gitConfig(t, local)
	commitFiles(t, local, "base", map[string]string{
		"output/scan/latest.md":       "base\n",
		"memory/findings-ledger.json": `[{"id":"f1","status":"open"}]` + "\n",
	})
	gitPush(t, local)
	gitClone(t, remote, other)
	gitConfig(t, other)
	return remote, local, other
}

func commitFiles(t *testing.T, ws, msg string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		gitRun(t, ws, "add", "--", rel)
	}
	gitRun(t, ws, "commit", "-q", "-m", msg)
}

func readFile(t *testing.T, ws, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func noRebase(t *testing.T, ws string) {
	t.Helper()
	for _, d := range []string{"rebase-merge", "rebase-apply"} {
		if _, err := os.Stat(filepath.Join(ws, ".git", d)); err == nil {
			t.Fatalf("left a rebase in progress: %s", d)
		}
	}
	if s := gitOut(t, ws, "status", "--porcelain"); strings.TrimSpace(s) != "" {
		t.Fatalf("tree not clean after the sync:\n%s", s)
	}
}

// A non-JSON file both sides edited (a skill's output card) used to abort
// every pull and push for good. The Resolver keeps origin's version, saves the
// local one under memory/conflicts/<stamp>/ with a manifest, finishes the
// rebase and pushes, and the next sync is a plain one. A JSON ledger both
// sides appended to in the same pass is merged, not backed up.
func TestPushResolvingFallsBackToUpstreamAndBacksUpLocal(t *testing.T) {
	t.Parallel()
	_, local, other := diverged(t)
	commitFiles(t, other, "other", map[string]string{
		"output/scan/latest.md":       "from origin\n",
		"memory/findings-ledger.json": `[{"id":"f1","status":"open"},{"id":"f2","status":"open"}]` + "\n",
	})
	gitPush(t, other)
	commitFiles(t, local, "local", map[string]string{
		"output/scan/latest.md":       "from laptop\n",
		"memory/findings-ledger.json": `[{"id":"f1","status":"open"},{"id":"f3","status":"open"}]` + "\n",
	})

	at := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	r := &statesync.Resolver{Now: func() time.Time { return at }}
	if err := (gitpub.Git{}).PushResolving(local, r.Resolve); err != nil {
		t.Fatalf("PushResolving: %v", err)
	}
	noRebase(t, local)
	if got := readFile(t, local, "output/scan/latest.md"); got != "from origin\n" {
		t.Fatalf("latest.md = %q, want origin's version", got)
	}
	b, ok := r.Batch()
	if !ok || b.Dir != "memory/conflicts/20261009T120000Z" || !reflect.DeepEqual(b.Paths, []string{"output/scan/latest.md"}) {
		t.Fatalf("batch = %+v, %v", b, ok)
	}
	if got := readFile(t, local, b.Dir+"/output/scan/latest.md"); got != "from laptop\n" {
		t.Fatalf("backup = %q, want the local version", got)
	}
	var man statesync.Batch
	if err := json.Unmarshal([]byte(readFile(t, local, b.Manifest())), &man); err != nil || !reflect.DeepEqual(man.Paths, b.Paths) {
		t.Fatalf("manifest = %+v (%v)", man, err)
	}
	var ledger []map[string]string
	if err := json.Unmarshal([]byte(readFile(t, local, "memory/findings-ledger.json")), &ledger); err != nil {
		t.Fatal(err)
	}
	if len(ledger) != 3 || ledger[0]["id"] != "f1" || ledger[1]["id"] != "f2" || ledger[2]["id"] != "f3" {
		t.Fatalf("ledger not merged by id: %v", ledger)
	}
	if !reflect.DeepEqual(r.Merged(), []string{"memory/findings-ledger.json"}) {
		t.Fatalf("merged = %v", r.Merged())
	}
	if localHead(t, local) != remoteHead(t, local) {
		t.Fatal("local and origin did not converge")
	}
	// The backup and manifest were pushed with the rebased commit.
	gitRun(t, other, "pull", "-q", "--rebase")
	if got := readFile(t, other, b.Dir+"/output/scan/latest.md"); got != "from laptop\n" {
		t.Fatalf("backup not on origin: %q", got)
	}
	// Nothing is wedged: the next sync is a plain one.
	commitFiles(t, other, "later", map[string]string{"output/scan/latest.md": "later\n"})
	gitPush(t, other)
	if err := (gitpub.Git{}).PullResolving(local, (&statesync.Resolver{}).Resolve); err != nil {
		t.Fatalf("later pull: %v", err)
	}
	if got := readFile(t, local, "output/scan/latest.md"); got != "later\n" {
		t.Fatalf("later pull did not land: %q", got)
	}
}

// PullResolving settles a rebase that stops on more than one local commit,
// and never pushes.
func TestPullResolvingSettlesEveryStopWithoutPushing(t *testing.T) {
	t.Parallel()
	_, local, other := diverged(t)
	commitFiles(t, other, "other", map[string]string{"output/scan/latest.md": "origin\n"})
	gitPush(t, other)
	originTip := remoteHead(t, other)
	commitFiles(t, local, "local 1", map[string]string{"output/scan/latest.md": "laptop 1\n"})
	commitFiles(t, local, "local 2", map[string]string{"output/scan/latest.md": "laptop 2\n", "MEMORY.md": "notes\n"})

	r := &statesync.Resolver{}
	if err := (gitpub.Git{}).PullResolving(local, r.Resolve); err != nil {
		t.Fatalf("PullResolving: %v", err)
	}
	noRebase(t, local)
	b, ok := r.Batch()
	if !ok {
		t.Fatal("no batch recorded")
	}
	if got := readFile(t, local, "output/scan/latest.md"); got != "origin\n" {
		t.Fatalf("latest.md = %q, want origin's", got)
	}
	if got := readFile(t, local, b.Dir+"/output/scan/latest.md"); got != "laptop 2\n" {
		t.Fatalf("backup = %q, want the newest local version", got)
	}
	if got := readFile(t, local, "MEMORY.md"); got != "notes\n" {
		t.Fatalf("a non-conflicting local change was lost: %q", got)
	}
	if got := strings.Fields(gitOut(t, local, "ls-remote", "origin", "refs/heads/main"))[0]; got != strings.TrimSpace(originTip) {
		t.Fatalf("PullResolving pushed: origin at %s, want %s", got, originTip)
	}
}

// A local commit whose only change loses a scalar clash to upstream is empty
// once resolved; the rebase skips it instead of stopping there.
func TestPullResolvingSkipsACommitTheMergeEmptied(t *testing.T) {
	t.Parallel()
	_, local, other := diverged(t)
	commitFiles(t, other, "other", map[string]string{"memory/findings-ledger.json": `[{"id":"f1","status":"fixed"}]` + "\n"})
	gitPush(t, other)
	commitFiles(t, local, "local", map[string]string{"memory/findings-ledger.json": `[{"id":"f1","status":"wontfix"}]` + "\n"})

	r := &statesync.Resolver{}
	if err := (gitpub.Git{}).PullResolving(local, r.Resolve); err != nil {
		t.Fatalf("PullResolving: %v", err)
	}
	noRebase(t, local)
	if localHead(t, local) != remoteHead(t, local) {
		t.Fatal("the emptied local commit was not dropped")
	}
	if got := readFile(t, local, "memory/findings-ledger.json"); !strings.Contains(got, `"fixed"`) {
		t.Fatalf("ledger = %q, want upstream's status", got)
	}
}

// FastForward moves a clean checkout that is only behind, and leaves a dirty
// or diverged one exactly as it was.
func TestFastForward(t *testing.T) {
	t.Parallel()
	_, local, other := diverged(t)
	commitFiles(t, other, "other", map[string]string{"output/scan/latest.md": "origin\n"})
	gitPush(t, other)

	before := localHead(t, local)
	if err := os.WriteFile(filepath.Join(local, "output/scan/latest.md"), []byte("editing\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := gitpub.FastForward(local)
	if err != nil || res.Moved || !res.Dirty || res.Behind != 1 || localHead(t, local) != before {
		t.Fatalf("dirty tree: res %+v err %v", res, err)
	}
	if got := readFile(t, local, "output/scan/latest.md"); got != "editing\n" {
		t.Fatalf("dirty tree touched: %q", got)
	}
	gitRun(t, local, "checkout", "--", "output/scan/latest.md")

	res, err = gitpub.FastForward(local)
	if err != nil || !res.Moved || res.Behind != 0 || res.Branch != "main" || localHead(t, local) != remoteHead(t, other) {
		t.Fatalf("clean behind tree: res %+v err %v", res, err)
	}

	commitFiles(t, other, "other 2", map[string]string{"output/scan/latest.md": "origin 2\n"})
	gitPush(t, other)
	commitFiles(t, local, "mine", map[string]string{"MEMORY.md": "mine\n"})
	before = localHead(t, local)
	res, err = gitpub.FastForward(local)
	if err != nil || res.Moved || res.Ahead != 1 || res.Behind != 1 || localHead(t, local) != before {
		t.Fatalf("diverged tree: res %+v err %v", res, err)
	}
	if a, b, err := gitpub.AheadBehind(local); err != nil || a != 1 || b != 1 {
		t.Fatalf("AheadBehind = %d, %d, %v", a, b, err)
	}
}

// Two batches in the same second each get their own directory: the second
// takes <stamp>-2, so its backup of a path the first also saved does not
// overwrite the first one, and its manifest lists only its own paths.
func TestSameSecondConflictBatchesStaySeparate(t *testing.T) {
	t.Parallel()
	_, local, other := diverged(t)
	at := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	var dirs []string
	for i, side := range []string{"one", "two"} {
		commitFiles(t, other, "other "+side, map[string]string{"output/scan/latest.md": "origin " + side + "\n"})
		gitPush(t, other)
		commitFiles(t, local, "local "+side, map[string]string{"output/scan/latest.md": "laptop " + side + "\n"})
		r := &statesync.Resolver{Now: func() time.Time { return at }}
		if err := (gitpub.Git{}).PushResolving(local, r.Resolve); err != nil {
			t.Fatalf("push %d: %v", i, err)
		}
		b, ok := r.Batch()
		if !ok || !reflect.DeepEqual(b.Paths, []string{"output/scan/latest.md"}) {
			t.Fatalf("batch %d = %+v, %v", i, b, ok)
		}
		dirs = append(dirs, b.Dir)
		gitRun(t, other, "pull", "-q", "--rebase")
	}
	if dirs[0] != "memory/conflicts/20261009T120000Z" || dirs[1] != "memory/conflicts/20261009T120000Z-2" {
		t.Fatalf("batch dirs = %v", dirs)
	}
	if got := readFile(t, local, dirs[0]+"/output/scan/latest.md"); got != "laptop one\n" {
		t.Fatalf("first backup = %q, overwritten by the second batch", got)
	}
	if got := readFile(t, local, dirs[1]+"/output/scan/latest.md"); got != "laptop two\n" {
		t.Fatalf("second backup = %q", got)
	}
}
