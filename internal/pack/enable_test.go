package pack

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
)

// TestSetSkillEnabledFindsTheRealHeader: the skill's name in a comment, in a
// longer skill's header, or in a sub-table must not be taken for its table,
// and the enabled line flips however it is spaced.
func TestSetSkillEnabledFindsTheRealHeader(t *testing.T) {
	t.Parallel()
	root, cfgPath := newWorkspace(t)
	body := "version = 1\n" +
		"# enable [skills.alpha] by hand\n" +
		"\n[skills.alpha-two]\nenabled=false\n" +
		"\n  [skills.alpha]   # the one\nrisk = \"low\"\n  enabled   =\tfalse # off for now\n" +
		"\n[skills.alpha.permissions]\nwrite = [\"memory/alpha.json\"]\n" +
		"\n[skills.beta]\nenabled = false\n"
	mustWriteFile(t, cfgPath, body)

	if err := SetSkillEnabled(root, "alpha", "enable"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(body, "enabled   =\tfalse # off for now", "enabled   =\ttrue # off for now", 1)
	if string(raw) != want {
		t.Fatalf("only alpha's enabled value should change:\n%s", raw)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Skill("alpha").Enabled || cfg.Skill("alpha-two").Enabled || cfg.Skill("beta").Enabled {
		t.Fatalf("alpha=%v alpha-two=%v beta=%v", cfg.Skill("alpha").Enabled, cfg.Skill("alpha-two").Enabled, cfg.Skill("beta").Enabled)
	}

	if err := SetSkillEnabled(root, "alpha", "disable"); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(cfgPath); string(raw) != body {
		t.Fatalf("disable should restore the file byte for byte:\n%s", raw)
	}
}

func TestSetSkillEnabledMissingTable(t *testing.T) {
	t.Parallel()
	root, cfgPath := newWorkspace(t)
	mustWriteFile(t, cfgPath, "version = 1\n# [skills.ghost]\n\n[skills.ghost-two]\nenabled = false\n")
	if err := SetSkillEnabled(root, "ghost", "enable"); err == nil {
		t.Fatal("a commented header or a longer name is not the skill's table")
	}
}

// TestSetSkillEnabledRefusesConfigThatWontLoad: the edit is checked by parsing
// the result, and a config that does not load is left as it was.
func TestSetSkillEnabledRefusesConfigThatWontLoad(t *testing.T) {
	t.Parallel()
	root, cfgPath := newWorkspace(t)
	body := "version = 1\n\n[skills.gamma]\nenabled = false\nrisk = \"nope\"\n"
	mustWriteFile(t, cfgPath, body)
	if err := SetSkillEnabled(root, "gamma", "enable"); err == nil {
		t.Fatal("expected a refusal for a config that does not load")
	}
	if raw, _ := os.ReadFile(cfgPath); string(raw) != body {
		t.Fatalf("refused edit wrote aeon.toml:\n%s", raw)
	}
}

func TestSkillBlockStopsAtSubTable(t *testing.T) {
	t.Parallel()
	root, cfgPath := newWorkspace(t)
	mustWriteFile(t, cfgPath, "version = 1\n# [skills.delta] notes\n\n[skills.delta]\nenabled  =  true\n\n[skills.delta.permissions]\nwrite = []\n")
	if got, want := skillBlock(cfgPath, "delta"), "[skills.delta]\nenabled  =  true\n\n"; got != want {
		t.Fatalf("skillBlock = %q, want %q", got, want)
	}
	if !enabledInConfig(cfgPath, "delta") {
		t.Fatal("enabled with wide spacing should read as enabled")
	}
	if skillBlock(filepath.Join(root, "aeon.toml"), "del") != "" {
		t.Fatal("a prefix of a skill name has no block")
	}
}

// TestReinstallKeepsPackWhenCopyFails: the pack is copied to a staging dir
// first, so a copy that fails leaves the installed packs/<name> whole.
func TestReinstallKeepsPackWhenCopyFails(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root reads a mode 000 file")
	}
	src := makePack(t, "swap", map[string]string{"swap-skill": ""}, []string{"swap-skill"}, "")
	mustWriteFile(t, filepath.Join(src, "README.md"), "v1\n")
	root, _ := newWorkspace(t)
	if _, err := InstallWith(root, src, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}

	mustWriteFile(t, filepath.Join(src, "README.md"), "v2\n")
	unreadable := filepath.Join(src, "zz-unreadable")
	mustWriteFile(t, unreadable, "x")
	if err := os.Chmod(unreadable, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o644) })
	if _, err := InstallWith(root, src, "", InstallOptions{}); err == nil {
		t.Fatal("expected the copy to fail")
	}
	raw, err := os.ReadFile(filepath.Join(root, "packs", "swap", "README.md"))
	if err != nil || string(raw) != "v1\n" {
		t.Fatalf("failed reinstall should keep the installed pack: %q %v", raw, err)
	}
	assertOnlyPacks(t, root, "lock.json", "swap")

	if err := os.Remove(unreadable); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallWith(root, src, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(root, "packs", "swap", "README.md")); string(raw) != "v2\n" {
		t.Fatalf("reinstall should swap in the new pack: %q", raw)
	}
	assertOnlyPacks(t, root, "lock.json", "swap")
}

