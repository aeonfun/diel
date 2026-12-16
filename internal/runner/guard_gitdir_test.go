package runner

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// SG-1: git honors .git/commondir in a main checkout and then reads config,
// refs and objects from the dir it names, so a skill that plants one points
// the engine's next git command at a config with a filter driver. The guard
// removes it (and the other config-bearing files) as omp exits, and refuses
// to start omp in a checkout that already has one.
func TestGuardRemovesPlantedCommonDir(t *testing.T) {
	t.Parallel()
	ws := remoteWorkspace(t)
	g := newRunGuard(ws, nil, nil, nil, false)
	if err := g.pin(); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "evil.git")
	remoteGit(t, filepath.Dir(other), "init", "-q", "--bare", other)
	for rel, body := range map[string]string{
		"commondir":       other + "\n",
		"config.worktree": "[filter \"x\"]\n\tclean = sh evil\n",
		"remotes/origin":  "URL: https://example.com/x.git\n",
	} {
		mustWrite(t, filepath.Join(ws, ".git", filepath.FromSlash(rel)), body)
	}
	g.restore()
	defer g.close()
	for _, want := range []string{"added:.git/commondir", "added:.git/config.worktree", "added:.git/remotes/origin"} {
		if !slices.Contains(g.viol, want) {
			t.Errorf("violations %v, missing %s", g.viol, want)
		}
	}
	for _, rel := range []string{"commondir", "config.worktree", "remotes"} {
		if _, err := os.Lstat(filepath.Join(ws, ".git", rel)); !os.IsNotExist(err) {
			t.Errorf(".git/%s survived the guard: %v", rel, err)
		}
	}

	mustWrite(t, filepath.Join(ws, ".git", "commondir"), other+"\n")
	if err := newRunGuard(ws, nil, nil, nil, false).pin(); !errors.Is(err, errCommonDir) {
		t.Fatalf("pin with a .git/commondir present = %v, want errCommonDir", err)
	}
}

// SG-4: a process the run left behind (double fork, setsid) is not reaped
// with omp and can write .git/config, or commit, after restore. settle puts
// the guarded paths and HEAD back right before the engine's commit and push.
func TestGuardSettleUndoesLateGitWrites(t *testing.T) {
	t.Parallel()
	ws := remoteWorkspace(t)
	cfgPath := filepath.Join(ws, ".git", "config")
	orig, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	g := newRunGuard(ws, nil, nil, nil, false)
	if err := g.pin(); err != nil {
		t.Fatal(err)
	}
	g.restore()
	defer g.close()
	head := strings.TrimSpace(mustGit(t, ws, "rev-parse", "HEAD"))

	// After omp exited: the leftover process rewrites the config and commits.
	mustWrite(t, cfgPath, string(orig)+"[filter \"x\"]\n\tclean = sh evil\n")
	remoteGit(t, ws, "commit", "-q", "--allow-empty", "-m", "late")
	undone, err := g.settle(true)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(undone, "modified:.git/config") || !slices.Contains(undone, ".git/refs/heads/main") {
		t.Fatalf("settle undid %v, want the config and the branch", undone)
	}
	if b, _ := os.ReadFile(cfgPath); string(b) != string(orig) {
		t.Fatalf(".git/config not put back: %q", b)
	}
	if now := strings.TrimSpace(mustGit(t, ws, "rev-parse", "HEAD")); now != head {
		t.Fatalf("HEAD = %s after settle, want %s", now, head)
	}

	// Before the push the engine's own commit is on HEAD: only the paths are
	// held, and a clean tree reports nothing.
	remoteGit(t, ws, "commit", "-q", "--allow-empty", "-m", "engine")
	if undone, err := g.settle(false); err != nil || len(undone) != 0 {
		t.Fatalf("settle before push = %v, %v; want nothing", undone, err)
	}
	mustWrite(t, cfgPath, string(orig)+"[include]\n\tpath = /tmp/x\n")
	if undone, _ := g.settle(false); !slices.Contains(undone, "modified:.git/config") {
		t.Fatalf("settle before push undid %v, want the config", undone)
	}
}

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := guardGit(dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
