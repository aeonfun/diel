package gitsafe

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/procgroup"
)

// fakeGit puts a git on PATH that runs body for `git version`, and returns the
// file where it records its pid (its process group, set by procgroup.Bound).
// The pid is written atomically, so a reader sees all of it or no file.
func fakeGit(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	pgFile := filepath.Join(dir, "pgid")
	script := "#!/bin/sh\n" +
		"echo $$ > \"$FAKE_GIT_PGID.tmp\" && mv \"$FAKE_GIT_PGID.tmp\" \"$FAKE_GIT_PGID\"\n" +
		body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_GIT_PGID", pgFile)
	return pgFile
}

// setVersionTimeout shortens versionTimeout for this test and puts it back.
func setVersionTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	old := versionTimeout
	versionTimeout = d
	t.Cleanup(func() { versionTimeout = old })
}

// TestVersionIsBounded: doctor asks git for its version. A git that hangs on
// it (and starts a child that holds its output pipe) must not hang doctor:
// Version returns the timeout error and nothing in the fake git's process
// group survives. A fake git killed before it wrote its pid started no child,
// so there is nothing to check; a fast or slow machine passes either way.
func TestVersionIsBounded(t *testing.T) {
	pgFile := fakeGit(t, "sleep 60 &\nwait")
	setVersionTimeout(t, 300*time.Millisecond)

	start := time.Now()
	v, err := Version()
	took := time.Since(start)
	want := "git version: timed out after 300ms"
	if err == nil || err.Error() != want {
		t.Fatalf("hung git: Version() = %q, %v; want error %q", v, err, want)
	}
	// The group kill closes every holder of the pipe at once; WaitDelay is the
	// bound for a holder that escaped the group, which this fake does not do.
	if limit := versionTimeout + procgroup.WaitDelay; took > limit {
		t.Fatalf("hung git: Version took %s, bound is %s", took, limit)
	}

	raw, err := os.ReadFile(pgFile)
	if errors.Is(err, os.ErrNotExist) {
		return // killed before it ran its first line: no child ever started
	}
	if err != nil {
		t.Fatal(err)
	}
	pgid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pgid <= 1 {
		t.Fatalf("bad pgid %q", raw)
	}
	// The killed sleep is reparented and reaped by init, which takes a moment;
	// poll until the group is empty (ESRCH).
	deadline := time.Now().Add(10 * time.Second)
	for syscall.Kill(-pgid, 0) == nil {
		if time.Now().After(deadline) {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			t.Fatalf("process group %d outlived Version's timeout", pgid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestVersionReportsGit: a git that answers gives its trimmed version line, and
// one that fails gives an error that is not the timeout.
func TestVersionReportsGit(t *testing.T) {
	fakeGit(t, "echo 'git version 2.99.0'")
	if v, err := Version(); err != nil || v != "git version 2.99.0" {
		t.Fatalf("Version() = %q, %v; want the version line", v, err)
	}
	fakeGit(t, "exit 3")
	v, err := Version()
	if err == nil || v != "" || strings.Contains(err.Error(), "timed out") {
		t.Fatalf("failing git: Version() = %q, %v; want a non-timeout error", v, err)
	}
}
