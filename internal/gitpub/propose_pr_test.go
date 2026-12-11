package gitpub

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// proposeFixture is a clone with an origin to push to, a skill file to propose,
// and a `gh` on PATH that behaves as the script says.
func proposeFixture(t *testing.T, ghScript string) (root string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	base := t.TempDir()
	remote := filepath.Join(base, "remote.git")
	root = filepath.Join(base, "work")
	runOr(t, base, "git", "init", "--bare", "-b", "main", remote)
	runOr(t, base, "git", "clone", "-q", remote, root)
	runOr(t, root, "git", "config", "user.email", "diel@users.noreply.github.com")
	runOr(t, root, "git", "config", "user.name", "diel")
	if err := os.WriteFile(filepath.Join(root, "seed.md"), []byte("s\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, err := (Git{}).Commit(root, []string{"seed.md"}, "seed"); err != nil || !ok {
		t.Fatalf("seed %v %v", ok, err)
	}
	runOr(t, root, "git", "push", "-q", "-u", "origin", "main")
	if err := os.MkdirAll(filepath.Join(root, "skills", "heartbeat"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "skills", "heartbeat", "SKILL.md"), []byte("propose me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(base, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(ghScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GITHUB_API_URL", "")
	return root
}

func propose(root string) (string, error) {
	return Git{}.Propose(root, Proposal{
		Branch: "diel/evolve-pr",
		Title:  "diel: test proposal",
		Body:   "fixture",
		Paths:  []string{"skills/heartbeat/SKILL.md"},
	})
}

// When the branch is pushed but the pull request cannot be opened, the proposal
// did not succeed: returning the branch's tree URL as the result made the runner
// open an "approve this PR" card whose button can never merge anything, and the
// reason gh failed was thrown away.
func TestProposeReportsAFailedPullRequest(t *testing.T) {
	root := proposeFixture(t, "#!/bin/sh\necho 'HTTP 403: Resource not accessible by integration' >&2\nexit 1\n")
	url, err := propose(root)
	if err == nil {
		t.Fatalf("a failed pull request was reported as success: %s", url)
	}
	for _, want := range []string{"diel/evolve-pr", "left it on origin", "/tree/diel/evolve-pr", "opening the pull request failed", "Resource not accessible", "open the pull request by hand"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q is missing %q", err, want)
		}
	}
	if !strings.HasSuffix(url, "/tree/diel/evolve-pr") {
		t.Fatalf("the pushed branch should still be reported, got %q", url)
	}
	if head, _ := out(root, "rev-parse", "--abbrev-ref", "HEAD"); head != "main" {
		t.Fatalf("HEAD = %s", head)
	}
}

// The primary-checkout check still runs when the pull request could not be
// opened, and both problems are reported.
func TestProposeFailedPullRequestStillChecksThePrimaryCheckout(t *testing.T) {
	root := proposeFixture(t, "")
	script := "#!/bin/sh\ngit -C '" + root + "' checkout -q -b moved\necho 'HTTP 403' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(root), "bin", "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := propose(root)
	if err == nil {
		t.Fatal("want an error")
	}
	for _, want := range []string{"opening the pull request failed", "primary checkout moved from main to moved"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q is missing %q", err, want)
		}
	}
	if strings.HasPrefix(err.Error(), "propose:") {
		t.Errorf("gitpub must not prefix its own errors, the runner does: %q", err)
	}
}

func TestProposeReportsAnEmptyPullRequestURL(t *testing.T) {
	root := proposeFixture(t, "#!/bin/sh\nexit 0\n")
	if url, err := propose(root); err == nil || !strings.Contains(err.Error(), "no pull request URL") {
		t.Fatalf("a gh that prints no URL must be an error: url=%q err=%v", url, err)
	}
}

func TestProposeReturnsThePullRequestURL(t *testing.T) {
	root := proposeFixture(t, "#!/bin/sh\necho https://github.com/o/r/pull/7\n")
	url, err := propose(root)
	if err != nil || url != "https://github.com/o/r/pull/7" {
		t.Fatalf("url=%q err=%v", url, err)
	}
}
