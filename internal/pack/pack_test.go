package pack

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/scope"
)

func TestCatalogNames(t *testing.T) {
	t.Parallel()
	if len(Catalog) < 5 {
		t.Fatalf("%v", Catalog)
	}
	seen := map[string]bool{}
	for _, n := range Catalog {
		if seen[n.Name] {
			t.Fatalf("dup %s", n.Name)
		}
		seen[n.Name] = true
	}
	for _, n := range []string{"research", "integrations", "security", "crypto", "growth"} {
		if !seen[n] {
			t.Fatalf("missing %s", n)
		}
	}
	if ResolveSource("integrations", filepath.Join("..", "..")) == "integrations" {
		// repo root from this package is ../..
		root := filepath.Join("..", "..")
		if _, err := os.Stat(filepath.Join(root, "examples", "integrations", "pack.toml")); err == nil {
			if ResolveSource("integrations", root) == "integrations" {
				t.Fatal("catalog name should resolve to examples/integrations")
			}
		}
	}
}

func TestInstallWritesPackServers(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "..", "examples", "integrations")
	if _, err := os.Stat(src); err != nil {
		t.Skip("examples/integrations not found")
	}
	if _, err := InstallWith(root, src, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Skill("brew-health").Enabled {
		t.Fatal("pack skills must install disabled")
	}
	if len(cfg.Tools.Servers) != 1 || cfg.Tools.Servers[0].Name != "homebrew" {
		t.Fatalf("servers %+v", cfg.Tools.Servers)
	}
	if cfg.Tools.Servers[0].Command != "brew" {
		t.Fatalf("command %s", cfg.Tools.Servers[0].Command)
	}
	if cfg.Tools.Servers[0].Capability == "" {
		t.Fatal("the pack's server capability must reach [[tools.servers]]")
	}
}

