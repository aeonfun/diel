package auth

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/omp"
)

// writeFakeOMP writes an omp stand-in that answers --version and prints label
// for anything else, so a test can tell which binary ran.
func writeFakeOMP(t *testing.T, dir, label string) string {
	t.Helper()
	bin := filepath.Join(dir, "omp")
	script := "#!/bin/sh\n[ \"$1\" = \"--version\" ] && { echo omp/" + strings.TrimPrefix(omp.PinnedVersion, "v") + "; exit 0; }\necho " + label + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// usage, models and login calls run the omp a skill run would, not whatever
// is first on PATH: with AEON_OMP_PATH set, a PATH omp of another version
// used to answer `omp usage` while runs used the override (version skew).
func TestRunOMPUsesThePinnedResolver(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake omp is a POSIX shell script")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	pathDir := t.TempDir()
	writeFakeOMP(t, pathDir, "from-path")
	t.Setenv("PATH", pathDir+string(os.PathListSeparator)+"/usr/bin:/bin")

	t.Setenv(omp.PathEnv, writeFakeOMP(t, t.TempDir(), "from-override"))
	out, err := runOMP(nil, "usage", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got != "from-override" {
		t.Fatalf("runOMP ran %q, want the %s override", got, omp.PathEnv)
	}

	// With no override and no cache, PATH is still the fallback.
	t.Setenv(omp.PathEnv, "")
	out, err = runOMP(nil, "usage", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got != "from-path" {
		t.Fatalf("runOMP ran %q, want the PATH omp", got)
	}
}
