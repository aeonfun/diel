package gitpub_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/statesync"
)

// unpushedBundle sets up an Actions-style tick that committed a run it could
// not push while another checkout published one from the same base (both
// rewrote cron-state), and returns the bundle of the stranded commit and a
// fresh checkout of the remote, as the next tick has.
func unpushedBundle(t *testing.T) (bundle, next string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	runner := filepath.Join(root, "runner")
	other := filepath.Join(root, "other")
	next = filepath.Join(root, "next")
	gitInitBare(t, remote)
	gitClone(t, remote, runner)
	gitConfig(t, runner)
	saveRun(t, runner, "run_base", "base")
	rebuildAndCommit(t, runner, "base")
	gitPush(t, runner)

	gitClone(t, remote, other)
	gitConfig(t, other)
	saveRun(t, other, "run_other", "other")
	rebuildAndCommit(t, other, "other run")
	gitPush(t, other)

	saveRun(t, runner, "run_stranded", "stranded")
	rebuildAndCommit(t, runner, "stranded run")
	bundle = filepath.Join(root, "unpublished.bundle")
	gitRun(t, runner, "bundle", "create", bundle, "HEAD", "--not", "@{u}")

	gitClone(t, remote, next)
	gitConfig(t, next)
	return bundle, next
}

func TestApplyBundleReplaysStrandedCommits(t *testing.T) {
	t.Parallel()
	bundle, next := unpushedBundle(t)
	before := strings.TrimSpace(localHead(t, next))
	n, err := gitpub.Git{}.ApplyBundle(next, bundle, statesync.Resolve, nil)
	if err != nil {
		t.Fatalf("ApplyBundle: %v", err)
	}
	if n != 1 {
		t.Fatalf("applied %d commits, want 1", n)
	}
	if got := strings.TrimSpace(gitOut(t, next, "rev-parse", "HEAD~1")); got != before {
		t.Fatalf("the stranded commit must land on top of the current branch, parent %s want %s", got, before)
	}
	for _, id := range []string{"run_base", "run_other", "run_stranded"} {
		if _, err := os.Stat(filepath.Join(next, "memory", "events", id+".json")); err != nil {
			t.Fatalf("event %s missing after apply: %v", id, err)
		}
	}
	cron, err := ledger.New(next).LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"base", "other", "stranded"} {
		if _, ok := cron[s]; !ok {
			t.Fatalf("cron-state missing %q after the resolver rebuilt it: %+v", s, cron)
		}
	}
	if b := strings.TrimSpace(gitOut(t, next, "rev-parse", "--abbrev-ref", "HEAD")); b != "main" {
		t.Fatalf("left on branch %q", b)
	}
	if out := gitOut(t, next, "branch", "--list", "aeon-ingest"); strings.TrimSpace(out) != "" {
		t.Fatal("the ingest branch was left behind")
	}
	if st := gitOut(t, next, "status", "--porcelain", "--untracked-files=no"); strings.TrimSpace(st) != "" {
		t.Fatalf("working tree dirty after apply:\n%s", st)
	}
	// Applying the same bundle again is a no-op: its commit is already here.
	if n, err := (gitpub.Git{}).ApplyBundle(next, bundle, statesync.Resolve, nil); err != nil || n != 0 {
		t.Fatalf("re-apply = %d, %v; want 0, nil", n, err)
	}
}

