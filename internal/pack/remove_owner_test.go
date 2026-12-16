package pack

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const operatorBlock = "\n[skills.mine]\nenabled = true\nschedule = \"0 7 * * *\"\nruntime = \"any\"\n"

// operatorSkill puts a skill the operator wrote by hand, and its settings, in
// the workspace before any pack is installed.
func operatorSkill(t *testing.T, root, cfgPath string) {
	t.Helper()
	mustWriteFile(t, filepath.Join(root, "skills", "mine", "skill.toml"), "name = \"mine\"\nentrypoint = \"SKILL.md\"\nruntime = \"any\"\n")
	mustWriteFile(t, filepath.Join(root, "skills", "mine", "SKILL.md"), "# mine\nwritten by the operator\n")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, cfgPath, string(raw)+operatorBlock)
}

// untrackLock makes the lock look like one from before ownership was recorded.
func untrackLock(t *testing.T, root string) {
	t.Helper()
	var lock map[string]any
	raw, err := os.ReadFile(LockPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &lock); err != nil {
		t.Fatal(err)
	}
	for _, p := range lock["packs"].([]any) {
		delete(p.(map[string]any), "tracked")
		delete(p.(map[string]any), "owned_dirs")
		delete(p.(map[string]any), "owned_blocks")
	}
	out, _ := json.Marshal(lock)
	mustWriteFile(t, LockPath(root), string(out))
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func overlapPack(t *testing.T) string {
	t.Helper()
	return makePack(t, "pm", map[string]string{"mine": "runtime = \"any\"\n", "extra": "runtime = \"any\"\n"}, []string{"mine", "extra"}, "")
}

func assertOperatorSkillKept(t *testing.T, root, cfgPath string) {
	t.Helper()
	if b, err := os.ReadFile(filepath.Join(root, "skills", "mine", "SKILL.md")); err != nil || !strings.Contains(string(b), "written by the operator") {
		t.Fatalf("the operator's skill was removed or replaced: %q, %v", b, err)
	}
	raw, _ := os.ReadFile(cfgPath)
	if !strings.Contains(string(raw), "[skills.mine]") || !strings.Contains(string(raw), `schedule = "0 7 * * *"`) {
		t.Fatalf("the operator's [skills.mine] block was removed:\n%s", raw)
	}
}

func assertPackSkillGone(t *testing.T, root, cfgPath string) {
	t.Helper()
	if exists(filepath.Join(root, "skills", "extra")) {
		t.Fatal("the pack's own skill dir was left behind")
	}
	raw, _ := os.ReadFile(cfgPath)
	if strings.Contains(string(raw), "[skills.extra]") {
		t.Fatalf("the pack's own [skills.extra] block was left behind:\n%s", raw)
	}
}

// pack remove must delete only what the install created. A skill the operator
// already had, and its schedule, are kept even when the pack lists the name.
func TestRemoveKeepsASkillTheOperatorOwned(t *testing.T) {
	t.Parallel()
	root, cfgPath := newWorkspace(t)
	operatorSkill(t, root, cfgPath)
	if _, err := InstallWith(root, overlapPack(t), "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Remove(root, "pm"); err != nil {
		t.Fatal(err)
	}
	assertOperatorSkillKept(t, root, cfgPath)
	assertPackSkillGone(t, root, cfgPath)
}

// A reinstall sees the skill dirs its first install created already in place;
// it must not forget that they are the pack's.
func TestRemoveAfterReinstallStillOwnsItsSkills(t *testing.T) {
	t.Parallel()
	root, cfgPath := newWorkspace(t)
	operatorSkill(t, root, cfgPath)
	src := overlapPack(t)
	for i := 0; i < 2; i++ {
		if _, err := InstallWith(root, src, "", InstallOptions{}); err != nil {
			t.Fatalf("install %d: %v", i, err)
		}
	}
	if _, err := Remove(root, "pm"); err != nil {
		t.Fatal(err)
	}
	assertOperatorSkillKept(t, root, cfgPath)
	assertPackSkillGone(t, root, cfgPath)
}

// A lock written before ownership was recorded has no such data. Remove then
// deletes a skill only when it is still byte for byte the pack's copy.
func TestRemoveWithAnOlderLockOnlyDeletesUnmodifiedCopies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		edit     bool
		wantGone bool
	}{{"unmodified", false, true}, {"edited by the operator", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			root, cfgPath := newWorkspace(t)
			operatorSkill(t, root, cfgPath)
			if _, err := InstallWith(root, overlapPack(t), "", InstallOptions{}); err != nil {
				t.Fatal(err)
			}
			untrackLock(t, root)
			if tc.edit {
				mustWriteFile(t, filepath.Join(root, "skills", "extra", "SKILL.md"), "# extra\nedited after install\n")
			}
			if _, err := Remove(root, "pm"); err != nil {
				t.Fatal(err)
			}
			assertOperatorSkillKept(t, root, cfgPath)
			if tc.wantGone {
				assertPackSkillGone(t, root, cfgPath)
			} else if !exists(filepath.Join(root, "skills", "extra")) {
				t.Fatal("a skill the operator edited was deleted")
			}
		})
	}
}

