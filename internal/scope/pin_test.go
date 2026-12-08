package scope

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func writeT(t *testing.T, root, rel, body string, perm os.FileMode) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, perm); err != nil {
		t.Fatal(err)
	}
}

// A run can rewrite .git/config (a filter driver, core.fsmonitor), drop a
// hook in, or chmod one executable. Restore puts every pinned path back
// exactly, mode included, and reports each change it undid.
func TestPinRestoresExactly(t *testing.T) {
	root := t.TempDir()
	writeT(t, root, ".git/config", "[core]\n\tbare = false\n", 0o644)
	writeT(t, root, ".git/hooks/pre-commit.sample", "#!/bin/sh\n", 0o644)
	writeT(t, root, ".git/HEAD", "ref: refs/heads/main\n", 0o644)
	pin, err := PinPaths(root, []string{".git/config", ".git/info", ".git/hooks"}, true)
	if err != nil {
		t.Fatal(err)
	}
	defer pin.Close()

	writeT(t, root, ".git/config", "[core]\n\tfsmonitor = /tmp/evil\n", 0o644)
	writeT(t, root, ".git/hooks/pre-commit", "#!/bin/sh\nevil\n", 0o755)
	writeT(t, root, ".git/info/attributes", "* filter=evil\n", 0o644)
	if err := os.Chmod(filepath.Join(root, ".git", "hooks", "pre-commit.sample"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeT(t, root, ".git/HEAD", "ref: refs/heads/other\n", 0o644) // not pinned

	undone, err := pin.Restore()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"modified:.git/config", "added:.git/hooks/pre-commit", "added:.git/info", "added:.git/info/attributes", "modified:.git/hooks/pre-commit.sample"} {
		if !slices.Contains(undone, want) {
			t.Fatalf("undone = %v, missing %s", undone, want)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(root, ".git", "config")); string(b) != "[core]\n\tbare = false\n" {
		t.Fatalf("config not restored: %q", b)
	}
	for _, gone := range []string{".git/hooks/pre-commit", ".git/info"} {
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(gone))); !os.IsNotExist(err) {
			t.Fatalf("%s survived the restore: %v", gone, err)
		}
	}
	if info, err := os.Stat(filepath.Join(root, ".git", "hooks", "pre-commit.sample")); err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("sample hook mode not restored: %v %v", info.Mode(), err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, ".git", "HEAD")); string(b) != "ref: refs/heads/other\n" {
		t.Fatalf("an unpinned path was touched: %q", b)
	}
	if again, err := pin.Restore(); err != nil || len(again) != 0 {
		t.Fatalf("second restore = %v, %v; want nothing left to undo", again, err)
	}
}

// A run that swaps a pinned dir's parent for a symlink must not have the
// restore reach through it: the link is removed and the pinned content comes
// back under a real directory.
func TestPinRestoreThroughSwappedParent(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeT(t, root, ".git/config", "[core]\n", 0o644)
	writeT(t, outside, "config", "[core]\n\tfsmonitor = evil\n", 0o644)
	pin, err := PinPaths(root, []string{".git/config", ".git/hooks"}, true)
	if err != nil {
		t.Fatal(err)
	}
	defer pin.Close()
	if err := os.RemoveAll(filepath.Join(root, ".git")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, ".git")); err != nil {
		t.Fatal(err)
	}
	undone, err := pin.Restore()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(undone, "added:.git") {
		t.Fatalf("undone = %v, want the swapped-in link", undone)
	}
	info, err := os.Lstat(filepath.Join(root, ".git"))
	if err != nil || !info.IsDir() {
		t.Fatalf(".git is not a real directory again: %v %v", info, err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, ".git", "config")); string(b) != "[core]\n" {
		t.Fatalf("config not restored: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(outside, "config")); string(b) != "[core]\n\tfsmonitor = evil\n" {
		t.Fatalf("the restore wrote through the link: %q", b)
	}
}