func TestApplyBundleConflictLeavesBranchAlone(t *testing.T) {
	t.Parallel()
	bundle, next := unpushedBundle(t)
	before := localHead(t, next)
	decline := func(string, []string) error { return errors.New("not mine to resolve") }
	if _, err := (gitpub.Git{}).ApplyBundle(next, bundle, decline, nil); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("a declined conflict must fail, got %v", err)
	} else if strings.Contains(err.Error(), "rebase --continue") {
		t.Fatalf("the error repeats git's hints for a rebase already aborted: %v", err)
	}
	if after := localHead(t, next); after != before {
		t.Fatal("the branch moved on a failed apply")
	}
	if b := strings.TrimSpace(gitOut(t, next, "rev-parse", "--abbrev-ref", "HEAD")); b != "main" {
		t.Fatalf("left on %q", b)
	}
	for _, d := range []string{"rebase-merge", "rebase-apply"} {
		if _, err := os.Stat(filepath.Join(next, ".git", d)); err == nil {
			t.Fatalf("left a rebase in progress: %s", d)
		}
	}
	if out := gitOut(t, next, "branch", "--list", "aeon-ingest"); strings.TrimSpace(out) != "" {
		t.Fatal("the ingest branch was left behind")
	}
}

func TestApplyBundleRefusesForeignHistory(t *testing.T) {
	t.Parallel()
	bundle, _ := unpushedBundle(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	stranger := t.TempDir()
	gitRun(t, stranger, "init", "-q", "-b", "main")
	gitConfig(t, stranger)
	gitRun(t, stranger, "commit", "-q", "--allow-empty", "-m", "unrelated")
	if _, err := (gitpub.Git{}).ApplyBundle(stranger, bundle, statesync.Resolve, nil); err == nil {
		t.Fatal("a bundle whose base this clone lacks must be refused")
	}
}

func TestUpstreamChecks(t *testing.T) {
	t.Parallel()
	bundle, next := unpushedBundle(t)
	_ = bundle
	g := gitpub.Git{}
	if !g.HasUpstream(next) {
		t.Fatal("a clone's branch tracks origin")
	}
	if !g.OnUpstream(next, filepath.Join("memory", "events", "run_other.json")) {
		t.Fatal("a pushed event file is on the upstream")
	}
	if g.OnUpstream(next, filepath.Join("memory", "events", "run_stranded.json")) {
		t.Fatal("an unpushed event file is not on the upstream")
	}
	gitRun(t, next, "checkout", "-q", "--detach")
	if g.HasUpstream(next) {
		t.Fatal("a detached checkout has no upstream")
	}
}

func TestApplyBundleCheckSeesChangedPathsAndCanRefuse(t *testing.T) {
	t.Parallel()
	bundle, next := unpushedBundle(t)
	before := localHead(t, next)
	var seen []gitpub.BundleChange
	refuse := func(changed []gitpub.BundleChange) error {
		seen = changed
		return errors.New("no")
	}
	if _, err := (gitpub.Git{}).ApplyBundle(next, bundle, statesync.Resolve, refuse); err == nil || !strings.Contains(err.Error(), "no") {
		t.Fatalf("a refusing check must fail the apply, got %v", err)
	}
	if len(seen) == 0 {
		t.Fatal("the check saw no paths")
	}
	for _, c := range seen {
		if !strings.HasPrefix(c.Path, "memory/") || c.Outside || c.Link {
			t.Fatalf("unexpected change %+v in %v", c, seen)
		}
	}
	if after := localHead(t, next); after != before {
		t.Fatal("the branch moved on a refused bundle")
	}
	if out := gitOut(t, next, "branch", "--list", "aeon-ingest"); strings.TrimSpace(out) != "" {
		t.Fatal("the ingest branch was left behind")
	}
}

// forgedBundle sets up a remote with one commit and a clone that commits
// edit's changes on top (edit gets the clone's root and may commit more
// itself), and returns their bundle and a fresh clone of the remote.
func forgedBundle(t *testing.T, edit func(dir string)) (bundle, next string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	forge := filepath.Join(root, "forge")
	next = filepath.Join(root, "next")
	gitInitBare(t, remote)
	gitClone(t, remote, forge)
	gitConfig(t, forge)
	writeFile(t, filepath.Join(forge, "README.md"), "base\n")
	writeFile(t, filepath.Join(forge, "sub", "memory", "base.md"), "base\n")
	gitRun(t, forge, "add", "-A")
	gitRun(t, forge, "commit", "-q", "-m", "base")
	gitPush(t, forge)
	edit(forge)
	gitRun(t, forge, "add", "-A")
	if gitOut(t, forge, "status", "--porcelain") != "" {
		gitRun(t, forge, "commit", "-q", "-m", "forged")
	}
	bundle = filepath.Join(root, "unpublished.bundle")
	gitRun(t, forge, "bundle", "create", bundle, "HEAD", "--not", "@{u}")
	gitClone(t, remote, next)
	gitConfig(t, next)
	return bundle, next
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The check sees each changed path exactly as git names it, relative to the
// workspace even when that is a subdirectory of the repository, with paths
// outside the workspace and symlinks or submodules marked so it can refuse
// them.
func TestApplyBundleCheckSeesWhatEachChangeIs(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		sub  string
		edit func(dir string)
		want []gitpub.BundleChange
	}{
		"subdirectory workspace": {
			sub:  "sub",
			edit: func(dir string) { writeFile(t, filepath.Join(dir, "sub", "memory", "x.md"), "x\n") },
			want: []gitpub.BundleChange{{Path: "memory/x.md"}},
		},
		"outside the workspace": {
			sub: "sub",
			edit: func(dir string) {
				writeFile(t, filepath.Join(dir, "sub", "memory", "x.md"), "x\n")
				writeFile(t, filepath.Join(dir, "README.md"), "forged\n")
			},
			want: []gitpub.BundleChange{{Path: "README.md", Outside: true}, {Path: "memory/x.md"}},
		},
		"name with a leading space": {
			edit: func(dir string) { writeFile(t, filepath.Join(dir, " memory", "x.md"), "x\n") },
			want: []gitpub.BundleChange{{Path: " memory/x.md"}},
		},
		"symlink": {
			edit: func(dir string) {
				if err := os.Symlink("../../README.md", filepath.Join(dir, "sub", "memory", "link.md")); err != nil {
					t.Fatal(err)
				}
			},
			want: []gitpub.BundleChange{{Path: "sub/memory/link.md", Link: true}},
		},
		"submodule": {
			edit: func(dir string) {
				head := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD"))
				gitRun(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+head+",sub/memory/mod")
				gitRun(t, dir, "commit", "-q", "-m", "submodule")
			},
			want: []gitpub.BundleChange{{Path: "sub/memory/mod", Link: true}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			bundle, next := forgedBundle(t, tc.edit)
			ws := filepath.Join(next, tc.sub)
			before := localHead(t, next)
			var seen []gitpub.BundleChange
			refuse := func(changed []gitpub.BundleChange) error {
				seen = changed
				return errors.New("no")
			}
			if _, err := (gitpub.Git{}).ApplyBundle(ws, bundle, statesync.Resolve, refuse); err == nil {
				t.Fatal("a refusing check must fail the apply")
			}
			if fmt.Sprint(seen) != fmt.Sprint(tc.want) {
				t.Fatalf("check saw %+v, want %+v", seen, tc.want)
			}
			if after := localHead(t, next); after != before {
				t.Fatal("the branch moved on a refused bundle")
			}
		})
	}
}

// A bundle the check accepts applies from a subdirectory workspace too.
func TestApplyBundleFromASubdirectoryWorkspace(t *testing.T) {
	t.Parallel()
	bundle, next := forgedBundle(t, func(dir string) { writeFile(t, filepath.Join(dir, "sub", "memory", "x.md"), "x\n") })
	accept := func([]gitpub.BundleChange) error { return nil }
	n, err := gitpub.Git{}.ApplyBundle(filepath.Join(next, "sub"), bundle, statesync.Resolve, accept)
	if err != nil || n != 1 {
		t.Fatalf("ApplyBundle = %d, %v; want 1, nil", n, err)
	}
	if b, err := os.ReadFile(filepath.Join(next, "sub", "memory", "x.md")); err != nil || string(b) != "x\n" {
		t.Fatalf("memory/x.md = %q, %v", b, err)
	}
}