// Remove reports what it really deleted, so a caller commits and names only
// that and never the operator's own skill the pack also lists.
func TestRemoveReportsOnlyWhatItDeleted(t *testing.T) {
	t.Parallel()
	root, cfgPath := newWorkspace(t)
	operatorSkill(t, root, cfgPath)
	if _, err := InstallWith(root, overlapPack(t), "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	rm, err := Remove(root, "pm")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rm.Dirs, []string{"extra"}) || !slices.Equal(rm.Blocks, []string{"extra"}) {
		t.Fatalf("Remove reported %+v, want only extra's dir and block", rm)
	}
}

// With an older lock, a pack skill whose folder the operator deleted still has
// its [skills.<name>] block stripped, as it was before ownership was recorded.
func TestRemoveWithAnOlderLockStripsTheBlockOfADeletedFolder(t *testing.T) {
	t.Parallel()
	root, cfgPath := newWorkspace(t)
	operatorSkill(t, root, cfgPath)
	if _, err := InstallWith(root, overlapPack(t), "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	untrackLock(t, root)
	if err := os.RemoveAll(filepath.Join(root, "skills", "extra")); err != nil {
		t.Fatal(err)
	}
	rm, err := Remove(root, "pm")
	if err != nil {
		t.Fatal(err)
	}
	assertOperatorSkillKept(t, root, cfgPath)
	assertPackSkillGone(t, root, cfgPath)
	if !slices.Equal(rm.Blocks, []string{"extra"}) || len(rm.Dirs) != 0 {
		t.Fatalf("Remove reported %+v, want only extra's block", rm)
	}
}

// A reinstall over an older lock starts recording ownership, judged once by
// the same byte match, so the skill is the pack's to remove afterwards.
func TestReinstallOverAnOlderLockStartsTracking(t *testing.T) {
	t.Parallel()
	root, cfgPath := newWorkspace(t)
	operatorSkill(t, root, cfgPath)
	src := overlapPack(t)
	if _, err := InstallWith(root, src, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	untrackLock(t, root)
	if _, err := InstallWith(root, src, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	lock, err := LoadLock(root)
	if err != nil || len(lock.Packs) != 1 {
		t.Fatalf("lock %+v %v", lock, err)
	}
	if e := lock.Packs[0]; !e.Tracked || !slices.Equal(e.OwnedDirs, []string{"extra"}) || !slices.Equal(e.OwnedBlocks, []string{"extra"}) {
		t.Fatalf("reinstall over an older lock recorded %+v, want extra owned and mine not", e)
	}
	if _, err := Remove(root, "pm"); err != nil {
		t.Fatal(err)
	}
	assertOperatorSkillKept(t, root, cfgPath)
	assertPackSkillGone(t, root, cfgPath)
}

// A tracked lock says the install created skills/<x>, not that it is still the
// pack's copy. An edit made since is the operator's and survives pack remove,
// block included, while the pack's unedited skills go.
func TestRemoveWithATrackedLockKeepsAnEditedSkill(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"SKILL.md", "skill.toml"} {
		t.Run(file, func(t *testing.T) {
			root, cfgPath := newWorkspace(t)
			operatorSkill(t, root, cfgPath)
			src := makePack(t, "pm", map[string]string{"mine": "runtime = \"any\"\n", "extra": "runtime = \"any\"\n", "plain": "runtime = \"any\"\n"}, []string{"mine", "extra", "plain"}, "")
			if _, err := InstallWith(root, src, "", InstallOptions{}); err != nil {
				t.Fatal(err)
			}
			edited := filepath.Join(root, "skills", "extra", file)
			mustWriteFile(t, edited, "edited after install\n")
			rm, err := Remove(root, "pm")
			if err != nil {
				t.Fatal(err)
			}
			if b, err := os.ReadFile(edited); err != nil || string(b) != "edited after install\n" {
				t.Fatalf("the edited file was lost: %q, %v", b, err)
			}
			raw, _ := os.ReadFile(cfgPath)
			if !strings.Contains(string(raw), "[skills.extra]") {
				t.Fatalf("the kept skill lost its block:\n%s", raw)
			}
			if !slices.Equal(rm.Kept, []string{"extra"}) || !slices.Equal(rm.Dirs, []string{"plain"}) || !slices.Equal(rm.Blocks, []string{"plain"}) {
				t.Fatalf("Remove reported %+v, want extra kept and plain removed", rm)
			}
			if exists(filepath.Join(root, "skills", "plain")) {
				t.Fatal("the unedited sibling was left behind")
			}
			assertOperatorSkillKept(t, root, cfgPath)
		})
	}
}

func TestRemoveWithATrackedLockDeletesAnUneditedSkill(t *testing.T) {
	t.Parallel()
	root, cfgPath := newWorkspace(t)
	operatorSkill(t, root, cfgPath)
	if _, err := InstallWith(root, overlapPack(t), "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	rm, err := Remove(root, "pm")
	if err != nil {
		t.Fatal(err)
	}
	if len(rm.Kept) != 0 {
		t.Fatalf("Remove kept %v of an unedited install", rm.Kept)
	}
	assertOperatorSkillKept(t, root, cfgPath)
	assertPackSkillGone(t, root, cfgPath)
}