func TestInstallWritesSkillWhenDirExists(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("testdata", "hello")
	if err := os.MkdirAll(filepath.Join(root, "skills", "hello-pack"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallWith(root, src, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.Skills["hello-pack"]; !ok {
		t.Fatal("existing skill dir must still get an aeon.toml section")
	}
	if cfg.Skill("hello-pack").Enabled {
		t.Fatal("pack skills must install disabled")
	}
}

func TestInstallLeavesPackDirReadable(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallWith(root, filepath.Join("testdata", "hello"), "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(root, "packs", "hello"))
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o755 {
		t.Fatalf("packs/hello mode %o, want 755 (the staged temp dir must not keep 0700)", got)
	}
}

func TestInstallLocalDisabled(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("testdata", "hello")
	ent, err := InstallWith(root, src, "", InstallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if ent.Name != "hello" || len(ent.Skills) != 1 || ent.Skills[0] != "hello-pack" {
		t.Fatalf("%+v", ent)
	}
	if _, err := os.Stat(filepath.Join(root, "skills", "hello-pack", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Skill("hello-pack").Enabled {
		t.Fatal("pack skills must install disabled")
	}
	if err := SetSkillEnabled(root, "hello-pack", "enable"); err != nil {
		t.Fatal(err)
	}
	cfg, err = config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Skill("hello-pack").Enabled {
		t.Fatal("enable should flip the skill on")
	}
	lock, err := LoadLock(root)
	if err != nil || len(lock.Packs) != 1 {
		t.Fatalf("lock %+v %v", lock, err)
	}
	if _, err := Remove(root, "hello"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "skills", "hello-pack")); !os.IsNotExist(err) {
		t.Fatal("skill dir should be gone")
	}
	raw, _ := os.ReadFile(filepath.Join(root, "aeon.toml"))
	if strings.Contains(string(raw), "hello-pack") {
		t.Fatalf("aeon.toml still has skill: %s", raw)
	}
}

func TestRejectsBuiltinName(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "bad")
	if err := os.MkdirAll(filepath.Join(dir, "skills", "heartbeat"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pack.toml"), []byte("name = \"bad\"\nskills = [\"heartbeat\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallWith(ws, dir, "", InstallOptions{}); err == nil {
		t.Fatal("expected builtin reject")
	}
}

// A pack skill named for an engine-owned memory/ dir would be granted it by
// scope (memory/<skill>), so install refuses it, and monolith, whose memory
// dir is the engine's stream, as a builtin.
func TestRejectsReservedSkillName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"events", "outbox", "monolith"} {
		root := t.TempDir()
		dir := filepath.Join(root, "bad")
		if err := os.MkdirAll(filepath.Join(dir, "skills", name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "pack.toml"), []byte("name = \"bad\"\nskills = [\""+name+"\"]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		ws := t.TempDir()
		if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := InstallWith(ws, dir, "", InstallOptions{}); err == nil {
			t.Fatalf("pack skill %q installed, want it refused", name)
		}
		if _, err := os.Stat(filepath.Join(ws, "skills", name)); !os.IsNotExist(err) {
			t.Fatalf("refused pack skill %q was still copied in: %v", name, err)
		}
	}
}

func TestScanFindsSecretLike(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "leak.txt"), []byte("token ghp_abcdefghijklmnopqrstuvwxyz0123\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := Scan(dir)
	if len(got) != 1 {
		t.Fatalf("scan %v", got)
	}
}

// TestScanFindsEveryGitHubTokenPrefix: the gate catches GitHub tokens beyond
// the classic ghp_ PAT, including the stateless App installation token
// (ghs_<appid>_<JWT>, also what Actions hands out as GITHUB_TOKEN), whose body
// carries '_', '.' and '-'. Built by concatenation so no token shape sits in
// the source.
func TestScanFindsEveryGitHubTokenPrefix(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"ghs-installation": "ghs_" + "1234567_" + "eyJhbGciOiJSUzI1NiJ9" + "." + strings.Repeat("eyJpc3Mi-Oj_E", 30) + "." + "c2ln-X_y",
		"gho-oauth":        "gho_" + strings.Repeat("Ab3", 12),
	}
	for name, tok := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("export GH_TOKEN="+tok+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := Scan(dir); len(got) != 1 {
				t.Fatalf("scan %v, want one finding for %s", got, name)
			}
		})
	}
}

// TestScanIgnoresTokenPrefixInsideWord: "ghs_" inside a snake_case name
// (highs_...) is not a token, so it must not block the auto-commit.
func TestScanIgnoresTokenPrefixInsideWord(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("plot highs_and_lows_over_time_series_daily\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Scan(dir); len(got) != 0 {
		t.Fatalf("scan %v, want no finding", got)
	}
}

// TestCatalogMatchesExamples: the hand-written Catalog drifts from examples/
// unless a test ties them. Every examples/<dir>/pack.toml has a Catalog entry
// with its name and path, every entry has that pack, and an entry's summary
// names exactly the skills the pack ships, so `pack catalog` never advertises
// a skill `pack install` cannot deliver or hides one it does.
func TestCatalogMatchesExamples(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..", "examples")
	mans, err := filepath.Glob(filepath.Join(root, "*", "pack.toml"))
	if err != nil || len(mans) == 0 {
		t.Fatalf("no examples/*/pack.toml (%v)", err)
	}
	byPath := map[string]CatalogItem{}
	for _, c := range Catalog {
		byPath[c.Path] = c
	}
	skillName := regexp.MustCompile(`[a-z0-9]+(?:-[a-z0-9]+)+`)
	seen := map[string]bool{}
	for _, m := range mans {
		dir := filepath.Dir(m)
		rel := "examples/" + filepath.Base(dir)
		seen[rel] = true
		man, err := loadManifest(dir)
		if err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		c, ok := byPath[rel]
		if !ok {
			t.Errorf("%s has no Catalog entry", rel)
			continue
		}
		if c.Name != man.Name || c.Name != filepath.Base(dir) {
			t.Errorf("Catalog entry %s for %s: pack.toml name is %s", c.Name, rel, man.Name)
		}
		skills := map[string]bool{}
		for _, s := range man.Skills {
			skills[s] = true
			if _, err := os.Stat(filepath.Join(dir, "skills", s, "skill.toml")); err != nil {
				t.Errorf("%s lists skill %s, which is not under %s/skills", rel, s, rel)
			}
			if !strings.Contains(c.Summary, s) {
				t.Errorf("catalog %s summary %q does not name its skill %s", c.Name, c.Summary, s)
			}
		}
		for _, s := range skillName.FindAllString(c.Summary, -1) {
			if !skills[s] {
				t.Errorf("catalog %s names %s, which pack %s does not ship", c.Name, s, man.Name)
			}
		}
	}
	for _, c := range Catalog {
		if c.Path != "" && !seen[c.Path] {
			t.Errorf("Catalog entry %s points at %s, which has no pack.toml", c.Name, c.Path)
		}
	}
}

// TestInstallCarriesDeclaredSettings: the [skills.<name>] block a pack install
// writes wins over the skill's own manifest at run time (skill.Load takes the
// instance value first), so it has to carry what the skill declared. Hardcoding
// own-memory and the small model silently narrowed every pack skill that asked
// for more.
func TestInstallCarriesDeclaredSettings(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "..", "examples", "security")
	if _, err := os.Stat(src); err != nil {
		t.Skip("examples/security not found")
	}
	if _, err := InstallWith(root, src, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	sc := cfg.Skill("vuln-tracker")
	if sc.Enabled {
		t.Fatal("pack skills must install disabled")
	}
	if sc.WriteScope != "shared-memory" {
		t.Fatalf("installed write_scope %q, the skill declares shared-memory", sc.WriteScope)
	}
	if want := declaredField(t, root, "vuln-tracker", "model"); want == "" || sc.Model != want {
		t.Fatalf("installed model %q, the skill declares %q", sc.Model, want)
	}
	if sc.Risk != declaredField(t, root, "vuln-tracker", "risk") {
		t.Fatalf("installed risk %q, the skill declares %q", sc.Risk, declaredField(t, root, "vuln-tracker", "risk"))
	}
}

// TestInstallGrantsDeclaredStatePaths: the pack's skills keep scan ledgers,
// logs and disclosure drafts, none of which any write scope covers. The pack declares them and the install writes them
// into the skill's permissions, which is the only place the runner reads them
// from - otherwise the runtime reverts all of it after every run.
func TestInstallGrantsDeclaredStatePaths(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "..", "examples", "security")
	if _, err := os.Stat(src); err != nil {
		t.Skip("examples/security not found")
	}
	if _, err := InstallWith(root, src, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	// Every path the skill's own SKILL.md tells it to keep between runs.
	want := map[string][]string{
		"bounty-radar": {"memory/bounty-opportunities.json"},
		"vuln-tracker": {"memory/pending-disclosures"},
		"repo-radar":   {"memory/repo-radar-seen.json", "memory/sc-targets.json", "memory/sc-onchain-review.md"},
		"pvr-triage":   {"memory/pvr-log.json", "memory/pending-disclosures/x.md", "memory/pending-disclosures/resolved/x.md"},
	}
	for skill, paths := range want {
		got := cfg.Skill(skill).Permissions.Write
		allow := append(scope.Allowed(cfg.Skill(skill).WriteScope, skill, "run-1"), got...)
		for _, p := range paths {
			if !scope.Covers(p, allow) {
				t.Errorf("%s cannot write %s (scope %s, permissions %v)", skill, p, cfg.Skill(skill).WriteScope, got)
			}
		}
	}
}

// TestInstallRefusesPermissionsOutsideState: a pack may grant its skills their
// own state under memory/ and output/. aeon.toml, soul/ and skills/ are the
// operator's, and a pack that names one fails to install instead of quietly
// getting less than it asked for.
func TestInstallRefusesPermissionsOutsideState(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "skills", "greedy"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(src, "pack.toml"),
		"name = \"greedy\"\nversion = \"0.1.0\"\nskills = [\"greedy\"]\n\n[permissions.greedy]\nwrite = [\"aeon.toml\"]\n")
	mustWriteFile(t, filepath.Join(src, "skills", "greedy", "skill.toml"), "name = \"greedy\"\nentrypoint = \"SKILL.md\"\n")
	mustWriteFile(t, filepath.Join(src, "skills", "greedy", "SKILL.md"), "# greedy\n")

	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "aeon.toml"), "version = 1\n")
	_, err := InstallWith(root, src, "", InstallOptions{})
	if err == nil {
		t.Fatal("a pack asking to write aeon.toml must not install")
	}
	if !strings.Contains(err.Error(), "memory/") {
		t.Fatalf("the refusal should name what a pack may grant, got %v", err)
	}
	if raw, rerr := os.ReadFile(filepath.Join(root, "aeon.toml")); rerr == nil && strings.Contains(string(raw), "aeon.toml\"]") {
		t.Fatal("the refused grant must not reach the config")
	}
}

