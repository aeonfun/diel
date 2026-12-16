package pack

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestInstallRefusesUnsafePackNames: the pack name from pack.toml becomes
// packs/<name>, which an install clears first and a remove deletes. A name like
// ".." would be the workspace itself, so anything but a plain name is refused
// before any write.
func TestInstallRefusesUnsafePackNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"..", "../x", "a/b", "", "."} {
		root, cfg := newWorkspace(t)
		before, _ := os.ReadFile(cfg)
		src := makePack(t, "ok", map[string]string{"tool": ""}, []string{"tool"}, "")
		mustWriteFile(t, filepath.Join(src, "pack.toml"), "name = \""+name+"\"\nversion = \"0.1.0\"\nskills = [\"tool\"]\n")
		if _, err := InstallWith(root, src, "", InstallOptions{}); err == nil {
			t.Fatalf("pack name %q should be refused", name)
		}
		assertUntouched(t, root, string(before), "tool")
	}
}

// TestInstallRefusesUnsafeSkillNames: a skill name is a path under skills/ the
// same way, so "../x" in a pack's skills list is refused too.
func TestInstallRefusesUnsafeSkillNames(t *testing.T) {
	t.Parallel()
	root, cfg := newWorkspace(t)
	before, _ := os.ReadFile(cfg)
	src := makePack(t, "ok", map[string]string{"tool": ""}, []string{"tool"}, "")
	mustWriteFile(t, filepath.Join(src, "pack.toml"), "name = \"ok\"\nskills = [\"../tool\"]\n")
	if _, err := InstallWith(root, src, "", InstallOptions{}); err == nil {
		t.Fatal("skill name ../tool should be refused")
	}
	assertUntouched(t, root, string(before))
}

// TestRemoveRefusesUnsafeNames: a name from the command line or a hand-edited
// lock never reaches RemoveAll. Before the check, a lock entry named ".."
// made Remove delete the workspace.
func TestRemoveRefusesUnsafeNames(t *testing.T) {
	t.Parallel()
	root, _ := newWorkspace(t)
	mustWriteFile(t, LockPath(root), `{"packs": [{"name": ".."}, {"name": "../x"}, {"name": "a/b"}, {"name": ""}, {"name": "ok", "skills": ["../../victim"]}]}`)
	mustWriteFile(t, filepath.Join(root, "keep.txt"), "x")
	for _, name := range []string{"..", "../x", "a/b", ""} {
		if _, err := Remove(root, name); err == nil {
			t.Fatalf("Remove(%q) should be refused", name)
		}
		if _, err := VerifyInstalled(root, name, time.Now()); err == nil {
			t.Fatalf("VerifyInstalled(%q) should be refused", name)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "keep.txt")); err != nil {
		t.Fatal("a refused remove deleted workspace files")
	}
	// skills/../../victim is outside the workspace.
	victim := filepath.Join(filepath.Dir(root), "victim")
	mustWriteFile(t, filepath.Join(victim, "f"), "x")
	if _, err := Remove(root, "ok"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(victim, "f")); err != nil {
		t.Fatal("a lock skill name ../../victim must not be deleted")
	}
}
