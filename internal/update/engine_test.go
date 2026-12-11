package update

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func script(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSwapEnginesKeepsPrevAndRollsBack(t *testing.T) {
	ws := t.TempDir()
	launcher := script(t, filepath.Dir(LauncherBin(ws)), "diel", "echo old-launcher")
	self := script(t, t.TempDir(), "diel", "echo old-self")
	newBin := script(t, t.TempDir(), "new", "echo new")

	done, err := SwapEngines(ws, newBin, "v0.1.0", "v0.2.0", shaB, self, io.Discard)
	if err != nil || len(done) != 2 {
		t.Fatalf("done %v err %v", done, err)
	}
	for _, p := range []string{launcher, self} {
		if b, _ := os.ReadFile(p); !strings.Contains(string(b), "echo new") {
			t.Fatalf("%s not swapped", p)
		}
		if _, err := os.Stat(p + ".prev"); err != nil {
			t.Fatalf("%s.prev missing", p)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(ws, ".diel", "engine.ref")); strings.TrimSpace(string(b)) != "v0.2.0" {
		t.Fatalf("launcher stamp %q", b)
	}

	got, from, err := RollbackEngines(ws)
	if err != nil || len(got) != 2 || from != "v0.1.0" {
		t.Fatalf("rollback %v %s %v", got, from, err)
	}
	if b, _ := os.ReadFile(launcher); !strings.Contains(string(b), "old-launcher") {
		t.Fatal("launcher not restored")
	}
	if b, _ := os.ReadFile(filepath.Join(ws, ".diel", "engine.ref")); strings.TrimSpace(string(b)) != "v0.1.0" {
		t.Fatalf("launcher stamp after rollback %q", b)
	}
}

func TestSwapEnginesUndoesABrokenEngine(t *testing.T) {
	ws := t.TempDir()
	launcher := script(t, filepath.Dir(LauncherBin(ws)), "diel", "echo old")
	broken := script(t, t.TempDir(), "new", `[ "$1" = version ] && exit 0; echo "diel.toml does not load" >&2; exit 1`)
	if _, err := SwapEngines(ws, broken, "v0.1.0", "v0.2.0", "", "", io.Discard); err == nil {
		t.Fatal("a new engine that cannot read the workspace must not stay")
	}
	if b, _ := os.ReadFile(launcher); !strings.Contains(string(b), "echo old") {
		t.Fatal("old engine not put back")
	}
}

// A launcher rebuild after the update replaces the engine (and its .prev):
// rollback must not put back that stale .prev.
func TestRollbackSkipsAnEngineReplacedSince(t *testing.T) {
	ws := t.TempDir()
	launcher := script(t, filepath.Dir(LauncherBin(ws)), "diel", "echo old")
	newBin := script(t, t.TempDir(), "new", "echo new")
	if _, err := SwapEngines(ws, newBin, "v0.1.0", "v0.2.0", "", "", io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\necho rebuilt\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	done, _, err := RollbackEngines(ws)
	if err != nil || len(done) != 0 {
		t.Fatalf("rolled back %v (%v)", done, err)
	}
	if b, _ := os.ReadFile(launcher); !strings.Contains(string(b), "rebuilt") {
		t.Fatal("a rebuilt engine was replaced")
	}
}

// TestFetchSourceTreatsADashRefAsARef: git fetch permutes options, so without a
// "--" a lock ref like "--upload-pack=..." (owner/repo@--upload-pack=...#dir)
// is read as an option and runs over file:// or ssh. With "--" git takes it as
// a refspec and refuses it.
func TestFetchSourceTreatsADashRefAsARef(t *testing.T) {
	base := t.TempDir()
	t.Setenv("DIEL_GIT_BASE", "file://"+base)
	t.Setenv("DIEL_SOURCE_TOKEN", "")
	repo := filepath.Join(base, "o", "r.git")
	for _, args := range [][]string{{"init", "-q", repo}, {"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "x"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	marker := filepath.Join(t.TempDir(), "pwned")
	dir, _, err := FetchSource(context.Background(), "o/r", "--upload-pack=touch "+marker+"; git-upload-pack")
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
	if err == nil {
		t.Fatal("FetchSource accepted a dash-leading ref")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("git ran the injected --upload-pack command")
	}
}
