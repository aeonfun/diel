package scope

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// caseInsensitive reports whether the filesystem under dir folds case (APFS
// by default; most Linux filesystems do not).
func caseInsensitive(t *testing.T, dir string) bool {
	t.Helper()
	p := filepath.Join(dir, "case-probe")
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(p)
	_, err := os.Stat(filepath.Join(dir, "CASE-PROBE"))
	return err == nil
}

// names lists the entry names in dir exactly as the filesystem stores them.
func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func mkfile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A run that moves .git, .aeon or .omp, by a case-only rename or to any
// other name, has the tree put back under its own name and the move reported
// as a violation (#534). Before, the scope check either missed the move,
// leaving the workspace without its repository, or reverted the tree under its
// new name, deleting it.
func TestAnchorsPutBackAMovedTree(t *testing.T) {
	for _, tc := range []struct{ from, to string }{
		{".git", ".GIT"},
		{".git", "backup"},
		{".git", "memory/heartbeat/git"},
		{".git", ".aeon/stash"},
		{".aeon", ".AEON"},
		{".omp", ".OMP"},
	} {
		t.Run(strings.ReplaceAll(tc.from+" to "+tc.to, "/", "_"), func(t *testing.T) {
			root := t.TempDir()
			for _, d := range []string{".git", ".aeon", ".omp"} {
				mkfile(t, filepath.Join(root, d, "probe"), d+"\n")
			}
			mkfile(t, filepath.Join(root, "memory", "heartbeat", "notes.md"), "x\n")
			before, err := Take(root)
			if err != nil {
				t.Fatal(err)
			}
			a, err := PinAnchors(root, []string{".git", ".aeon", ".omp"})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			to := filepath.Join(root, filepath.FromSlash(tc.to))
			if err := os.Rename(filepath.Join(root, tc.from), to); err != nil {
				t.Fatal(err)
			}
			viol, err := a.Restore()
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"moved:" + tc.from + "->" + tc.to}; !slices.Equal(viol, want) {
				t.Fatalf("violations = %v, want %v", viol, want)
			}
			if got := names(t, root); !slices.Contains(got, tc.from) {
				t.Fatalf("%s is not back under its own name: %v", tc.from, got)
			}
			if got := names(t, filepath.Dir(to)); slices.Contains(got, filepath.Base(to)) {
				t.Fatalf("%s is still there: %v", tc.to, got)
			}
			if b, err := os.ReadFile(filepath.Join(root, tc.from, "probe")); err != nil || string(b) != tc.from+"\n" {
				t.Fatalf("%s/probe = %q, %v", tc.from, b, err)
			}
			after, err := Take(root)
			if err != nil {
				t.Fatal(err)
			}
			if changes := Diff(before, after, nil); len(changes) != 0 {
				t.Fatalf("workspace not as it was: %v", changes)
			}
		})
	}
}

