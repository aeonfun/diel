package tui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitPackFixture commits a one-skill pack into a fresh local repo and returns
// its file:// URL, so an install takes the real git clone path with no network.
func gitPackFixture(t *testing.T, name, skillName string) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), name)
	mustWrite(t, filepath.Join(repo, "pack.toml"), "name = \""+name+"\"\nversion = \"1.0.0\"\nskills = [\""+skillName+"\"]\n")
	mustWrite(t, filepath.Join(repo, "skills", skillName, "skill.toml"), "name = \""+skillName+"\"\nentrypoint = \"SKILL.md\"\n")
	mustWrite(t, filepath.Join(repo, "skills", skillName, "SKILL.md"), "# "+skillName+"\n")
	gitIn(t, repo, "init", "-q")
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "commit", "-q", "-m", "pack")
	return "file://" + filepath.ToSlash(repo)
}

// TestPackInstallFromGitCommitsFiles: a pack cloned by git is committed as its
// files. With the clone's .git copied into packs/<name>, git recorded packs/<name>
// as a gitlink (mode 160000) and none of the pack's content.
func TestPackInstallFromGitCommitsFiles(t *testing.T) {
	m := newPackModel(t)
	ws := m.cfg.WorkspaceDir
	url := gitPackFixture(t, "gitpack", "git-skill")
	req, err := parsePackInstall([]string{url}, ws)
	if err != nil {
		t.Fatal(err)
	}
	m, msg := runPackMsg(t, m, installPackCmd(m.cfg, req))
	if msg.action.isErr || !strings.Contains(m.status, "committed") {
		t.Fatalf("install status = %q (err=%v)", m.status, msg.action.isErr)
	}
	for _, dir := range []string{"packs/gitpack", "skills/git-skill"} {
		ls := gitIn(t, ws, "ls-files", "-s", dir)
		if ls == "" || strings.Contains(ls, "160000") {
			t.Fatalf("%s should be committed as regular files, got:\n%s", dir, ls)
		}
	}
	if ls := gitIn(t, ws, "ls-files", "-s", "packs/gitpack"); !strings.Contains(ls, "packs/gitpack/pack.toml") {
		t.Fatalf("packs/gitpack should hold pack.toml:\n%s", ls)
	}
}

// TestPackInstallCommitIsScoped: the install commit holds only what the
// install wrote. A change the operator had staged stays staged and out of it,
// and a skill dir that was already there (the operator's own work) is neither
// committed nor staged.
func TestPackInstallCommitIsScoped(t *testing.T) {
	m := newPackModel(t)
	ws := m.cfg.WorkspaceDir
	mustWrite(t, filepath.Join(ws, "notes.txt"), "operator work\n")
	gitIn(t, ws, "add", "notes.txt")
	mustWrite(t, filepath.Join(ws, "skills", "research-brief", "SKILL.md"), "# my own draft\n")

	req, _ := parsePackInstall([]string{"research"}, ws)
	m, msg := runPackMsg(t, m, installPackCmd(m.cfg, req))
	if msg.action.isErr || !strings.Contains(m.status, "committed") {
		t.Fatalf("install status = %q (err=%v)", m.status, msg.action.isErr)
	}
	files := gitIn(t, ws, "show", "--name-only", "--format=", "HEAD")
	for _, f := range strings.Split(files, "\n") {
		if f == "notes.txt" || strings.HasPrefix(f, "skills/research-brief") {
			t.Fatalf("install commit swept in operator changes:\n%s", files)
		}
	}
	if !strings.Contains(files, "packs/lock.json") || !strings.Contains(files, "aeon.toml") {
		t.Fatalf("install commit should hold the lock and aeon.toml:\n%s", files)
	}
	if got := gitIn(t, ws, "diff", "--cached", "--name-only"); got != "notes.txt" {
		t.Fatalf("staged after install = %q, want the operator's notes.txt still staged", got)
	}
	if got := gitIn(t, ws, "status", "--porcelain", "--", "skills/research-brief"); !strings.HasPrefix(got, "??") {
		t.Fatalf("the pre-existing skill dir should stay untracked, got %q", got)
	}
}

// TestPackInstallScanFindingsNotCommitted: a pack the secret scan flags is
// installed but not committed, and the status and transcript say why.
func TestPackInstallScanFindingsNotCommitted(t *testing.T) {
	m := newPackModel(t)
	ws := m.cfg.WorkspaceDir
	src := filepath.Join(t.TempDir(), "leaky")
	mustWrite(t, filepath.Join(src, "pack.toml"), "name = \"leaky\"\nskills = [\"leaky-skill\"]\n")
	mustWrite(t, filepath.Join(src, "skills", "leaky-skill", "skill.toml"), "name = \"leaky-skill\"\nentrypoint = \"SKILL.md\"\n")
	mustWrite(t, filepath.Join(src, "skills", "leaky-skill", "SKILL.md"), "token "+"ghp_"+strings.Repeat("a", 24)+"\n")
	head := gitIn(t, ws, "rev-parse", "HEAD")

	req, _ := parsePackInstall([]string{src}, ws)
	m, msg := runPackMsg(t, m, installPackCmd(m.cfg, req))
	if !msg.action.isErr || !strings.Contains(m.status, "not committed: 1 scan finding(s) - review, then commit") {
		t.Fatalf("status = %q (err=%v), want the not-committed note", m.status, msg.action.isErr)
	}
	if !strings.Contains(strings.Join(m.chatLog, "\n"), "not committed") {
		t.Fatal("the transcript should say the install was not committed")
	}
	if got := gitIn(t, ws, "rev-parse", "HEAD"); got != head {
		t.Fatal("a flagged pack must not be committed")
	}
	if _, err := os.Stat(filepath.Join(ws, "packs", "leaky")); err != nil {
		t.Fatal("the pack itself should still be installed for review")
	}
}