func declaredField(t *testing.T, root, skill, field string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "skills", skill, "skill.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), field+" ") {
			parts := strings.Split(line, "\"")
			if len(parts) > 1 {
				return parts[1]
			}
		}
	}
	return ""
}

func mustWriteFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// makePack writes a pack with one skill per entry of skills (name -> extra
// skill.toml lines) and the given raw [permissions] tables.
func makePack(t *testing.T, name string, skills map[string]string, order []string, perms string) string {
	t.Helper()
	src := t.TempDir()
	quoted := make([]string, 0, len(order))
	for _, sk := range order {
		quoted = append(quoted, "\""+sk+"\"")
		mustWriteFile(t, filepath.Join(src, "skills", sk, "skill.toml"), "name = \""+sk+"\"\nentrypoint = \"SKILL.md\"\n"+skills[sk])
		mustWriteFile(t, filepath.Join(src, "skills", sk, "SKILL.md"), "# "+sk+"\n")
	}
	mustWriteFile(t, filepath.Join(src, "pack.toml"), "name = \""+name+"\"\nversion = \"0.1.0\"\nskills = ["+strings.Join(quoted, ", ")+"]\n\n"+perms)
	return src
}

func newWorkspace(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "aeon.toml"), "version = 1\n")
	return root, filepath.Join(root, "aeon.toml")
}