// What a run leaves at the name after moving the tree away is moved aside, to
// a path the scope check sees as new, and the tree is put back.
func TestAnchorsMoveAsideWhatTookTheName(t *testing.T) {
	root := t.TempDir()
	mkfile(t, filepath.Join(root, ".git", "HEAD"), "ref: refs/heads/main\n")
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	a, err := PinAnchors(root, []string{".git"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := os.Rename(filepath.Join(root, ".git"), filepath.Join(root, "backup")); err != nil {
		t.Fatal(err)
	}
	mkfile(t, filepath.Join(root, ".git", "HEAD"), "planted\n")
	viol, err := a.Restore()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(viol, []string{"moved:.git->backup"}) {
		t.Fatalf("violations = %v", viol)
	}
	if b, _ := os.ReadFile(filepath.Join(root, ".git", "HEAD")); string(b) != "ref: refs/heads/main\n" {
		t.Fatalf(".git/HEAD = %q", b)
	}
	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	if v := Violations(Diff(before, after, nil)); !slices.Equal(v, []string{"added:.git.displaced", "added:.git.displaced/HEAD"}) {
		t.Fatalf("the planted tree is not a scope violation: %v", v)
	}
}

// A tree that is gone from the workspace cannot be put back; Restore reports
// nothing for it and creates nothing in its place.
func TestAnchorsLeaveADeletedTree(t *testing.T) {
	root := t.TempDir()
	mkfile(t, filepath.Join(root, ".git", "HEAD"), "x\n")
	a, err := PinAnchors(root, []string{".git", ".omp"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := os.RemoveAll(filepath.Join(root, ".git")); err != nil {
		t.Fatal(err)
	}
	mkfile(t, filepath.Join(root, "new", "x"), "x\n")
	viol, err := a.Restore()
	if err != nil || len(viol) != 0 {
		t.Fatalf("Restore = %v, %v", viol, err)
	}
	if _, err := os.Lstat(filepath.Join(root, ".git")); !os.IsNotExist(err) {
		t.Fatalf(".git was recreated: %v", err)
	}
}

// Only a name the filesystem resolves to the protected entry is skipped. A new
// tree spelled .gİt (Turkish dotted I, which strings.ToLower maps to .git) is
// a different directory on every filesystem, and on a case-sensitive one so
// is .GIT: both are checked like any other new path.
func TestSkipIgnoresLookAlikeNames(t *testing.T) {
	root := t.TempDir()
	mkfile(t, filepath.Join(root, ".git", "HEAD"), "x\n")
	mkfile(t, filepath.Join(root, ".aeon", "run.lock"), "x\n")
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	// The e in .aеon is Cyrillic, so it is not the protected .aeon directory.
	want := []string{"added:.aеon", "added:.gİt", "added:.gİt/HEAD"}
	mkfile(t, filepath.Join(root, ".gİt", "HEAD"), "planted\n")
	mkfile(t, filepath.Join(root, ".aеon"), "planted\n")
	if !caseInsensitive(t, root) {
		mkfile(t, filepath.Join(root, ".GIT", "HEAD"), "planted\n")
		want = append([]string{"added:.GIT", "added:.GIT/HEAD"}, want...)
	}
	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	if v := Violations(Diff(before, after, nil)); !slices.Equal(v, want) {
		t.Fatalf("violations = %v, want %v", v, want)
	}
}

// A counter file under another casing is still the engine's counter when the
// filesystem resolves both names to it (on APFS a run can rename
// grant-usage.json to Grant-Usage.json). The scope check must not see it as a
// new file and revert it, which deletes the counters and resets
// max_daily_actions.
func TestCounterFileUnderAnotherCaseIsSkipped(t *testing.T) {
	for _, name := range []string{"cron-state.json", "grant-usage.json", "provider-pause.json", "provider-alerts.json"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			counter := filepath.Join(root, "memory", name)
			mkfile(t, counter, "{\"n\": 5}\n")
			before, err := Take(root)
			if err != nil {
				t.Fatal(err)
			}
			alias := filepath.Join(root, "memory", strings.ToUpper(name[:1])+name[1:])
			if caseInsensitive(t, root) {
				err = os.Rename(counter, alias)
			} else {
				// A case-sensitive filesystem has no case alias; a second
				// link to the same file is the same situation.
				err = os.Link(counter, alias)
			}
			if err != nil {
				t.Fatal(err)
			}
			after, err := Take(root)
			if err != nil {
				t.Fatal(err)
			}
			changes := Diff(before, after, Allowed("own-memory", "heartbeat", "run_x"))
			if v := Violations(changes); len(v) != 0 {
				t.Fatalf("the engine's counter file is reported as a change: %v", v)
			}
			if err := Revert(root, "", nil, before, changes); err != nil {
				t.Fatal(err)
			}
			if b, err := os.ReadFile(counter); err != nil || string(b) != "{\"n\": 5}\n" {
				t.Fatalf("counters lost: %q, %v", b, err)
			}
		})
	}
}