// TestPackRemoveCommitFailure: a remove whose commit fails says so as an
// error and leaves nothing staged, so the next unrelated commit does not pick
// up the deletions.
func TestPackRemoveCommitFailure(t *testing.T) {
	m := newPackModel(t)
	ws := m.cfg.WorkspaceDir
	req, _ := parsePackInstall([]string{"research"}, ws)
	m, _ = runPackMsg(t, m, installPackCmd(m.cfg, req))
	m.snap = load(m.cfg)
	// Engine git ignores hooks and signing, so the commit is made to fail by
	// leaving it no identity.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "EMAIL"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	_ = exec.Command("git", "-C", ws, "config", "--unset-all", "user.email").Run()
	_ = exec.Command("git", "-C", ws, "config", "--unset-all", "user.name").Run()
	gitIn(t, ws, "config", "user.useConfigOnly", "true")
	ent := m.installedPack("research")
	m, msg := runPackMsg(t, m, removePackCmd(m.cfg, *ent))
	if !msg.action.isErr || !m.statusErr || !strings.Contains(m.status, "email") {
		t.Fatalf("status = %q (err=%v), want the commit error", m.status, m.statusErr)
	}
	if got := gitIn(t, ws, "diff", "--cached", "--name-only"); got != "" {
		t.Fatalf("a failed remove commit left staged changes:\n%s", got)
	}
}

// TestPackRemoveLeavesOperatorSkillOutOfCommit: a pack that lists a skill the
// operator already had keeps it on remove, so the remove commit must not sweep
// in the operator's uncommitted edits to it, nor report it removed.
func TestPackRemoveLeavesOperatorSkillOutOfCommit(t *testing.T) {
	m := newPackModel(t)
	ws := m.cfg.WorkspaceDir
	mustWrite(t, filepath.Join(ws, "skills", "mine", "skill.toml"), "name = \"mine\"\nentrypoint = \"SKILL.md\"\n")
	mustWrite(t, filepath.Join(ws, "skills", "mine", "SKILL.md"), "# mine\n")
	gitIn(t, ws, "add", "skills/mine")
	gitIn(t, ws, "commit", "-q", "-m", "operator skill")
	src := filepath.Join(t.TempDir(), "pm")
	mustWrite(t, filepath.Join(src, "pack.toml"), "name = \"pm\"\nskills = [\"mine\", \"extra\"]\n")
	for _, sk := range []string{"mine", "extra"} {
		mustWrite(t, filepath.Join(src, "skills", sk, "skill.toml"), "name = \""+sk+"\"\nentrypoint = \"SKILL.md\"\n")
		mustWrite(t, filepath.Join(src, "skills", sk, "SKILL.md"), "# pack copy of "+sk+"\n")
	}
	req, _ := parsePackInstall([]string{src}, ws)
	m, msg := runPackMsg(t, m, installPackCmd(m.cfg, req))
	if msg.action.isErr || !strings.Contains(m.status, "committed") {
		t.Fatalf("install status = %q (err=%v)", m.status, msg.action.isErr)
	}
	m.snap = load(m.cfg)
	mustWrite(t, filepath.Join(ws, "skills", "mine", "SKILL.md"), "# mine\nuncommitted edit\n")

	ent := m.installedPack("pm")
	m, msg = runPackMsg(t, m, removePackCmd(m.cfg, *ent))
	if msg.action.isErr || !strings.Contains(m.status, "committed") {
		t.Fatalf("remove status = %q (err=%v)", m.status, msg.action.isErr)
	}
	files := "\n" + gitIn(t, ws, "show", "--name-only", "--format=", "HEAD")
	if strings.Contains(files, "\nskills/mine") || !strings.Contains(files, "\nskills/extra") {
		t.Fatalf("remove commit should drop skills/extra and leave skills/mine out:%s", files)
	}
	if out := strings.Join(msg.lines, "\n"); strings.Contains(out, " skills/mine") || !strings.Contains(out, " skills/extra") {
		t.Fatalf("remove output should name only what was removed:\n%s", out)
	}
	if got := gitIn(t, ws, "status", "--porcelain", "--", "skills/mine"); got != "M skills/mine/SKILL.md" {
		t.Fatalf("the operator's edit should stay uncommitted, got %q", got)
	}
}