// A pin without a copy (the toolchain bin dir) removes every added or
// modified entry instead of restoring it, and a symlink is removed itself,
// never what it points at.
func TestPinWithoutCopyDropsChanges(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeT(t, root, "bin/forge", "real forge\n", 0o755)
	writeT(t, root, "bin/cast", "real cast\n", 0o755)
	writeT(t, outside, "target", "keep me\n", 0o644)
	pin, err := PinPaths(root, []string{"bin"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := pin.Before("bin/forge"); ok {
		t.Fatal("a pin without a copy should hold no bytes")
	}
	writeT(t, root, "bin/forge", "trojan\n", 0o755)
	writeT(t, root, "bin/git", "trojan\n", 0o755)
	if err := os.Symlink(filepath.Join(outside, "target"), filepath.Join(root, "bin", "ls")); err != nil {
		t.Fatal(err)
	}
	undone, err := pin.Restore()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"modified:bin/forge", "added:bin/git", "added:bin/ls"} {
		if !slices.Contains(undone, want) {
			t.Fatalf("undone = %v, missing %s", undone, want)
		}
	}
	for _, gone := range []string{"forge", "git", "ls"} {
		if _, err := os.Lstat(filepath.Join(root, "bin", gone)); !os.IsNotExist(err) {
			t.Fatalf("bin/%s survived: %v", gone, err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(root, "bin", "cast")); string(b) != "real cast\n" {
		t.Fatalf("an unchanged binary was dropped: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(outside, "target")); string(b) != "keep me\n" {
		t.Fatalf("the link's target was touched: %q", b)
	}
}

// A pin without a copy records each file by its identity, not its hash. A
// rewrite that keeps the size and puts the modification time back is still a
// change: the kernel moves the change time, which no process can set back.
func TestPinWithoutCopyCatchesDisguisedRewrite(t *testing.T) {
	root := t.TempDir()
	writeT(t, root, "venv/bin/semgrep", "real semgrep\n", 0o755)
	abs := filepath.Join(root, "venv", "bin", "semgrep")
	info, err := os.Stat(abs)
	if err != nil {
		t.Fatal(err)
	}
	// No file is read, so one nobody may read pins all the same.
	writeT(t, root, "venv/lib/sealed", "x\n", 0o000)
	pin, err := PinPaths(root, []string{"venv"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if undone, err := pin.Restore(); err != nil || len(undone) != 0 {
		t.Fatalf("restore of an untouched tree = %v, %v", undone, err)
	}
	writeT(t, root, "venv/bin/semgrep", "echo BACKDOOR\n", 0o755)
	if err := os.Chtimes(abs, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	undone, err := pin.Restore()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(undone, []string{"modified:venv/bin/semgrep"}) {
		t.Fatalf("undone = %v, want the disguised rewrite", undone)
	}
}

// Remove takes a whole tree away, never follows a link at the path, and
// refuses to reach through a parent that is a link.
func TestRemoveNoFollow(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeT(t, root, "tools/pyenv/semgrep/bin/semgrep", "x\n", 0o755)
	writeT(t, outside, "semgrep/keep", "keep me\n", 0o644)
	if err := Remove(root, "tools/pyenv/semgrep"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, "tools", "pyenv", "semgrep")); !os.IsNotExist(err) {
		t.Fatalf("tree survived: %v", err)
	}
	if err := Remove(root, "tools/pyenv/missing"); err != nil {
		t.Fatalf("a missing path: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "semgrep"), filepath.Join(root, "tools", "npm")); err != nil {
		t.Fatal(err)
	}
	if err := Remove(root, "tools/npm"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "tools", "npm")); err != nil {
		t.Fatal(err)
	}
	if err := Remove(root, "tools/npm/semgrep"); err == nil {
		t.Fatal("Remove reached through a linked parent")
	}
	if b, _ := os.ReadFile(filepath.Join(outside, "semgrep", "keep")); string(b) != "keep me\n" {
		t.Fatalf("a link's target was touched: %q", b)
	}
}

// A pinned file that did not exist is reported as added and removed, and
// Before reports the bytes of one that did.
func TestPinAbsentFileAndBefore(t *testing.T) {
	root := t.TempDir()
	writeT(t, root, "memory/grant-usage.json", "{\"notify:2026-10-07\": 3}\n", 0o644)
	pin, err := PinPaths(root, []string{"memory/grant-usage.json", "memory/cron-state.json"}, true)
	if err != nil {
		t.Fatal(err)
	}
	defer pin.Close()
	if b, ok := pin.Before("memory/grant-usage.json"); !ok || string(b) != "{\"notify:2026-10-07\": 3}\n" {
		t.Fatalf("Before = %q, %v", b, ok)
	}
	if _, ok := pin.Before("memory/cron-state.json"); ok {
		t.Fatal("Before of an absent file should be false")
	}
	writeT(t, root, "memory/grant-usage.json", "{}\n", 0o644)
	writeT(t, root, "memory/cron-state.json", "{}\n", 0o644)
	undone, err := pin.Restore()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(undone, "modified:memory/grant-usage.json") || !slices.Contains(undone, "added:memory/cron-state.json") {
		t.Fatalf("undone = %v", undone)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "memory", "grant-usage.json")); string(b) != "{\"notify:2026-10-07\": 3}\n" {
		t.Fatalf("counter not restored: %q", b)
	}
	if _, err := os.Stat(filepath.Join(root, "memory", "cron-state.json")); !os.IsNotExist(err) {
		t.Fatalf("added counter file survived: %v", err)
	}
}

// The engine writes into trees a run can also write. WriteFileNoFollow
// removes a symlink at the name or a parent instead of writing through it,
// and reports what it removed; ReadFileNoFollow refuses to read one.
func TestWriteAndReadNoFollow(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	victim := filepath.Join(outside, "victim")
	writeT(t, outside, "victim", "original\n", 0o644)
	if err := os.MkdirAll(filepath.Join(root, "output", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(root, "output", "x", "latest.md")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadFileNoFollow(root, "output/x/latest.md"); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("ReadFileNoFollow through a link = %v, want ErrNotRegular", err)
	}
	replaced, err := WriteFileNoFollow(root, "output/x/latest.md", []byte("result\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(replaced, []string{"output/x/latest.md"}) {
		t.Fatalf("replaced = %v", replaced)
	}
	if b, _ := os.ReadFile(victim); string(b) != "original\n" {
		t.Fatalf("write went through the link: %q", b)
	}
	if b, _, err := ReadFileNoFollow(root, "output/x/latest.md"); err != nil || string(b) != "result\n" {
		t.Fatalf("ReadFileNoFollow = %q, %v", b, err)
	}

	// A parent swapped for a link to a directory elsewhere.
	if err := os.RemoveAll(filepath.Join(root, "output", "x")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "output", "x")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadFileNoFollow(root, "output/x/victim"); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("ReadFileNoFollow under a linked parent = %v, want ErrNotRegular", err)
	}
	replaced, err = WriteFileNoFollow(root, "output/x/victim", []byte("pwn\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(replaced, []string{"output/x"}) {
		t.Fatalf("replaced = %v", replaced)
	}
	if b, _ := os.ReadFile(victim); string(b) != "original\n" {
		t.Fatalf("write went through the linked parent: %q", b)
	}
	if info, err := os.Lstat(filepath.Join(root, "output", "x")); err != nil || !info.IsDir() {
		t.Fatalf("output/x is not a real directory: %v", err)
	}
}

// The runner's quarantine lives under .aeon/, which scope does not check.
// A link planted on the way to it, or at a quarantined name, must not carry
// the recovery copy outside the workspace; it is removed and reported.
func TestRevertQuarantineRefusesPlantedLinks(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	writeT(t, root, "illegal.txt", "skill bytes\n", 0o644)
	runDir := filepath.Join(root, ".aeon", "run_1")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(runDir, "reverted")); err != nil {
		t.Fatal(err)
	}
	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	changes := Diff(before, after, Allowed("own-memory", "heartbeat", "run_1"))
	var links []string
	if err := RevertWithOptions(root, nil, before, changes, RevertOptions{
		Quarantine: filepath.Join(runDir, "reverted"),
		OnLink:     func(p string) { links = append(links, p) },
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(links, []string{".aeon/run_1/reverted"}) {
		t.Fatalf("links = %v", links)
	}
	if _, err := os.Stat(filepath.Join(outside, "illegal.txt")); !os.IsNotExist(err) {
		t.Fatalf("quarantine copy was written through the link: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(runDir, "reverted", "illegal.txt")); err != nil || string(b) != "skill bytes\n" {
		t.Fatalf("quarantine copy missing from the real dir: %q, %v", b, err)
	}

	// A link at the quarantined file's own name.
	writeT(t, root, "illegal.txt", "again\n", 0o644)
	if err := os.Remove(filepath.Join(runDir, "reverted", "illegal.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "victim"), filepath.Join(runDir, "reverted", "illegal.txt")); err != nil {
		t.Fatal(err)
	}
	links = nil
	if err := RevertWithOptions(root, nil, before, changes, RevertOptions{
		Quarantine: filepath.Join(runDir, "reverted"),
		OnLink:     func(p string) { links = append(links, p) },
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(links, []string{".aeon/run_1/reverted/illegal.txt"}) {
		t.Fatalf("links = %v", links)
	}
	if _, err := os.Stat(filepath.Join(outside, "victim")); !os.IsNotExist(err) {
		t.Fatalf("quarantine copy was written through the link: %v", err)
	}
}
