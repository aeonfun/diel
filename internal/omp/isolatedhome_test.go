package omp

import (
	"os"
	"path/filepath"
	"testing"
)

// TestIsolatedHomeNestedReentry reproduces the delegation ELOOP: a delegated
// child's aeon process inherits HOME=iso from the parent omp process, so a
// second isolatedHome call computed the real ~/.omp as iso/.omp - the isolated
// view itself - and pointed the view at itself, leaving every subsequent
// ~/.omp read in the child failing with "too many levels of symbolic links".
func TestIsolatedHomeNestedReentry(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp) // os.TempDir() reads $TMPDIR; isolate the fixed iso path

	realHome := filepath.Join(tmp, "realhome")
	realOmp := filepath.Join(realHome, ".omp")
	realProfile := filepath.Join(realOmp, "profiles", "aeon")
	if err := os.MkdirAll(filepath.Join(realProfile, "agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realProfile, "agent", "agent.db"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", realHome)

	iso := isolatedHome("aeon")
	if iso == "" {
		t.Fatal("top-level isolatedHome returned no isolation")
	}
	link := filepath.Join(iso, ".omp", "profiles", "aeon")
	if got, err := os.Readlink(link); err != nil || got != realProfile {
		t.Fatalf("top-level link = %q (err %v), want %q", got, err, realProfile)
	}

	// Nested invocation: the child inherits HOME=iso.
	t.Setenv("HOME", iso)
	if got := isolatedHome("aeon"); got != iso {
		t.Fatalf("nested isolatedHome = %q, want %q", got, iso)
	}
	if got, err := realOmpDir(); err != nil || got != realOmp {
		t.Fatalf("nested realOmpDir = %q (%v), want %q", got, err, realOmp)
	}
	// A nested run on another profile builds its own view of the real ~/.omp.
	other := isolatedHome("other")
	if other == "" || other == iso {
		t.Fatalf("nested isolatedHome(other) = %q, want a home of its own", other)
	}
	if got, err := os.Readlink(filepath.Join(other, ".omp", "profiles", "other")); err != nil || got != filepath.Join(realOmp, "profiles", "other") {
		t.Fatalf("nested other-profile link = %q (%v), want under %q", got, err, realOmp)
	}

	target, err := os.Readlink(link)
	if err != nil {
		t.Fatalf("readlink after nested call: %v", err)
	}
	if target != realProfile {
		t.Fatalf("nested call rewrote the profile link to %q, want %q", target, realProfile)
	}
	if _, err := os.Stat(filepath.Join(link, "agent", "agent.db")); err != nil {
		t.Fatalf("real vault unreachable through the view after nested call: %v", err)
	}
}

// TestIsolatedHomeReplacesLegacyLink: before #350 the shared isolated home held
// one .omp link to the operator's whole ~/.omp. It must not survive the upgrade
// next to the scoped views.
func TestIsolatedHomeReplacesLegacyLink(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	realHome := filepath.Join(tmp, "realhome")
	realOmp := filepath.Join(realHome, ".omp")
	if err := os.MkdirAll(filepath.Join(realOmp, "agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", realHome)
	legacy := filepath.Join(tmp, "aeon-omp-home", ".omp")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realOmp, legacy); err != nil {
		t.Fatal(err)
	}
	if isolatedHome("aeon") == "" {
		t.Fatal("isolatedHome returned no isolation")
	}
	if _, err := os.Lstat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy whole-~/.omp link still present (lstat err %v)", err)
	}
}

// TestIsolatedHomeLinksCompilerCaches: an isolated $HOME used to hide the
// operator's downloaded solc builds, so forge in a skill's shell re-downloaded
// the pinned compiler and failed offline. Existing caches are linked; missing
// ones are skipped.
func TestIsolatedHomeLinksCompilerCaches(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	realHome := filepath.Join(tmp, "realhome")
	if err := os.MkdirAll(filepath.Join(realHome, ".omp", "profiles", "aeon"), 0o755); err != nil {
		t.Fatal(err)
	}
	svm := filepath.Join(realHome, "Library", "Application Support", "svm")
	if err := os.MkdirAll(filepath.Join(svm, "0.8.26"), 0o755); err != nil {
		t.Fatal(err)
	}
	brewAPI := filepath.Join(realHome, "Library", "Caches", "Homebrew", "api")
	if err := os.MkdirAll(brewAPI, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", realHome)

	iso := isolatedHome("aeon")
	if iso == "" {
		t.Fatal("isolatedHome returned no isolation")
	}
	if got, err := os.Readlink(filepath.Join(iso, "Library", "Caches", "Homebrew", "api")); err != nil || got != brewAPI {
		t.Fatalf("Homebrew API cache link = %q (err %v), want %q", got, err, brewAPI)
	}
	link := filepath.Join(iso, "Library", "Application Support", "svm")
	if got, err := os.Readlink(link); err != nil || got != svm {
		t.Fatalf("svm link = %q (err %v), want %q", got, err, svm)
	}
	if _, err := os.Stat(filepath.Join(link, "0.8.26")); err != nil {
		t.Fatalf("cached solc unreachable through the isolated home: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(iso, ".svm")); !os.IsNotExist(err) {
		t.Fatalf("missing ~/.svm should not be linked, got err %v", err)
	}
	// A repeat call keeps the link.
	if again := isolatedHome("aeon"); again != iso {
		t.Fatalf("repeat isolatedHome = %q, want %q", again, iso)
	}
	if got, err := os.Readlink(link); err != nil || got != svm {
		t.Fatalf("svm link after repeat = %q (err %v)", got, err)
	}
}
