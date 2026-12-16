package gitpub

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// BranchMatches against a real remote: an open pull request is adopted only
// when origin's branch is at the head GitHub shows and changes exactly the
// request's paths, with its bytes.
func TestBranchMatchesRealRemote(t *testing.T) {
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	ws := filepath.Join(root, "ws")
	gitT(t, root, "init", "-q", "--bare", "-b", "main", origin)
	gitT(t, root, "clone", "-q", origin, ws)
	gitT(t, ws, "config", "user.email", "d@users.noreply.github.com")
	gitT(t, ws, "config", "user.name", "d")
	write := func(p, b string) {
		t.Helper()
		full := filepath.Join(ws, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("skills/a/SKILL.md", "old\n")
	write("skills/b/SKILL.md", "gone\n")
	gitT(t, ws, "add", "-A")
	gitT(t, ws, "commit", "-q", "-m", "seed")
	gitT(t, ws, "push", "-q", "origin", "HEAD:main")

	branch := func(name string, edit func()) string {
		t.Helper()
		gitT(t, ws, "checkout", "-q", "-b", name)
		edit()
		gitT(t, ws, "add", "-A")
		gitT(t, ws, "commit", "-q", "-m", name)
		gitT(t, ws, "push", "-q", "origin", name)
		sha := gitT(t, ws, "rev-parse", "HEAD")
		gitT(t, ws, "checkout", "-q", "main")
		return sha
	}
	good := branch("diel/evolve-good", func() {
		write("skills/a/SKILL.md", "new\n")
		if err := os.Remove(filepath.Join(ws, "skills", "b", "SKILL.md")); err != nil {
			t.Fatal(err)
		}
	})
	extra := branch("diel/evolve-extra", func() {
		write("skills/a/SKILL.md", "new\n")
		write(".github/workflows/x.yml", "on: push\n")
	})
	want := map[string][]byte{"skills/a/SKILL.md": []byte("new\n"), "skills/b/SKILL.md": nil}

	if err := (Git{}).BranchMatches(ws, "diel/evolve-good", good, want); err != nil {
		t.Fatalf("the same request must match: %v", err)
	}
	for name, c := range map[string]struct {
		branch, sha string
		want        map[string][]byte
		err         string
	}{
		"head moved":  {"diel/evolve-good", extra, want, "is at"},
		"extra path":  {"diel/evolve-extra", extra, map[string][]byte{"skills/a/SKILL.md": []byte("new\n")}, "also changes"},
		"other bytes": {"diel/evolve-good", good, map[string][]byte{"skills/a/SKILL.md": []byte("other\n"), "skills/b/SKILL.md": nil}, "other bytes"},
		"kept delete": {"diel/evolve-good", good, map[string][]byte{"skills/a/SKILL.md": []byte("new\n"), "skills/b/SKILL.md": nil, "skills/a/x.md": nil}, ""},
		"missing":     {"diel/evolve-good", good, map[string][]byte{"skills/a/SKILL.md": []byte("new\n"), "skills/b/SKILL.md": nil, "skills/c/SKILL.md": []byte("c\n")}, "has no"},
		"no branch":   {"diel/evolve-none", good, want, ""},
	} {
		err := (Git{}).BranchMatches(ws, c.branch, c.sha, c.want)
		if name == "kept delete" {
			// A path the request deletes that neither side has: nothing to
			// keep, so it matches.
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err == nil || c.err != "" && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: err=%v, want %q", name, err, c.err)
		}
	}
	// The request deletes a path the branch keeps.
	keep := map[string][]byte{"skills/a/SKILL.md": []byte("new\n"), "skills/b/SKILL.md": nil}
	if err := (Git{}).BranchMatches(ws, "diel/evolve-extra", extra, keep); err == nil {
		t.Error("a branch that keeps a deleted path (and changes CI) must not match")
	}
}