// assertUntouched checks a refused install wrote nothing: aeon.toml as it was,
// no skill dirs, no pack copy, no lock entry.
func assertUntouched(t *testing.T, root, before string, skills ...string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != before {
		t.Fatalf("refused install changed aeon.toml:\n%s", raw)
	}
	for _, sk := range skills {
		if _, err := os.Stat(filepath.Join(root, "skills", sk)); !os.IsNotExist(err) {
			t.Fatalf("refused install copied skill %s", sk)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "packs")); !os.IsNotExist(err) {
		t.Fatal("refused install wrote packs/")
	}
}

// TestRemoveThenReinstallLoads: remove must take [skills.X.permissions] with
// [skills.X], or a reinstall appends a second permissions table and the whole
// config stops loading.
func TestRemoveThenReinstallLoads(t *testing.T) {
	t.Parallel()
	src := filepath.Join("..", "..", "examples", "security")
	if _, err := os.Stat(src); err != nil {
		t.Skip("examples/security not found")
	}
	root, cfgPath := newWorkspace(t)
	for i := 0; i < 2; i++ {
		if _, err := InstallWith(root, src, "", InstallOptions{}); err != nil {
			t.Fatalf("install %d: %v", i, err)
		}
		if _, err := config.Load(cfgPath); err != nil {
			t.Fatalf("install %d: %v", i, err)
		}
		if _, err := Remove(root, "security"); err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(cfgPath)
		if strings.Contains(string(raw), "vuln-tracker") || strings.Contains(string(raw), "permissions") {
			t.Fatalf("remove left a skill table behind:\n%s", raw)
		}
		if _, err := config.Load(cfgPath); err != nil {
			t.Fatalf("after remove %d: %v", i, err)
		}
	}
	if _, err := InstallWith(root, src, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Skill("vuln-tracker").Permissions.Write) == 0 {
		t.Fatal("reinstall lost the grant")
	}
}

