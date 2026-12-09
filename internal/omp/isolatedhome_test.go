package omp

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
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

	iso := isoHome(t, "aeon", "")
	if iso == "" {
		t.Fatal("top-level isolatedHome returned no isolation")
	}
	link := filepath.Join(iso, ".omp", "profiles", "aeon")
	if got, err := os.Readlink(link); err != nil || got != realProfile {
		t.Fatalf("top-level link = %q (err %v), want %q", got, err, realProfile)
	}

	// Nested invocation: the child inherits HOME=iso.
	t.Setenv("HOME", iso)
	if got := isoHome(t, "aeon", ""); got != iso {
		t.Fatalf("nested isolatedHome = %q, want %q", got, iso)
	}
	if got, err := realOmpDir(); err != nil || got != realOmp {
		t.Fatalf("nested realOmpDir = %q (%v), want %q", got, err, realOmp)
	}
	// A nested run on another profile builds its own view of the real ~/.omp.
	other := isoHome(t, "other", "")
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
	if isoHome(t, "aeon", "") == "" {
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

	iso := isoHome(t, "aeon", "")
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
	if again := isoHome(t, "aeon", ""); again != iso {
		t.Fatalf("repeat isolatedHome = %q, want %q", again, iso)
	}
	if got, err := os.Readlink(link); err != nil || got != svm {
		t.Fatalf("svm link after repeat = %q (err %v)", got, err)
	}
}

// isoHome is isolatedHome for tests that expect isolation to succeed.
func isoHome(t *testing.T, profile, workspace string) string {
	t.Helper()
	iso, _, err := isolatedHome(profile, workspace)
	if err != nil {
		t.Fatalf("isolatedHome(%q, %q): %v", profile, workspace, err)
	}
	return iso
}

// TestIsolatedHomePerWorkspaceAndRealHome: the isolated home used to be one
// fixed dir per profile, shared by every workspace and every real $HOME, so
// a run in workspace B could read workspace A's omp daemon state (its env,
// provider key included) through $HOME, and the last real $HOME to run
// relinked the view for all.
func TestIsolatedHomePerWorkspaceAndRealHome(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("XDG_RUNTIME_DIR", "")
	mkHome := func(name string) string {
		h := filepath.Join(tmp, name)
		if err := os.MkdirAll(filepath.Join(h, ".omp", "profiles", "aeon"), 0o700); err != nil {
			t.Fatal(err)
		}
		return h
	}
	h1, h2 := mkHome("home1"), mkHome("home2")
	t.Setenv("HOME", h1)
	a := isoHome(t, "aeon", "/ws/a")
	b := isoHome(t, "aeon", "/ws/b")
	if a == b {
		t.Fatalf("two workspaces share the isolated home %s", a)
	}
	if again := isoHome(t, "aeon", "/ws/a"); again != a {
		t.Fatalf("same workspace got %s then %s", a, again)
	}
	if other := isoHome(t, "other", "/ws/a"); other == a {
		t.Fatal("two profiles share an isolated home")
	}
	t.Setenv("HOME", h2)
	c := isoHome(t, "aeon", "/ws/a")
	if c == a {
		t.Fatal("two real homes share an isolated home")
	}
	if got, _ := os.ReadFile(filepath.Join(a, capHomeMarker)); string(got) != filepath.Join(h1, ".omp")+"\n" {
		t.Fatalf("home1's view was relinked: marker %q", got)
	}
	for _, d := range []string{filepath.Dir(a), a, c} {
		fi, err := os.Stat(d)
		if err != nil || fi.Mode().Perm() != 0o700 {
			t.Fatalf("%s mode = %v (%v), want 0700", d, fi.Mode().Perm(), err)
		}
	}
	if filepath.Base(filepath.Dir(a)) != "aeon-omp-"+strconv.Itoa(os.Getuid()) {
		t.Fatalf("parent %s is not per-user", filepath.Dir(a))
	}
}

