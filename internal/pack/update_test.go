package pack

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/merge3"
)

// gitPack makes a pack repo the tests can commit new versions to.
func gitPack(t *testing.T) (dir string, commit func(msg string) string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	dir = filepath.Join(t.TempDir(), "p")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	mustWriteFile(t, filepath.Join(dir, "pack.toml"), "name = \"p\"\nversion = \"0.1.0\"\nskills = [\"alpha\", \"beta\"]\n")
	for _, s := range []string{"alpha", "beta"} {
		mustWriteFile(t, filepath.Join(dir, "skills", s, "skill.toml"), "name = \""+s+"\"\nentrypoint = \"SKILL.md\"\n")
		mustWriteFile(t, filepath.Join(dir, "skills", s, "SKILL.md"), "# "+s+"\nline two\nline three\nline four\n")
	}
	git("init", "-q", "-b", "main")
	return dir, func(msg string) string {
		git("add", "-A")
		git("commit", "-qm", msg)
		return git("rev-parse", "HEAD")
	}
}

func TestPackUpdateMergesAndKeepsOperatorChoices(t *testing.T) {
	t.Parallel()
	src, commit := gitPack(t)
	first := commit("v1")
	url := "file://" + filepath.ToSlash(src)
	ws, _ := newWorkspace(t)
	if _, err := InstallWith(ws, url, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	// Operator: edits alpha's last line, deletes beta.
	alpha := filepath.Join(ws, "skills", "alpha", "SKILL.md")
	mustWriteFile(t, alpha, "# alpha\nline two\nline three\nmy line four\n")
	if err := os.RemoveAll(filepath.Join(ws, "skills", "beta")); err != nil {
		t.Fatal(err)
	}
	// Pack v2: alpha's title changes, beta changes, a new skill gamma, and
	// alpha now wants a write path.
	mustWriteFile(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# Alpha v2\nline two\nline three\nline four\n")
	mustWriteFile(t, filepath.Join(src, "skills", "beta", "SKILL.md"), "# beta v2\n")
	mustWriteFile(t, filepath.Join(src, "skills", "gamma", "skill.toml"), "name = \"gamma\"\nentrypoint = \"SKILL.md\"\n")
	mustWriteFile(t, filepath.Join(src, "skills", "gamma", "SKILL.md"), "# gamma\n")
	mustWriteFile(t, filepath.Join(src, "pack.toml"), "name = \"p\"\nversion = \"0.2.0\"\nskills = [\"alpha\", \"beta\", \"gamma\"]\n\n[permissions.alpha]\nwrite = [\"memory/alpha-ledger.json\"]\n")
	second := commit("v2")

	ctx := context.Background()
	head, err := RemoteHead(ctx, url, "")
	if err != nil || head != second {
		t.Fatalf("remote head %s %v", head, err)
	}
	dry, err := Update(ctx, ws, "p", UpdateOptions{DryRun: true})
	if err != nil || !dry.Changed {
		t.Fatalf("dry %+v %v", dry, err)
	}
	if b, _ := os.ReadFile(alpha); strings.Contains(string(b), "v2") {
		t.Fatal("dry run wrote")
	}
	res, err := Update(ctx, ws, "p", UpdateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.From != first || res.To != second || !res.Changed {
		t.Fatalf("%+v", res)
	}
	b, _ := os.ReadFile(alpha)
	if string(b) != "# Alpha v2\nline two\nline three\nmy line four\n" {
		t.Fatalf("alpha merge:\n%s", b)
	}
	if _, err := os.Stat(filepath.Join(ws, "skills", "beta")); !os.IsNotExist(err) {
		t.Fatal("a skill the operator removed came back")
	}
	if _, err := os.Stat(filepath.Join(ws, "skills", "gamma", "SKILL.md")); err != nil {
		t.Fatal("new skill not installed")
	}
	cfg, _ := os.ReadFile(filepath.Join(ws, "aeon.toml"))
	if !strings.Contains(string(cfg), "[skills.gamma]") || strings.Contains(string(cfg), "alpha-ledger") {
		t.Fatalf("aeon.toml after update:\n%s", cfg)
	}
	notes := strings.Join(res.Notes, "\n")
	if !strings.Contains(notes, "alpha-ledger") || !strings.Contains(notes, "skills/beta") {
		t.Fatalf("notes:\n%s", notes)
	}
	lock, _ := LoadLock(ws)
	if lock.Packs[0].Commit != second || lock.Packs[0].Version != "0.2.0" {
		t.Fatalf("lock %+v", lock.Packs[0])
	}
	// The pristine copy is the new version now: the next update's base.
	if b, _ := os.ReadFile(filepath.Join(ws, "packs", "p", "skills", "alpha", "SKILL.md")); !strings.Contains(string(b), "Alpha v2") {
		t.Fatal("pristine copy not refreshed")
	}
	again, err := Update(ctx, ws, "p", UpdateOptions{})
	if err != nil || again.Changed {
		t.Fatalf("second update %+v %v", again, err)
	}
}

func TestPackUpdateConflict(t *testing.T) {
	t.Parallel()
	src, commit := gitPack(t)
	commit("v1")
	url := "file://" + filepath.ToSlash(src)
	ws, _ := newWorkspace(t)
	if _, err := InstallWith(ws, url, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	alpha := filepath.Join(ws, "skills", "alpha", "SKILL.md")
	mustWriteFile(t, alpha, "# mine\nline two\nline three\nline four\n")
	mustWriteFile(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# theirs\nline two\nline three\nline four\n")
	commit("v2")
	res, err := Update(context.Background(), ws, "p", UpdateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Conflicts) != 1 || res.Conflicts[0] != "skills/alpha/SKILL.md" {
		t.Fatalf("conflicts %v", res.Conflicts)
	}
	b, _ := os.ReadFile(alpha)
	if !merge3.HasMarkers(b) {
		t.Fatalf("no markers:\n%s", b)
	}
}

func TestPinnedPackStays(t *testing.T) {
	t.Parallel()
	src, commit := gitPack(t)
	first := commit("v1")
	url := "file://" + filepath.ToSlash(src)
	ws, _ := newWorkspace(t)
	if _, err := InstallWith(ws, url, first, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# new\n")
	commit("v2")
	res, err := Update(context.Background(), ws, "p", UpdateOptions{})
	if err != nil || res.Changed {
		t.Fatalf("a pinned pack moved: %+v %v", res, err)
	}
	if CatalogSource("examples/security") != "examples/security" || CatalogSource("/x/y/examples/crypto") != "examples/crypto" || CatalogSource(url) != "" {
		t.Fatal("catalog source")
	}
}

// A pack that starts shipping a skill the operator already had under the same
// name keeps the operator's copy: with no base, a merge would write conflict
// markers into skill.toml and the whole update would fail to install.
func TestPackUpdateAdoptsSameNamedSkill(t *testing.T) {
	t.Parallel()
	src, commit := gitPack(t)
	commit("v1")
	url := "file://" + filepath.ToSlash(src)
	ws, _ := newWorkspace(t)
	if _, err := InstallWith(ws, url, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	mine := "name = \"gamma\"\nentrypoint = \"SKILL.md\"\n# operator's own\n"
	mustWriteFile(t, filepath.Join(ws, "skills", "gamma", "skill.toml"), mine)
	mustWriteFile(t, filepath.Join(ws, "skills", "gamma", "SKILL.md"), "# my gamma\n")
	mustWriteFile(t, filepath.Join(src, "skills", "gamma", "skill.toml"), "name = \"gamma\"\nentrypoint = \"SKILL.md\"\ncyber_access_program = \"daybreak_blue\"\n")
	mustWriteFile(t, filepath.Join(src, "skills", "gamma", "SKILL.md"), "# pack gamma\n")
	mustWriteFile(t, filepath.Join(src, "pack.toml"), "name = \"p\"\nversion = \"0.2.0\"\nskills = [\"alpha\", \"beta\", \"gamma\"]\n")
	second := commit("v2")

	ctx := context.Background()
	res, err := Update(ctx, ws, "p", UpdateOptions{})
	if err != nil {
		t.Fatalf("update failed: %v", err)
	}
	if len(res.Conflicts) != 0 {
		t.Fatalf("conflicts %v, want none", res.Conflicts)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "skills", "gamma", "skill.toml")); string(b) != mine {
		t.Fatalf("operator's skill.toml changed:\n%s", b)
	}
	if !strings.Contains(strings.Join(res.Notes, "\n"), "skills/gamma: the pack now ships a skill you already had") {
		t.Fatalf("notes %v", res.Notes)
	}
	lock, _ := LoadLock(ws)
	if lock.Packs[0].Commit != second || !strings.Contains(strings.Join(lock.Packs[0].Skills, ","), "gamma") {
		t.Fatalf("lock %+v", lock.Packs[0])
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "packs", "p", "skills", "gamma", "SKILL.md")); string(b) != "# pack gamma\n" {
		t.Fatalf("pristine copy %q, want the pack's", b)
	}
	// The next pack change merges against that pristine copy as usual.
	mustWriteFile(t, filepath.Join(src, "skills", "gamma", "SKILL.md"), "# pack gamma v3\n")
	commit("v3")
	res, err = Update(ctx, ws, "p", UpdateOptions{})
	if err != nil || len(res.Conflicts) != 1 || res.Conflicts[0] != "skills/gamma/SKILL.md" {
		t.Fatalf("v3 update %+v %v, want a normal SKILL.md conflict", res, err)
	}
}

// A conflicting skill.toml keeps the operator's copy (markers would make it
// unreadable and fail the whole pack), and a second update over unresolved
// markers refuses instead of nesting them.
func TestPackUpdateTomlConflictAndLeftoverMarkers(t *testing.T) {
	t.Parallel()
	src, commit := gitPack(t)
	commit("v1")
	url := "file://" + filepath.ToSlash(src)
	ws, _ := newWorkspace(t)
	if _, err := InstallWith(ws, url, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	toml := filepath.Join(ws, "skills", "alpha", "skill.toml")
	mine := "name = \"alpha\"\nentrypoint = \"SKILL.md\"\nmodel = \"small\"\n"
	mustWriteFile(t, toml, mine)
	mustWriteFile(t, filepath.Join(src, "skills", "alpha", "skill.toml"), "name = \"alpha\"\nentrypoint = \"SKILL.md\"\nmodel = \"large\"\n")
	alpha := filepath.Join(ws, "skills", "alpha", "SKILL.md")
	mustWriteFile(t, alpha, "# mine\nline two\nline three\nline four\n")
	mustWriteFile(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# theirs\nline two\nline three\nline four\n")
	commit("v2")
	ctx := context.Background()
	res, err := Update(ctx, ws, "p", UpdateOptions{})
	if err != nil {
		t.Fatalf("update failed: %v", err)
	}
	if b, _ := os.ReadFile(toml); string(b) != mine {
		t.Fatalf("skill.toml changed:\n%s", b)
	}
	if !strings.Contains(strings.Join(res.Notes, "\n"), "skills/alpha/skill.toml: you and the pack both changed") {
		t.Fatalf("notes %v", res.Notes)
	}
	if len(res.Conflicts) != 1 || res.Conflicts[0] != "skills/alpha/SKILL.md" {
		t.Fatalf("conflicts %v", res.Conflicts)
	}
	mustWriteFile(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# theirs v3\nline two\nline three\nline four\n")
	commit("v3")
	if _, err := Update(ctx, ws, "p", UpdateOptions{}); err == nil || !strings.Contains(err.Error(), "conflict markers") {
		t.Fatalf("update over markers: %v", err)
	}
	if b, _ := os.ReadFile(alpha); strings.Count(string(b), "<<<<<<<") != 1 {
		t.Fatalf("markers nested:\n%s", b)
	}
}

// A pack whose new version raises a skill's risk says so when aeon.toml
// still has the old value.
func TestPackUpdateNotesAStricterRisk(t *testing.T) {
	t.Parallel()
	src, commit := gitPack(t)
	mustWriteFile(t, filepath.Join(src, "skills", "alpha", "skill.toml"), "name = \"alpha\"\nentrypoint = \"SKILL.md\"\nrisk = \"high\"\n")
	commit("v1")
	url := "file://" + filepath.ToSlash(src)
	ws, _ := newWorkspace(t)
	if _, err := InstallWith(ws, url, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(src, "skills", "alpha", "skill.toml"), "name = \"alpha\"\nentrypoint = \"SKILL.md\"\nrisk = \"critical\"\n")
	commit("v2")
	res, err := Update(context.Background(), ws, "p", UpdateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(res.Notes, "\n"), `skills/alpha is now risk "critical" (aeon.toml says "high")`) {
		t.Fatalf("notes %v", res.Notes)
	}
}

// A pack that raises a skill's risk while the operator edited a line next to
// it in skill.toml: the toml conflicts and the operator's copy is kept, but
// the stricter risk still lands in it, and the note matches the file on disk.
func TestPackUpdateTomlConflictStillRaisesRisk(t *testing.T) {
	t.Parallel()
	src, commit := gitPack(t)
	mustWriteFile(t, filepath.Join(src, "skills", "alpha", "skill.toml"), "name = \"alpha\"\nentrypoint = \"SKILL.md\"\nrisk = \"medium\"\nmodel = \"standard\"\n\n[limits]\nturns = 3\n")
	commit("v1")
	url := "file://" + filepath.ToSlash(src)
	ws, _ := newWorkspace(t)
	if _, err := InstallWith(ws, url, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	toml := filepath.Join(ws, "skills", "alpha", "skill.toml")
	mustWriteFile(t, toml, "name = \"alpha\"\nentrypoint = \"SKILL.md\"\nrisk = \"medium\"\nmodel = \"strong\"\n\n[limits]\nturns = 3\n")
	mustWriteFile(t, filepath.Join(src, "skills", "alpha", "skill.toml"), "name = \"alpha\"\nentrypoint = \"SKILL.md\"\nrisk = \"critical\"\nmodel = \"fast\"\n\n[limits]\nturns = 3\n")
	mustWriteFile(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha v2\nline two\nline three\nline four\n")
	commit("v2")
	res, err := Update(context.Background(), ws, "p", UpdateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	d, err := readSkillDefaults(filepath.Join(ws, "skills", "alpha"))
	if err != nil {
		t.Fatalf("skill.toml after update: %v", err)
	}
	if d.Risk != "critical" {
		b, _ := os.ReadFile(toml)
		t.Fatalf("risk on disk %q, want the pack's stricter critical:\n%s\nnotes %v", d.Risk, b, res.Notes)
	}
	if b, _ := os.ReadFile(toml); !strings.Contains(string(b), `model = "strong"`) {
		t.Fatalf("operator's model edit lost:\n%s", b)
	}
	notes := strings.Join(res.Notes, "\n")
	if !strings.Contains(notes, `risk "critical"`) {
		t.Fatalf("notes %v", res.Notes)
	}
}

// The note compares aeon.toml with the skill.toml left on disk: a kept
// operator copy that already says critical needs no note about the pack.
func TestPackUpdateRiskNoteReadsDisk(t *testing.T) {
	t.Parallel()
	src, commit := gitPack(t)
	mustWriteFile(t, filepath.Join(src, "skills", "alpha", "skill.toml"), "name = \"alpha\"\nentrypoint = \"SKILL.md\"\nrisk = \"low\"\n")
	commit("v1")
	url := "file://" + filepath.ToSlash(src)
	ws, _ := newWorkspace(t)
	if _, err := InstallWith(ws, url, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	// Both moved the risk line (operator medium, pack high): it conflicts,
	// the operator's copy is kept, and the stricter high is set in it.
	mustWriteFile(t, filepath.Join(ws, "skills", "alpha", "skill.toml"), "name = \"alpha\"\nentrypoint = \"SKILL.md\"\nrisk = \"medium\"\n")
	mustWriteFile(t, filepath.Join(src, "skills", "alpha", "skill.toml"), "name = \"alpha\"\nentrypoint = \"SKILL.md\"\nrisk = \"high\"\n")
	commit("v2")
	res, err := Update(context.Background(), ws, "p", UpdateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	d, _ := readSkillDefaults(filepath.Join(ws, "skills", "alpha"))
	if d.Risk != "high" {
		t.Fatalf("risk on disk %q", d.Risk)
	}
	if !strings.Contains(strings.Join(res.Notes, "\n"), `skills/alpha is now risk "high"`) {
		t.Fatalf("notes %v", res.Notes)
	}
}

func TestKeepWithStricterRisk(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ ours, theirs, want string }{
		{"name = \"a\"\n# note\n[limits]\nrisk = 1\n", "risk = \"high\"\n", "name = \"a\"\n# note\nrisk = \"high\"\n[limits]\nrisk = 1\n"},
		{"name = \"a\"", "risk = \"high\"\n", "name = \"a\"\nrisk = \"high\"\n"},
		{"risk = \"critical\"\n", "risk = \"high\"\n", ""},
		{"risk=\"low\" # was\n", "risk = \"medium\"\n", "risk = \"medium\"\n"},
	} {
		got, _, err := keepWithStricterRisk([]byte(c.ours), []byte(c.theirs))
		if err != nil || string(got) != c.want {
			t.Errorf("ours %q theirs %q: got %q %v, want %q", c.ours, c.theirs, got, err, c.want)
		}
	}
	if _, _, err := keepWithStricterRisk([]byte("risk = \"\"\"\nlow\"\"\"\n"), []byte("risk = \"high\"\n")); err == nil {
		t.Error("a risk line it cannot rewrite must be an error")
	}
}

// A pack file that documents git's conflict markers, untouched since the
// last update, does not block the next one.
func TestPackUpdateIgnoresMarkersInPristineFile(t *testing.T) {
	t.Parallel()
	src, commit := gitPack(t)
	doc := "# alpha\nA clash looks like:\n\n<<<<<<< yours\nmine\n=======\ntheirs\n>>>>>>> new\n"
	mustWriteFile(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), doc)
	commit("v1")
	url := "file://" + filepath.ToSlash(src)
	ws, _ := newWorkspace(t)
	if _, err := InstallWith(ws, url, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(src, "skills", "beta", "SKILL.md"), "# beta v2\n")
	commit("v2")
	if _, err := Update(context.Background(), ws, "p", UpdateOptions{}); err != nil {
		t.Fatalf("update refused over a pristine file: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "skills", "beta", "SKILL.md")); string(b) != "# beta v2\n" {
		t.Fatalf("beta not updated: %q", b)
	}
}
