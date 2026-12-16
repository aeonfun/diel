package gitpub

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// TestOutLinesPreservesFirstLineLeadingSpace: out() TrimSpace()s the whole
// multi-line blob, which strips the leading space off git status --porcelain's
// first line whenever its status is a plain unstaged modification ("_M path" -
// a literal space in the first column). outLines must not have that bug: the
// first returned line's leading space is exactly what the real command printed.
func TestOutLinesPreservesFirstLineLeadingSpace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "user.name", "test")
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "init")
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	lines, err := outLines(dir, "status", "--porcelain", "-uall")
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 {
		t.Fatalf("want 1 line, got %d: %q", len(lines), lines)
	}
	if !strings.HasPrefix(lines[0], " M ") {
		t.Fatalf("first line lost its leading space: %q", lines[0])
	}
	if got := porcelainPath(lines[0]); got != "f.txt" {
		t.Fatalf("porcelainPath(%q) = %q, want \"f.txt\"", lines[0], got)
	}
}

// TestRefuseDirtyAcceptsWhitelistedFirstLine is the same bug at refuseDirty's
// own level, with a path realistic enough to show the corruption plainly if it
// regresses: git status's first line for a plain unstaged modification is " M
// skills/evolve/SKILL.md" (single leading space, blank first status column).
// out()'s whole-blob TrimSpace used to eat that space, shifting
// porcelainPath's fixed 3-character prefix slice by one and reporting
// "kills/evolve/SKILL.md" - which then never matched the allow-list entry for
// the real path, and a proposal was refused on its own whitelisted change.
func TestRefuseDirtyAcceptsWhitelistedFirstLine(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "user.name", "test")
	target := filepath.Join("skills", "evolve", "SKILL.md")
	abs := filepath.Join(dir, target)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte("# evolve\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "init")
	if err := os.WriteFile(abs, []byte("# evolve\n## Do not\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := refuseDirty(dir, []string{filepath.ToSlash(target)}); err != nil {
		t.Fatalf("refuseDirty refused its own whitelisted path: %v", err)
	}
}

// TestRefuseDirtyExcludesProposalsBookkeeping pins ignoreDirty's
// memory/proposals/ carve-out directly (it was previously only exercised
// indirectly). A proposal writes its own bookkeeping under
// memory/proposals/<runID>/ between the mid-run commit and this call, so an
// untracked file there must not fail the working tree. The carve-out must also
// be exact: a sibling that merely shares the prefix (memory/proposals-foo) is
// unrelated drift and must still be refused.
func TestRefuseDirtyExcludesProposalsBookkeeping(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "user.name", "test")
	if err := os.WriteFile(filepath.Join(dir, "seed.txt"), []byte("seed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "init")

	// An untracked file under memory/proposals/<runID>/ is the proposal's own
	// output and must not make refuseDirty fail.
	book := filepath.Join(dir, "memory", "proposals", "run123")
	if err := os.MkdirAll(book, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(book, "paths.txt"), []byte("skills/x/SKILL.md\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := refuseDirty(dir, nil); err != nil {
		t.Fatalf("refuseDirty refused its own memory/proposals bookkeeping: %v", err)
	}

	// A sibling path that only shares the prefix (memory/proposals-foo) is not
	// covered by the carve-out and must still be refused as unrelated drift.
	sib := filepath.Join(dir, "memory", "proposals-foo")
	if err := os.MkdirAll(sib, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sib, "x.txt"), []byte("drift\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := refuseDirty(dir, nil); err == nil {
		t.Fatal("refuseDirty accepted memory/proposals-foo, but only memory/proposals/ should be excluded")
	}
}