func assertOnlyPacks(t *testing.T, root string, want ...string) {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(root, "packs"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range ents {
		got = append(got, e.Name())
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("packs/ holds %v, want %v (a staging dir left behind?)", got, want)
	}
}

// TestInstallLeavesNoHalfSkillWhenCopyFails: each new skill is copied to a
// staging dir and renamed in only once every copy is whole, so a copy that
// fails part way leaves no half skills/<name> (which the next install would
// keep as is), aeon.toml unchanged and the operator's own skill dir as it was.
func TestInstallLeavesNoHalfSkillWhenCopyFails(t *testing.T) {
	src := makePack(t, "half", map[string]string{"half-a": "", "half-b": "", "half-own": ""}, []string{"half-a", "half-b", "half-own"}, "")
	root, cfgPath := newWorkspace(t)
	own := filepath.Join(root, "skills", "half-own")
	mustWriteFile(t, filepath.Join(own, "skill.toml"), "name = \"half-own\"\nentrypoint = \"SKILL.md\"\n")
	mustWriteFile(t, filepath.Join(own, "SKILL.md"), "# edited by the operator\n")
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	// Fail the half-b copy after one file landed, the way a full disk would.
	copyFS = func(dir string, fsys fs.FS) error {
		if filepath.Base(filepath.Dir(dir)) == "skills" && strings.Contains(filepath.Base(dir), "half-b") {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# half"), 0o644); err != nil {
				return err
			}
			return errors.New("injected copy failure")
		}
		return os.CopyFS(dir, fsys)
	}
	t.Cleanup(func() { copyFS = os.CopyFS })
	if _, err := InstallWith(root, src, "", InstallOptions{}); err == nil || !strings.Contains(err.Error(), "injected copy failure") {
		t.Fatalf("expected the injected copy failure, got %v", err)
	}
	for _, sk := range []string{"half-a", "half-b"} {
		if _, err := os.Lstat(filepath.Join(root, "skills", sk)); !os.IsNotExist(err) {
			t.Fatalf("failed install left skills/%s (a half copy the next install would keep): %v", sk, err)
		}
	}
	assertOnlyDirs(t, filepath.Join(root, "skills"), "half-own")
	assertOnlyPacks(t, root)
	if raw, _ := os.ReadFile(cfgPath); string(raw) != string(before) {
		t.Fatalf("failed install changed aeon.toml:\n%s", raw)
	}
	if raw, _ := os.ReadFile(filepath.Join(own, "SKILL.md")); string(raw) != "# edited by the operator\n" {
		t.Fatalf("failed install touched the operator's skill: %q", raw)
	}

	copyFS = os.CopyFS
	if _, err := InstallWith(root, src, "", InstallOptions{}); err != nil {
		t.Fatalf("retry: %v", err)
	}
	for _, sk := range []string{"half-a", "half-b"} {
		dir := filepath.Join(root, "skills", sk)
		if !sameTree(dir, filepath.Join(src, "skills", sk)) {
			t.Fatalf("retry should copy skills/%s whole", sk)
		}
		fi, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != 0o755 {
			t.Fatalf("skills/%s mode %o, want 755 (the staged temp dir must not keep 0700)", sk, got)
		}
	}
	assertOnlyDirs(t, filepath.Join(root, "skills"), "half-a", "half-b", "half-own")
	assertOnlyPacks(t, root, "half", "lock.json")
	if raw, _ := os.ReadFile(filepath.Join(own, "SKILL.md")); string(raw) != "# edited by the operator\n" {
		t.Fatalf("install overwrote the operator's skill: %q", raw)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, sk := range []string{"half-a", "half-b", "half-own"} {
		if !hasSkillTable(string(raw), sk) {
			t.Fatalf("retry should add [skills.%s]:\n%s", sk, raw)
		}
	}
}

func assertOnlyDirs(t *testing.T, dir string, want ...string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range ents {
		got = append(got, e.Name())
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%s holds %v, want %v (a staging dir left behind?)", dir, got, want)
	}
}
