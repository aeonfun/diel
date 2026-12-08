package omp

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Every platform Aeon Next builds for must have a pinned checksum, or a fetch on
// that host fails at the point it is needed instead of at review time.
func TestPinnedSumsCoverSupportedPlatforms(t *testing.T) {
	t.Parallel()
	for _, k := range []string{"darwin-arm64", "darwin-x64", "linux-arm64", "linux-x64"} {
		sum, ok := pinnedSums[k]
		if !ok {
			t.Errorf("no pinned checksum for %s", k)
			continue
		}
		if len(sum) != 64 {
			t.Errorf("%s: checksum is %d chars, want 64", k, len(sum))
		}
	}
}

func TestPlatformKeyMapsAmd64ToX64(t *testing.T) {
	t.Parallel()
	got := platformKey()
	if strings.Contains(got, "amd64") {
		t.Errorf("platformKey returned %q; upstream assets use x64, not amd64", got)
	}
	if !strings.HasPrefix(got, runtime.GOOS) {
		t.Errorf("platformKey %q does not start with GOOS %q", got, runtime.GOOS)
	}
}

func TestAssetURLPinsTheTag(t *testing.T) {
	t.Parallel()
	u := assetURL(PinnedVersion)
	if !strings.Contains(u, "/download/"+PinnedVersion+"/") {
		t.Errorf("asset URL %q does not pin the tag; a floating URL reintroduces the skew this pin removes", u)
	}
	if strings.Contains(u, "latest") {
		t.Errorf("asset URL %q resolves latest; the pin must be explicit", u)
	}
}

// The override must win over everything, including a cached binary, so an
// air-gapped or locally built omp is always reachable.
func TestOverrideWinsAndIsReported(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "omp")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho 'omp/9.9.9'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(PathEnv, fake)

	r := Inspect("")
	if r.Source != "env" {
		t.Fatalf("source = %q, want env", r.Source)
	}
	if r.Path != fake {
		t.Errorf("path = %q, want %q", r.Path, fake)
	}
	if r.Version != "9.9.9" {
		t.Errorf("version = %q, want 9.9.9", r.Version)
	}
	if r.Matches {
		t.Error("9.9.9 must not report as matching the pin")
	}
	if got := Preferred(""); got != fake {
		t.Errorf("Preferred() = %q, want the override %q", got, fake)
	}
}

// A version mismatch is reported, never silently corrected: the run must be
// able to say which omp it used and whether it was the pinned one.
func TestMismatchIsReportedNotSwallowed(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "omp")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho 'omp/18.1.11'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(PathEnv, fake)

	r := Inspect("")
	if r.Version != "18.1.11" {
		t.Fatalf("version = %q, want 18.1.11", r.Version)
	}
	if r.Matches {
		t.Error("18.1.11 reported as matching; that is the version that silently drops MCP servers")
	}
}

func TestBinaryVersionParsesOmpOutput(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fake := filepath.Join(dir, "omp")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho 'omp/18.1.22'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	v, err := BinaryVersion(fake)
	if err != nil {
		t.Fatal(err)
	}
	if v != "18.1.22" {
		t.Errorf("version = %q, want 18.1.22", v)
	}
}

// Preferred must fall back to "" (resolve from PATH as before) when there is no
// override and no cache, so this pin cannot break an existing install.
func TestPreferredFallsBackToPathBehaviour(t *testing.T) {
	isolateOMPResolution(t)
	if got := Preferred("definitely-not-a-real-binary"); got != "" {
		t.Errorf("Preferred() = %q, want \"\" so the caller resolves from PATH unchanged", got)
	}
}

// isolateOMPResolution hides every omp this host could resolve ahead of the one a
// test hands in: the AEON_OMP_PATH override and this tool's cache. Both
// XDG_CACHE_HOME and HOME are needed because os.UserCacheDir reads the first on
// linux and $HOME/Library/Caches on darwin.
func isolateOMPResolution(t *testing.T) {
	t.Helper()
	t.Setenv(PathEnv, "")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
}

// A set override that does not run is an error, not a fallback: a working omp
// on PATH must never run in its place (UX-03).
func TestBrokenOverrideFailsClosed(t *testing.T) {
	isolateOMPResolution(t)
	dir := t.TempDir()
	onPath := filepath.Join(dir, "omp")
	if err := os.WriteFile(onPath, []byte("#!/bin/sh\necho 'omp/"+pinnedSemver()+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	broken := filepath.Join(t.TempDir(), "omp")
	if err := os.WriteFile(broken, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(PathEnv, broken)

	got, err := ResolveBinary("")
	if err == nil || !strings.Contains(err.Error(), PathEnv) || !strings.Contains(err.Error(), broken) {
		t.Fatalf("ResolveBinary() = %q, %v; want an error naming %s=%s", got, err, PathEnv, broken)
	}
	if _, err := EnsureWith("", false, nil); err == nil {
		t.Fatal("EnsureWith accepted a broken override")
	}
	if r := Inspect(""); r.Source != "env" || r.Err == nil {
		t.Fatalf("Inspect() = %+v; want the broken override reported", r)
	}
}

// A cached omp that does not run is skipped the same way by Inspect and by a
// run, so `omp status` names the binary that really runs.
func TestBrokenCacheReportsThePathOmp(t *testing.T) {
	isolateOMPResolution(t)
	cache, err := CacheDir(PinnedVersion)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "omp"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	onPath := filepath.Join(dir, "omp")
	if err := os.WriteFile(onPath, []byte("#!/bin/sh\necho 'omp/1.2.3'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	r := Inspect("")
	if r.Source != "path" || r.Path != onPath || r.Skipped == "" {
		t.Fatalf("Inspect() = %+v; want the PATH omp with the broken cache named", r)
	}
	if got, err := ResolveBinary(""); err != nil || got != r.Path {
		t.Fatalf("ResolveBinary() = %q, %v; want what Inspect reports (%q)", got, err, r.Path)
	}
}