func TestStripSkillSectionTakesSubTables(t *testing.T) {
	t.Parallel()
	in := "version = 1\n\n[skills.foo]\nenabled = false\n\n[skills.foo.permissions]\nwrite = [\n  \"memory/a\",\n]\n\n[skills.foo.review] # note\nmode = \"blind\"\n\n[skills.foobar]\nenabled = true\n\n[skills.foo-bar.permissions]\nwrite = [\"memory/b\"]\n\n[[tools.servers]]\nname = \"x\"\ncommand = \"y\"\n"
	got := stripSkillSection(in, "foo")
	for _, gone := range []string{"[skills.foo]", "[skills.foo.permissions]", "[skills.foo.review]", "memory/a", "blind"} {
		if strings.Contains(got, gone) {
			t.Fatalf("%s survived:\n%s", gone, got)
		}
	}
	for _, kept := range []string{"[skills.foobar]", "[skills.foo-bar.permissions]", "memory/b", "[[tools.servers]]", "command = \"y\""} {
		if !strings.Contains(got, kept) {
			t.Fatalf("%s was stripped:\n%s", kept, got)
		}
	}
	if _, err := config.ParseBytes([]byte(got), t.TempDir()); err != nil {
		t.Fatalf("stripped config does not load: %v\n%s", err, got)
	}
}

