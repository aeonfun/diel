package pack_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/pack"
	// update wires pack.FetchEngine to its FetchSource, the fetch an engine
	// update uses.
	_ "github.com/aeonfun/aeon-next/internal/update"
)

// engineFixture is an engine source repo o/aeon served from a local
// AEON_GIT_BASE (no network) with examples/research at two tags, v1.0.0
// and v2.0.0. It returns the work tree, the commit behind each tag, and a git
// runner for the work tree.
func engineFixture(t *testing.T) (work string, tags map[string]string, git func(args ...string) string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	tmp := t.TempDir()
	work = filepath.Join(tmp, "work")
	git = func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
		cmd.Dir = work
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(work, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/aeon\n")
	write("examples/research/pack.toml", "name = \"research\"\nversion = \"1.0.0\"\nskills = [\"research-brief\"]\n")
	write("examples/research/skills/research-brief/skill.toml", "name = \"research-brief\"\nentrypoint = \"SKILL.md\"\n")
	write("examples/research/skills/research-brief/SKILL.md", "# research-brief v1\n")
	tags = map[string]string{}
	git("init", "-q", "-b", "main")
	git("add", "-A")
	git("commit", "-qm", "v1")
	git("tag", "v1.0.0")
	tags["v1.0.0"] = git("rev-parse", "HEAD")
	write("examples/research/pack.toml", "name = \"research\"\nversion = \"2.0.0\"\nskills = [\"research-brief\"]\n")
	write("examples/research/skills/research-brief/SKILL.md", "# research-brief v2\n")
	git("add", "-A")
	git("commit", "-qm", "v2")
	git("tag", "v2.0.0")
	tags["v2.0.0"] = git("rev-parse", "HEAD")

	base := filepath.Join(tmp, "base")
	if err := os.MkdirAll(filepath.Join(base, "o"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "clone", "-q", "--bare", work, filepath.Join(base, "o", "aeon.git")).CombinedOutput(); err != nil {
		t.Fatalf("bare clone: %v\n%s", err, out)
	}
	t.Setenv("AEON_GIT_BASE", "file://"+filepath.ToSlash(base))
	t.Setenv("AEON_SOURCE_TOKEN", "x")
	return work, tags, git
}

// engineWorkspace is a state-only workspace (no examples/) pinning o/aeon
// at ref.
func engineWorkspace(t *testing.T, ref string) string {
	t.Helper()
	ws := t.TempDir()
	setPin(t, ws, ref)
	return ws
}

func setPin(t *testing.T, ws, ref string) {
	t.Helper()
	body := "version = 1\n\n[actions]\nsource_repo = \"o/aeon\"\nsource_ref = \"" + ref + "\"\n"
	raw, err := os.ReadFile(filepath.Join(ws, "aeon.toml"))
	if err == nil {
		// Keep the [skills.*] blocks an install wrote.
		if i := strings.Index(string(raw), "\n[skills."); i >= 0 {
			body += string(raw[i:])
		}
	}
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readSkill(t *testing.T, ws string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(ws, "skills", "research-brief", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestInstallByNameFromEngineSource: in a workspace with no examples/, a
// catalog name installs from the engine source the workspace pins, the lock
// records owner/repo@ref#examples/<name> and the commit, the pack verifies
// from that source, and `pack update` follows the pin when it moves.
func TestInstallByNameFromEngineSource(t *testing.T) {
	_, tags, _ := engineFixture(t)
	ws := engineWorkspace(t, "v1.0.0")

	src := pack.ResolveSource("research", ws)
	if src != "o/aeon@v1.0.0#examples/research" {
		t.Fatalf("resolved %q", src)
	}
	ent, err := pack.InstallWith(ws, src, "", pack.InstallOptions{NonInteractive: true})
	if err != nil {
		t.Fatal(err)
	}
	if ent.Source != src || ent.Ref != "" || ent.Commit != tags["v1.0.0"] || ent.Version != "1.0.0" {
		t.Fatalf("entry %+v", ent)
	}
	if got := readSkill(t, ws); got != "# research-brief v1\n" {
		t.Fatalf("installed SKILL.md %q", got)
	}
	cfg, _ := os.ReadFile(filepath.Join(ws, "aeon.toml"))
	if !strings.Contains(string(cfg), "[skills.research-brief]\nenabled = false") {
		t.Fatalf("aeon.toml:\n%s", cfg)
	}
	lock, err := pack.LoadLock(ws)
	if err != nil || len(lock.Packs) != 1 || lock.Packs[0].Source != src || lock.Packs[0].Commit != tags["v1.0.0"] {
		t.Fatalf("lock %+v %v", lock, err)
	}
	if pack.CatalogSource(src) != "examples/research" {
		t.Fatal("an engine source is a catalog pack: it moves with the engine")
	}
	rep, err := pack.VerifyInstalledWith(ws, "research", time.Now(), pack.InstallOptions{NonInteractive: true})
	if err != nil || !rep.Passed {
		t.Fatalf("verify %+v %v", rep, err)
	}

	ctx := context.Background()
	update := func(dry bool) pack.UpdateResult {
		t.Helper()
		repo, ref := pack.EnginePin(ws)
		res, err := pack.Update(ctx, ws, "research", pack.UpdateOptions{DryRun: dry, EngineRepo: repo, EngineRef: ref})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := update(false); res.Changed {
		t.Fatalf("same pin should be up to date: %+v", res)
	}
	setPin(t, ws, "v2.0.0")
	if res := update(true); !res.Changed || res.To != tags["v2.0.0"] || readSkill(t, ws) != "# research-brief v1\n" {
		t.Fatalf("dry run %+v", res)
	}
	res := update(false)
	if !res.Changed || res.From != tags["v1.0.0"] || res.To != tags["v2.0.0"] {
		t.Fatalf("update %+v", res)
	}
	if got := readSkill(t, ws); got != "# research-brief v2\n" {
		t.Fatalf("updated SKILL.md %q", got)
	}
	lock, _ = pack.LoadLock(ws)
	if p := lock.Packs[0]; p.Source != "o/aeon@v2.0.0#examples/research" || p.Commit != tags["v2.0.0"] || p.Version != "2.0.0" {
		t.Fatalf("lock after update %+v", p)
	}
	if res := update(false); res.Changed {
		t.Fatalf("second update %+v", res)
	}
}

// TestInstallByNameRefPin: --ref moves the engine source's ref, and the lock
// records the ref the pack really came from.
func TestInstallByNameRefPin(t *testing.T) {
	_, tags, _ := engineFixture(t)
	ws := engineWorkspace(t, "v2.0.0")
	ent, err := pack.InstallWith(ws, pack.ResolveSource("research", ws), "v1.0.0", pack.InstallOptions{NonInteractive: true})
	if err != nil {
		t.Fatal(err)
	}
	if ent.Source != "o/aeon@v1.0.0#examples/research" || ent.Ref != "" || ent.Commit != tags["v1.0.0"] {
		t.Fatalf("entry %+v", ent)
	}
	if got := readSkill(t, ws); got != "# research-brief v1\n" {
		t.Fatalf("installed SKILL.md %q", got)
	}
}

// TestInstallFromGitSubdir: a git URL ending in #<dir> installs the pack in
// that directory of the repo, the lock keeps the URL as given, and `pack
// update` follows the branch from the same place. A dir outside the repo or
// missing from it is refused.
func TestInstallFromGitSubdir(t *testing.T) {
	work, tags, git := engineFixture(t)
	git("checkout", "-q", "v1.0.0")
	git("checkout", "-q", "-b", "dev")
	url := "file://" + filepath.ToSlash(work) + "#examples/research"
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ent, err := pack.InstallWith(ws, url, "dev", pack.InstallOptions{NonInteractive: true})
	if err != nil {
		t.Fatal(err)
	}
	if ent.Source != url || ent.Ref != "dev" || ent.Commit != tags["v1.0.0"] || readSkill(t, ws) != "# research-brief v1\n" {
		t.Fatalf("entry %+v", ent)
	}
	if _, err := os.Stat(filepath.Join(ws, "packs", "research", "pack.toml")); err != nil {
		t.Fatal("the pack copy should be the subdirectory, not the repo root")
	}
	git("merge", "-q", "--ff-only", "main")
	ctx := context.Background()
	if head, err := pack.RemoteHead(ctx, url, "dev"); err != nil || head != tags["v2.0.0"] {
		t.Fatalf("remote head %s %v", head, err)
	}
	res, err := pack.Update(ctx, ws, "research", pack.UpdateOptions{InstallOptions: pack.InstallOptions{NonInteractive: true}})
	if err != nil || !res.Changed || res.To != tags["v2.0.0"] || readSkill(t, ws) != "# research-brief v2\n" {
		t.Fatalf("update %+v %v", res, err)
	}
	lock, _ := pack.LoadLock(ws)
	if p := lock.Packs[0]; p.Source != url || p.Commit != tags["v2.0.0"] {
		t.Fatalf("lock %+v", p)
	}

	// out points at the work tree's examples/, outside the clone a fetch makes.
	if err := os.Symlink(filepath.Join(work, "examples"), filepath.Join(work, "out")); err != nil {
		t.Fatal(err)
	}
	git("add", "out")
	git("commit", "-qm", "link")
	for sub, want := range map[string]string{
		"../work":          "not a directory inside the repo",
		"/etc":             "not a directory inside the repo",
		".git":             "not a directory inside the repo",
		"examples/missing": "no examples/missing in the repo",
		"out/research":     "leaves the repo",
	} {
		_, err := pack.InstallWith(engineWorkspace(t, "v1.0.0"), "file://"+filepath.ToSlash(work)+"#"+sub, "dev", pack.InstallOptions{NonInteractive: true})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("#%s: %v, want %q", sub, err, want)
		}
	}
}

// TestEngineSourcePackMovesWithEngineUpdate: an engine update hands the new
// engine tree in as CatalogRoot; a pack fetched from the engine source updates
// from it and the lock records the engine version it now matches.
func TestEngineSourcePackMovesWithEngineUpdate(t *testing.T) {
	work, _, _ := engineFixture(t)
	ws := engineWorkspace(t, "v1.0.0")
	if _, err := pack.InstallWith(ws, pack.ResolveSource("research", ws), "", pack.InstallOptions{NonInteractive: true}); err != nil {
		t.Fatal(err)
	}
	res, err := pack.Update(context.Background(), ws, "research", pack.UpdateOptions{CatalogRoot: work, EngineRepo: "o/aeon", EngineRef: "v2.0.0", InstallOptions: pack.InstallOptions{NonInteractive: true}})
	if err != nil || !res.Changed || res.To != "v2.0.0" || readSkill(t, ws) != "# research-brief v2\n" {
		t.Fatalf("update %+v %v", res, err)
	}
	lock, _ := pack.LoadLock(ws)
	if p := lock.Packs[0]; p.Source != "o/aeon@v2.0.0#examples/research" || p.Version != "2.0.0" {
		t.Fatalf("lock %+v", p)
	}
}