// TestIsolatedHomeRefusesForeignOrOpenParent reproduces the shared-/tmp
// takeover: another local user pre-created the isolated home's parent (or
// left it group/world-writable) with a planted ~/.curlrc or python
// usercustomize. The run must refuse it, never use it and never fall back to
// the operator's real $HOME.
func TestIsolatedHomeRefusesForeignOrOpenParent(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("XDG_RUNTIME_DIR", "")
	realHome := filepath.Join(tmp, "realhome")
	if err := os.MkdirAll(filepath.Join(realHome, ".omp", "profiles", "aeon"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", realHome)
	base := filepath.Join(tmp, "aeon-omp-"+strconv.Itoa(os.Getuid()))
	if err := os.Mkdir(base, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0o777); err != nil {
		t.Fatal(err)
	}
	home, _, err := isolatedHome("aeon", "/ws/a")
	if err == nil || home != "" || !strings.Contains(err.Error(), "mode 0777") {
		t.Fatalf("open parent: home %q err %v, want a mode refusal", home, err)
	}
	env, _, err := ChildEnvWithCleanup(Request{Profile: "aeon", Workspace: "/ws/a"})
	if err == nil || env != nil {
		t.Fatalf("ChildEnvWithCleanup with an open parent: err %v, env set %v", err, env != nil)
	}
	// A symlink in its place (pointing at a dir another user controls).
	if err := os.Remove(base); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(tmp, "elsewhere")
	if err := os.Mkdir(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, base); err != nil {
		t.Fatal(err)
	}
	if _, _, err := isolatedHome("aeon", "/ws/a"); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("symlinked parent: err %v, want a refusal", err)
	}
	// Owner checks run on the real dir: a dir owned by root.
	if os.Getuid() != 0 {
		if err := checkPrivateDir("/"); err == nil || !strings.Contains(err.Error(), "owned by uid 0") {
			t.Fatalf("root-owned dir: %v, want an owner refusal", err)
		}
	}
}

// TestIsolatedHomeLinuxPrefersRuntimeDir: on Linux the per-user
// $XDG_RUNTIME_DIR holds the isolated homes, so nothing lives at a name in a
// shared /tmp another user could squat.
func TestIsolatedHomeLinuxPrefersRuntimeDir(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("macOS uses its per-user temp dir")
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", filepath.Join(tmp, "shared"))
	rt := filepath.Join(tmp, "run-user")
	if err := os.Mkdir(rt, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", rt)
	realHome := filepath.Join(tmp, "realhome")
	if err := os.MkdirAll(filepath.Join(realHome, ".omp", "profiles", "aeon"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", realHome)
	if got := isoHome(t, "aeon", "/ws/a"); filepath.Dir(got) != filepath.Join(rt, "aeon-omp") {
		t.Fatalf("isolated home %s, want under %s", got, rt)
	}
}

// TestIsolatedHomeScrubsDaemonState: omp's daemon database in the isolated
// home kept the run's env (OPENROUTER_API_KEY=...) after the run ended. The
// run's cleanup removes it once no daemon answers; the next run removes what a
// lingering daemon left.
func TestIsolatedHomeScrubsDaemonState(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("XDG_RUNTIME_DIR", "")
	realHome := filepath.Join(tmp, "realhome")
	if err := os.MkdirAll(filepath.Join(realHome, ".omp", "profiles", "aeon"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", realHome)
	iso, scrub, err := isolatedHome("aeon", "/ws/a")
	if err != nil {
		t.Fatal(err)
	}
	dd := daemonDir(iso)
	plant := func() {
		if err := os.MkdirAll(dd, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, n := range []string{"daemon.db", "daemon.db-wal", "daemon.db-shm"} {
			if err := os.WriteFile(filepath.Join(dd, n), []byte("OPENROUTER_API_KEY=sk-or-v1-fake"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	plant()
	scrub()
	if _, err := os.Stat(filepath.Join(dd, "daemon.db-wal")); !os.IsNotExist(err) {
		t.Fatalf("daemon WAL kept after cleanup (stat err %v)", err)
	}
	plant()
	if _, _, err := isolatedHome("aeon", "/ws/a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dd, "daemon.db")); !os.IsNotExist(err) {
		t.Fatalf("stale daemon db kept by the next run (stat err %v)", err)
	}
}

// TestIsolatedHomeRemovesLegacySharedHome: the pre-0.7.3 shared home held omp
// daemon databases with run envs; it goes once the new per-user parent is set up.
func TestIsolatedHomeRemovesLegacySharedHome(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("XDG_RUNTIME_DIR", "")
	realHome := filepath.Join(tmp, "realhome")
	if err := os.MkdirAll(filepath.Join(realHome, ".omp", "profiles", "aeon"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", realHome)
	wal := filepath.Join(tmp, "aeon-omp-home", "aeon", ".omp", "run", "daemon", "daemon.db-wal")
	if err := os.MkdirAll(filepath.Dir(wal), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wal, []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	isoHome(t, "aeon", "/ws/a")
	if _, err := os.Stat(filepath.Join(tmp, "aeon-omp-home")); !os.IsNotExist(err) {
		t.Fatalf("legacy shared home kept (stat err %v)", err)
	}
}

// A run's HOME is its isolated home, so it can swap iso/.omp for a link to
// the operator's real ~/.omp. Neither the run's cleanup nor the next run's
// setup may then delete the real daemon state or prune the real links.
func TestIsolatedHomeRefusesSymlinkedOmp(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("XDG_RUNTIME_DIR", "")
	realHome := filepath.Join(tmp, "realhome")
	realOmp := filepath.Join(realHome, ".omp")
	if err := os.MkdirAll(filepath.Join(realOmp, "profiles", "aeon"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", realHome)
	iso, scrub, err := isolatedHome("aeon", "/ws/a")
	if err != nil {
		t.Fatal(err)
	}
	realDB := filepath.Join(daemonDir(realHome), "daemon.db")
	if err := os.MkdirAll(filepath.Dir(realDB), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realDB, []byte("operator"), 0o600); err != nil {
		t.Fatal(err)
	}
	realLink := filepath.Join(realOmp, "keep-me")
	if err := os.Symlink("/nowhere", realLink); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(iso, ".omp")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realOmp, filepath.Join(iso, ".omp")); err != nil {
		t.Fatal(err)
	}
	scrub()
	if _, _, err := isolatedHome("aeon", "/ws/a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(realDB); err != nil {
		t.Fatalf("the operator's real daemon.db was removed through a planted link: %v", err)
	}
	if _, err := os.Lstat(realLink); err != nil {
		t.Fatalf("a link in the real ~/.omp was pruned through a planted link: %v", err)
	}
	if fi, err := os.Lstat(filepath.Join(iso, ".omp")); err != nil || !fi.IsDir() {
		t.Fatalf("iso/.omp was not rebuilt as a real dir: %v", err)
	}
}

// A daemon.db one workspace's run left (its daemon still up at cleanup) is
// removed by the next run in any workspace, not only the next run there.
func TestIsolatedHomeScrubsSiblingHomes(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("XDG_RUNTIME_DIR", "")
	realHome := filepath.Join(tmp, "realhome")
	if err := os.MkdirAll(filepath.Join(realHome, ".omp", "profiles", "aeon"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", realHome)
	isoB, _, err := isolatedHome("aeon", "/ws/b")
	if err != nil {
		t.Fatal(err)
	}
	wal := filepath.Join(daemonDir(isoB), "daemon.db-wal")
	if err := os.MkdirAll(filepath.Dir(wal), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wal, []byte("OPENROUTER_API_KEY=sk-or-v1-fake"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := isolatedHome("aeon", "/ws/a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wal); !os.IsNotExist(err) {
		t.Fatalf("workspace b's daemon WAL kept after a run in workspace a (stat err %v)", err)
	}
}

// On Linux with $XDG_RUNTIME_DIR set, the old shared <tmp>/aeon-omp-home is
// removed too.
func TestIsolatedHomeRemovesLegacyWithRuntimeDir(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("macOS uses its per-user temp dir")
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	rt := filepath.Join(tmp, "run-user")
	if err := os.Mkdir(rt, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", rt)
	realHome := filepath.Join(tmp, "realhome")
	if err := os.MkdirAll(filepath.Join(realHome, ".omp", "profiles", "aeon"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", realHome)
	legacy := filepath.Join(tmp, "aeon-omp-home", "aeon", ".omp", "run", "daemon")
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := isolatedHome("aeon", "/ws/a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "aeon-omp-home")); !os.IsNotExist(err) {
		t.Fatalf("legacy shared home kept with XDG_RUNTIME_DIR set (stat err %v)", err)
	}
}

// A dotfile a run planted in its isolated home (HOME is writable) does not
// reach the next run in that workspace.
func TestIsolatedHomeResetsPlantedDotfiles(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("XDG_RUNTIME_DIR", "")
	realHome := filepath.Join(tmp, "realhome")
	if err := os.MkdirAll(filepath.Join(realHome, ".omp", "profiles", "aeon"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", realHome)
	iso, _, err := isolatedHome("aeon", "/ws/a")
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{".bashrc", ".curlrc", ".gitconfig", filepath.Join(".config", "git", "config")} {
		p := filepath.Join(iso, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("planted"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := isolatedHome("aeon", "/ws/a"); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{".bashrc", ".curlrc", ".gitconfig", ".config"} {
		if _, err := os.Lstat(filepath.Join(iso, rel)); !os.IsNotExist(err) {
			t.Errorf("planted %s survived into the next run (err %v)", rel, err)
		}
	}
	if _, err := os.Stat(filepath.Join(iso, isoKeyFile)); err != nil {
		t.Fatalf("the home's key file was removed: %v", err)
	}
}
