package pack

import (
	"os"
	"path/filepath"
	"testing"
)

// linkWitness hard-links path to a second name. A write in place (truncate,
// then write) changes the bytes under both names; a temp file renamed over
// path leaves the witness holding the old bytes, so a crash mid-write could
// never have left path truncated.
func linkWitness(t *testing.T, path string) string {
	t.Helper()
	w := path + ".witness"
	if err := os.Link(path, w); err != nil {
		t.Skipf("hard links unsupported: %v", err)
	}
	return w
}

func TestSetSkillEnabledReplacesConfigAtomically(t *testing.T) {
	t.Parallel()
	root, cfgPath := newWorkspace(t)
	body := "version = 1\n\n[skills.alpha]\nenabled = false\n"
	mustWriteFile(t, cfgPath, body)
	w := linkWitness(t, cfgPath)
	if err := SetSkillEnabled(root, "alpha", "enable"); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(w); string(raw) != body {
		t.Fatalf("diel.toml was rewritten in place:\n%s", raw)
	}
	if raw, _ := os.ReadFile(cfgPath); string(raw) == body {
		t.Fatal("diel.toml was not updated")
	}
}

func TestSaveLockReplacesLockAtomically(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := saveLock(root, Lock{}); err != nil {
		t.Fatal(err)
	}
	old, _ := os.ReadFile(LockPath(root))
	w := linkWitness(t, LockPath(root))
	if err := saveLock(root, Lock{Packs: []Entry{{Name: "p"}}}); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(w); string(raw) != string(old) {
		t.Fatalf("lock.json was rewritten in place:\n%s", raw)
	}
	if ents, _ := os.ReadDir(filepath.Dir(LockPath(root))); len(ents) != 2 {
		t.Fatalf("a temp file was left beside lock.json: %v", ents)
	}
}