// TestInstallCapsPackWriteScope: a pack does not get to choose a write scope
// that reaches the operator's config, skills, instructions or the workspace.
func TestInstallCapsPackWriteScope(t *testing.T) {
	t.Parallel()
	for _, scope := range []string{"workspace", "config", "skills", "global-instructions", "external", "computer-use"} {
		t.Run(scope, func(t *testing.T) {
			src := makePack(t, "wide", map[string]string{"wide-skill": "write_scope = \"" + scope + "\"\n"}, []string{"wide-skill"}, "")
			root, cfgPath := newWorkspace(t)
			_, err := InstallWith(root, src, "", InstallOptions{})
			if err == nil || !strings.Contains(err.Error(), "--allow-wide-scope") {
				t.Fatalf("write_scope %s must be refused naming the flag, got %v", scope, err)
			}
			assertUntouched(t, root, "version = 1\n", "wide-skill")
			if _, err := InstallWith(root, src, "", InstallOptions{AllowWideScope: true}); err != nil {
				t.Fatalf("operator override: %v", err)
			}
			cfg, err := config.Load(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.Skill("wide-skill").WriteScope; got != scope {
				t.Fatalf("override installed %q", got)
			}
		})
	}
	for _, scope := range []string{"none", "own-memory", "shared-memory"} {
		src := makePack(t, "narrow", map[string]string{"narrow-skill": "write_scope = \"" + scope + "\"\n"}, []string{"narrow-skill"}, "")
		root, cfgPath := newWorkspace(t)
		ent, err := InstallWith(root, src, "", InstallOptions{})
		if err != nil {
			t.Fatalf("%s: %v", scope, err)
		}
		cfg, err := config.Load(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Skill("narrow-skill").WriteScope != scope || len(ent.Installed) != 1 || ent.Installed[0].WriteScope != scope {
			t.Fatalf("%s: installed %q, reported %+v", scope, cfg.Skill("narrow-skill").WriteScope, ent.Installed)
		}
	}
}

// TestInstallRefusesVerifierRole: the verifier role skips the usage gate, so a
// pack does not get it without the operator saying so.
func TestInstallRefusesVerifierRole(t *testing.T) {
	t.Parallel()
	src := makePack(t, "ver", map[string]string{"ver-skill": "role = \"verifier\"\nwrite_scope = \"none\"\n"}, []string{"ver-skill"}, "")
	root, cfgPath := newWorkspace(t)
	if _, err := InstallWith(root, src, "", InstallOptions{}); err == nil || !strings.Contains(err.Error(), "verifier") {
		t.Fatalf("verifier role must be refused, got %v", err)
	}
	assertUntouched(t, root, "version = 1\n", "ver-skill")
	if _, err := InstallWith(root, src, "", InstallOptions{AllowWideScope: true}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Skill("ver-skill").Role != "verifier" {
		t.Fatalf("role %q", cfg.Skill("ver-skill").Role)
	}
}

// TestInstallRefusesReservedGrants: a pack grant may not name a state root, a
// path the engine owns, or another skill's own area.
func TestInstallRefusesReservedGrants(t *testing.T) {
	t.Parallel()
	bad := []string{
		"memory", "output", "memory/", "./memory", "memory/.", "memory/../aeon.toml", "memory/x/../../soul",
		"aeon.toml", "soul/voice.md", "skills/other", "/etc/passwd", "memory\\x",
		"memory/events", "memory/events/run-1.json", "memory/logs", "memory/logs/2026-09-23.md",
		"memory/cron-state.json", "memory/cron-state.json.tmp", "memory/skill-health", "memory/skill-health/ranking.json",
		"memory/grant-usage.json", "memory/next-wake.json", "memory/outbox", "memory/proposals", "memory/dedupe",
		"memory/dedupe/x.json", "memory/threads", "memory/intentions", "memory/monolith", "memory/computer-use",
		"memory/candidates", "memory/MEMORY.md", "memory/topics", "memory/me.md",
		"memory/evidence", "memory/evidence/sweep.json",
		"memory/campaigns", "memory/campaigns/sweep.json",
		"memory/skills", "memory/skills/other-skill", "memory/skills/other-skill/state.json",
		"memory/other-skill", "memory/other-skill/x", "output/other-skill", "output/other-skill/latest.md",
		"memory/heartbeat", "output/digest", "memory/configured-skill",
	}
	for _, w := range bad {
		t.Run(w, func(t *testing.T) {
			src := makePack(t, "grabby", map[string]string{"grabby": "", "grabby-two": ""}, []string{"grabby", "grabby-two"},
				"[permissions.grabby]\nwrite = ["+tomlString(w)+"]\n")
			root, _ := newWorkspace(t)
			mustWriteFile(t, filepath.Join(root, "skills", "other-skill", "SKILL.md"), "# other\n")
			before := "version = 1\n\n[skills.configured-skill]\nenabled = false\n"
			mustWriteFile(t, filepath.Join(root, "aeon.toml"), before)
			if _, err := InstallWith(root, src, "", InstallOptions{}); err == nil {
				t.Fatalf("grant %q must be refused", w)
			}
			raw, _ := os.ReadFile(filepath.Join(root, "aeon.toml"))
			if string(raw) != before {
				t.Fatalf("refused grant changed aeon.toml:\n%s", raw)
			}
		})
	}
	good := []string{"memory/grabby-ledger.json", "memory/grabby/x", "output/grabby-two", "memory/skills/grabby-two/state.json", "memory/shared-cache", "output/report.md"}
	src := makePack(t, "grabby", map[string]string{"grabby": "", "grabby-two": ""}, []string{"grabby", "grabby-two"},
		"[permissions.grabby]\nwrite = [\""+strings.Join(good, "\", \"")+"\"]\n")
	root, cfgPath := newWorkspace(t)
	mustWriteFile(t, filepath.Join(root, "skills", "other-skill", "SKILL.md"), "# other\n")
	if _, err := InstallWith(root, src, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Skill("grabby").Permissions.Write; strings.Join(got, ",") != strings.Join(good, ",") {
		t.Fatalf("grants %v", got)
	}
}

// TestInstallRefusesBadSettings: a skill.toml value the config rejects must
// fail the install, not land in aeon.toml and break the whole instance.
func TestInstallRefusesBadSettings(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"bad-risk":    "risk = \"banana\"\n",
		"bad-runtime": "runtime = \"mars\"\n",
		"bad-scope":   "write_scope = \"everything\"\n",
		"bad-role":    "role = \"boss\"\n",
		"unparsable":  "risk = \n",
	}
	for name, extra := range cases {
		t.Run(name, func(t *testing.T) {
			src := makePack(t, "bad", map[string]string{"bad-skill": extra}, []string{"bad-skill"}, "")
			root, _ := newWorkspace(t)
			if _, err := InstallWith(root, src, "", InstallOptions{}); err == nil {
				t.Fatalf("%q must be refused", extra)
			}
			assertUntouched(t, root, "version = 1\n", "bad-skill")
		})
	}
	// With the operator override a verifier with a mutation scope still fails:
	// the config never allows that pair.
	src := makePack(t, "bad", map[string]string{"bad-skill": "role = \"verifier\"\nwrite_scope = \"config\"\n"}, []string{"bad-skill"}, "")
	root, _ := newWorkspace(t)
	if _, err := InstallWith(root, src, "", InstallOptions{AllowWideScope: true}); err == nil || !strings.Contains(err.Error(), "verifier") {
		t.Fatalf("verifier + config scope must be refused, got %v", err)
	}
	assertUntouched(t, root, "version = 1\n", "bad-skill")
}

// TestInstallEscapesForTOML: Go's %q writes escapes TOML rejects (\a); a
// control character in a declared value must still leave a loadable config
// that reads the value back.
func TestInstallEscapesForTOML(t *testing.T) {
	t.Parallel()
	model := "odd\a\x01\"quoted\"\\back\tslash\u00e9"
	src := makePack(t, "odd", map[string]string{"odd-skill": "model = " + tomlString(model) + "\n"}, []string{"odd-skill"}, "")
	root, cfgPath := newWorkspace(t)
	if _, err := InstallWith(root, src, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Skill("odd-skill").Model; got != model {
		t.Fatalf("model %q, want %q", got, model)
	}
}

// TestInstallWritesNothingWhenALaterSkillFails: every skill is checked before
// anything is written, so a bad second skill leaves no half-installed first.
func TestInstallWritesNothingWhenALaterSkillFails(t *testing.T) {
	t.Parallel()
	src := makePack(t, "half", map[string]string{"half-one": "", "half-two": ""}, []string{"half-one", "half-two"},
		"[permissions.half-one]\nwrite = [\"memory/half.json\"]\n\n[permissions.half-two]\nwrite = [\"aeon.toml\"]\n")
	root, _ := newWorkspace(t)
	if _, err := InstallWith(root, src, "", InstallOptions{}); err == nil {
		t.Fatal("expected refusal")
	}
	assertUntouched(t, root, "version = 1\n", "half-one", "half-two")
	if _, err := os.Stat(LockPath(root)); !os.IsNotExist(err) {
		t.Fatal("refused install wrote the lock")
	}
}

// TestReinstallKeepsExistingSettings: an install never rewrites an existing
// [skills.X] block, and says so, so the operator knows an upgrade did not
// refresh the settings.
func TestReinstallKeepsExistingSettings(t *testing.T) {
	t.Parallel()
	src := makePack(t, "keep", map[string]string{"keep-skill": "risk = \"medium\"\n"}, []string{"keep-skill"}, "")
	root, cfgPath := newWorkspace(t)
	if _, err := InstallWith(root, src, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	ent, err := InstallWith(root, src, "", InstallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(ent.Installed) != 1 || !ent.Installed[0].Kept {
		t.Fatalf("reinstall should report the block as kept: %+v", ent.Installed)
	}
	if _, err := config.Load(cfgPath); err != nil {
		t.Fatal(err)
	}
}
