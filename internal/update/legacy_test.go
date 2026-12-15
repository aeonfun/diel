package update

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/merge3"
	"github.com/aeonfun/diel/internal/scaffold"
)

// A MiniAeon-era workspace is detected (update refuses it) and migrate moves
// it to today's names: lock renamed and repointed, old launcher and
// workflows gone, [actions], [update] and pass names moved, the old update
// notice dropped, and the repo secrets to set again listed.
func TestMigrateMiniAeonWorkspace(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.com")
	}
	ws := t.TempDir()
	gitT(t, ws, "init", "-q", "-b", "main")
	if err := scaffold.MustInit(ws, false); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"diel", ".github/workflows/diel.yml", ".github/workflows/diel-secrets.yml"} {
		if err := os.Remove(filepath.Join(ws, filepath.FromSlash(p))); err != nil {
			t.Fatal(err)
		}
	}
	wf := "on: push\n# miniaeon:engine-source begin\nENGINE_PIN: \"aeonfun/miniaeon@9dac9dc\"\n# miniaeon:engine-source end\nenv:\n  K: ${{ secrets.MINIAEON_SOURCE_TOKEN }}\n  W: $MINIAEON_WORKSPACE\n"
	write(t, filepath.Join(ws, ".github/workflows/miniaeon.yml"), wf)
	write(t, filepath.Join(ws, "miniaeon"), "#!/bin/sh\n")
	write(t, filepath.Join(ws, NoticeFile), "{\"key\":\"6a3b60b\"}\n")
	cfg := read(t, filepath.Join(ws, "diel.toml"))
	cfg = strings.Replace(cfg, "source_repo = \"\"", "source_repo = \"aeonfun/miniaeon\"", 1)
	cfg += "\n[update]\nchannel = \"edge\"\n\n[secrets.pass]\nMINIAEON_SOURCE_TOKEN = \"api/x\"\n"
	write(t, filepath.Join(ws, "diel.toml"), cfg)
	write(t, filepath.Join(ws, "miniaeon.lock"), `{"version":"9dac9dc","repo":"aeonfun/miniaeon","channel":"edge","files":{"miniaeon":"`+merge3.Hash([]byte("#!/bin/sh\n"))+`","AGENTS.md":"x",".github/workflows/miniaeon.yml":"y"}}`+"\n")
	gitT(t, ws, "add", "-A")
	gitT(t, ws, "commit", "-qm", "miniaeon workspace")

	c, err := config.Load(filepath.Join(ws, "diel.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if found := Legacy(ws, c); len(found) < 3 {
		t.Fatalf("legacy found %v", found)
	}
	rep, err := Migrate(ws, false)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Committed {
		t.Fatalf("not committed: %+v", rep)
	}
	for _, p := range []string{"miniaeon", "miniaeon.lock", ".github/workflows/miniaeon.yml", NoticeFile} {
		if _, err := os.Stat(filepath.Join(ws, filepath.FromSlash(p))); !os.IsNotExist(err) {
			t.Errorf("%s still there", p)
		}
	}
	l, ok, _ := ReadLock(ws)
	if !ok || l.Repo != DefaultRepo || l.Channel != "stable" || l.Files["AGENTS.md"] != "x" || l.Files["diel"] != "" || l.Files[".github/workflows/diel.yml"] != "" {
		t.Fatalf("lock %+v", l)
	}
	c, err = config.Load(filepath.Join(ws, "diel.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Actions.SourceRepo != DefaultRepo || c.UpdateChannel() != "stable" {
		t.Fatalf("diel.toml source %q channel %q", c.Actions.SourceRepo, c.UpdateChannel())
	}
	if !strings.Contains(read(t, filepath.Join(ws, "diel.toml")), "DIEL_SOURCE_TOKEN = \"api/x\"") {
		t.Fatal("pass name not renamed")
	}
	if strings.Join(rep.Secrets, ",") != "MINIAEON_SOURCE_TOKEN -> DIEL_SOURCE_TOKEN" {
		t.Fatalf("secrets %v", rep.Secrets)
	}
	if found := Legacy(ws, c); len(found) != 0 {
		t.Fatalf("still legacy: %v", found)
	}
	if st := gitT(t, ws, "status", "--porcelain"); st != "" {
		t.Fatalf("not all committed:\n%s", st)
	}
}

// legacyWS is a MiniAeon-era workspace: old launcher, lock, workflow, pass
// names and update notice. extraPass is added under [secrets.pass]. In git
// when inRepo, with everything committed.
func legacyWS(t *testing.T, inRepo bool, extraPass string) string {
	t.Helper()
	return legacyWSIn(t, inRepo, extraPass, "")
}

// legacyWSIn is legacyWS with the workspace in subdirectory sub of the repo
// ("" = the repo root); the workflows live at the repo root.
func legacyWSIn(t *testing.T, inRepo bool, extraPass, sub string) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.com")
	}
	root := t.TempDir()
	if inRepo {
		gitT(t, root, "init", "-q", "-b", "main")
	}
	ws := filepath.Join(root, sub)
	if err := scaffold.MustInit(ws, false); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"diel", ".github/workflows/diel.yml", ".github/workflows/diel-secrets.yml"} {
		if err := os.Remove(legacyPath(ws, root, p)); err != nil {
			t.Fatal(err)
		}
	}
	wf := "on: push\n# miniaeon:engine-source begin\nENGINE_PIN: \"aeonfun/miniaeon@9dac9dc\"\n# miniaeon:engine-source end\nenv:\n  K: ${{ secrets.MINIAEON_SOURCE_TOKEN }}\n"
	write(t, filepath.Join(root, ".github/workflows/miniaeon.yml"), wf)
	write(t, filepath.Join(ws, "miniaeon"), "#!/bin/sh\n")
	write(t, filepath.Join(ws, NoticeFile), "{\"key\":\"6a3b60b\"}\n")
	cfg := read(t, filepath.Join(ws, "diel.toml"))
	cfg = strings.Replace(cfg, "source_repo = \"\"", "source_repo = \"aeonfun/miniaeon\"", 1)
	cfg += "\n[update]\nchannel = \"edge\"\n\n[secrets.pass]\nMINIAEON_SOURCE_TOKEN = \"api/x\"\n" + extraPass
	write(t, filepath.Join(ws, "diel.toml"), cfg)
	write(t, filepath.Join(ws, "miniaeon.lock"), `{"version":"9dac9dc47674081094663c8d3a617f3ff230bfdd","repo":"aeonfun/miniaeon","channel":"edge","files":{"miniaeon":"`+merge3.Hash([]byte("#!/bin/sh\n"))+`","AGENTS.md":"x",".github/workflows/miniaeon.yml":"`+merge3.Hash([]byte(wf))+`"}}`+"\n")
	if inRepo {
		gitT(t, root, "add", "-A")
		gitT(t, root, "commit", "-qm", "miniaeon workspace")
	}
	return ws
}

// legacySnap reads the files migrate may touch.
func legacySnap(t *testing.T, ws string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, p := range []string{"miniaeon", "miniaeon.lock", LockFile, "diel.toml", ".github/workflows/miniaeon.yml", ".github/workflows/diel.yml", NoticeFile} {
		if b, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(p))); err == nil {
			out[p] = string(b)
		}
	}
	return out
}

// Uncommitted edits to the legacy launcher, workflow or lock are refused
// before anything is removed.
func TestMigrateRefusesDirtyLegacyFiles(t *testing.T) {
	for _, p := range []string{"miniaeon", ".github/workflows/miniaeon.yml", "miniaeon.lock", NoticeFile} {
		ws := legacyWS(t, true, "")
		edited := read(t, filepath.Join(ws, filepath.FromSlash(p))) + "# my edit\n"
		if strings.HasSuffix(p, ".lock") {
			edited = strings.Replace(edited, `"channel":"edge"`, `"channel":"beta"`, 1)[:len(edited)-len("# my edit\n")]
		}
		write(t, filepath.Join(ws, filepath.FromSlash(p)), edited)
		before := legacySnap(t, ws)
		if _, err := Migrate(ws, false); err == nil || !strings.Contains(err.Error(), "commit or stash") {
			t.Fatalf("%s edited: migrate %v", p, err)
		}
		if after := legacySnap(t, ws); !reflect.DeepEqual(before, after) {
			t.Fatalf("%s edited: migrate wrote before refusing", p)
		}
	}
}

// Outside git there is no history to fall back on: every file migrate
// removes or rewrites is kept as <name>.migrate.bak, and it says so.
func TestMigrateOutsideGitKeepsBackups(t *testing.T) {
	ws := legacyWS(t, false, "")
	write(t, filepath.Join(ws, "miniaeon"), "#!/bin/sh\necho mine\n")
	before := legacySnap(t, ws)
	rep, err := Migrate(ws, false)
	if err != nil {
		t.Fatal(err)
	}
	steps := strings.Join(rep.Steps, "\n")
	if strings.Contains(steps, "git history") {
		t.Fatalf("claims git history outside git:\n%s", steps)
	}
	if !strings.Contains(steps, "miniaeon.migrate.bak") {
		t.Fatalf("no backup named:\n%s", steps)
	}
	for _, p := range []string{"miniaeon", "miniaeon.lock", ".github/workflows/miniaeon.yml", "diel.toml", NoticeFile} {
		if got := read(t, filepath.Join(ws, filepath.FromSlash(p))+backupSuffix); got != before[p] {
			t.Errorf("%s.migrate.bak = %q, want the old copy", p, got)
		}
	}
}

// A pass name whose DIEL_ form is already there is left alone (and said so)
// rather than renamed into a duplicate key that breaks diel.toml.
func TestMigrateSkipsSecretNameCollision(t *testing.T) {
	ws := legacyWS(t, true, "MINIAEON_X = \"api/old\"\nDIEL_X = \"api/new\"\n")
	rep, err := Migrate(ws, false)
	if err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(filepath.Join(ws, "diel.toml"))
	if err != nil {
		t.Fatalf("diel.toml after migrate: %v", err)
	}
	if c.Actions.SourceRepo != DefaultRepo {
		t.Fatalf("source %q", c.Actions.SourceRepo)
	}
	cfg := read(t, filepath.Join(ws, "diel.toml"))
	if !strings.Contains(cfg, "MINIAEON_X = \"api/old\"") || !strings.Contains(cfg, "DIEL_SOURCE_TOKEN = \"api/x\"") {
		t.Fatalf("diel.toml:\n%s", cfg)
	}
	if !strings.Contains(strings.Join(rep.Manual, "\n"), "MINIAEON_X") {
		t.Fatalf("collision not reported: %v", rep.Manual)
	}
}

// A write that fails part way puts back everything migrate already changed.
func TestMigrateRollsBackOnWriteFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	ws := legacyWS(t, true, "")
	before := legacySnap(t, ws)
	mem := filepath.Join(ws, filepath.Dir(filepath.FromSlash(NoticeFile)))
	if err := os.Chmod(mem, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(mem, 0o755)
	if _, err := Migrate(ws, false); err == nil {
		t.Fatal("migrate went through a read-only memory/")
	}
	if after := legacySnap(t, ws); !reflect.DeepEqual(before, after) {
		t.Fatalf("half migrated:\nbefore %v\nafter  %v", before, after)
	}
	if st := gitT(t, ws, "status", "--porcelain"); st != "" {
		t.Fatalf("left changes:\n%s", st)
	}
}

// The migrated lock keeps the MiniAeon commit as the merge base and names
// the archive it lives in, so the first update can read its templates.
func TestMigrateKeepsMiniAeonBase(t *testing.T) {
	ws := legacyWS(t, true, "")
	if _, err := Migrate(ws, false); err != nil {
		t.Fatal(err)
	}
	l, _, _ := ReadLock(ws)
	if l.Version != "9dac9dc47674081094663c8d3a617f3ff230bfdd" || l.BaseRepo != "aeonfun/miniaeon" || l.Repo != DefaultRepo {
		t.Fatalf("lock %+v", l)
	}
}

// With a GitHub origin the secrets to set again are the MINIAEON_* ones the
// repo really has (gh secret list), not every name the old workflow reads;
// when gh cannot list them it falls back to the workflow's names and says so.
func TestMigrateSecretsFromRepo(t *testing.T) {
	ws := legacyWS(t, true, "")
	gitT(t, ws, "remote", "add", "origin", "https://github.com/o/inst.git")
	defer func(f func(string) (map[string]bool, error)) { repoSecrets = f }(repoSecrets)
	var asked string
	repoSecrets = func(repo string) (map[string]bool, error) {
		asked = repo
		return map[string]bool{"MINIAEON_TOKEN_ZAI": true, "OTHER": true}, nil
	}
	rep, err := Migrate(ws, true)
	if err != nil {
		t.Fatal(err)
	}
	if asked != "o/inst" || rep.SecretsRepo != "o/inst" || strings.Join(rep.Secrets, ",") != "MINIAEON_TOKEN_ZAI -> DIEL_TOKEN_ZAI" {
		t.Fatalf("asked %q: %+v", asked, rep)
	}
	var b strings.Builder
	PrintMigrate(&b, rep, true)
	if !strings.Contains(b.String(), "repo secrets set on o/inst") {
		t.Fatalf("output:\n%s", b.String())
	}
	repoSecrets = func(string) (map[string]bool, error) { return map[string]bool{}, nil }
	rep, _ = Migrate(ws, true)
	b.Reset()
	PrintMigrate(&b, rep, true)
	if len(rep.Secrets) != 0 || !strings.Contains(b.String(), "no MINIAEON_* or AEON_* secrets are set on o/inst") {
		t.Fatalf("none set: %v\n%s", rep.Secrets, b.String())
	}
	// A workflow whose jobs use an environment: its secrets are not in the
	// repo list, so the names it reads stay, and the output says why.
	wf := filepath.Join(ws, ".github", "workflows", "miniaeon.yml")
	write(t, wf, read(t, wf)+"jobs:\n  run:\n    environment: prod\n")
	gitT(t, ws, "commit", "-qam", "env")
	rep, _ = Migrate(ws, true)
	b.Reset()
	PrintMigrate(&b, rep, true)
	if strings.Join(rep.Secrets, ",") != "MINIAEON_SOURCE_TOKEN -> DIEL_SOURCE_TOKEN" || !rep.SecretsEnv || !strings.Contains(b.String(), "environment secrets were not checked") {
		t.Fatalf("environment: %v\n%s", rep.Secrets, b.String())
	}
	repoSecrets = func(string) (map[string]bool, error) { return nil, errors.New("gh secret list: HTTP 403") }
	rep, _ = Migrate(ws, true)
	b.Reset()
	PrintMigrate(&b, rep, true)
	if strings.Join(rep.Secrets, ",") != "MINIAEON_SOURCE_TOKEN -> DIEL_SOURCE_TOKEN" || !strings.Contains(b.String(), "could not be listed: gh secret list: HTTP 403") {
		t.Fatalf("fallback: %v\n%s", rep.Secrets, b.String())
	}
}

// Migrate says the source token must now read the new engine repo, renames
// old names in diel.toml comments (never in settings), and on an Actions-only
// instance skips the old daemon settings to-do.
func TestMigrateNotesTokenCommentsAndActionsOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "Library", "Application Support", "miniaeon"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, owner := range []string{"local", "actions"} {
		ws := legacyWS(t, true, "")
		cfgPath := filepath.Join(ws, "diel.toml")
		write(t, cfgPath, "# set MINIAEON_SOURCE_TOKEN with `miniaeon secrets push`; see aeonfun/miniaeon-acme\n"+strings.Replace(read(t, cfgPath), "[scheduler]\n", "[scheduler]\nowner = \""+owner+"\"\n", 1))
		gitT(t, ws, "commit", "-qam", "owner")
		rep, err := Migrate(ws, false)
		if err != nil {
			t.Fatal(err)
		}
		manual := strings.Join(rep.Manual, "\n")
		if !strings.Contains(manual, "DIEL_SOURCE_TOKEN, if you keep one, must now read "+DefaultRepo) {
			t.Fatalf("no source token note: %s", manual)
		}
		if got := strings.Contains(manual, "old daemon settings"); got != (owner == "local") {
			t.Fatalf("owner %s: daemon settings to-do %v", owner, got)
		}
		cfg := read(t, cfgPath)
		if !strings.HasPrefix(cfg, "# set DIEL_SOURCE_TOKEN with `diel secrets push`; see aeonfun/miniaeon-acme\n") || !strings.Contains(cfg, "DIEL_SOURCE_TOKEN = \"api/x\"") {
			t.Fatalf("diel.toml:\n%s", cfg)
		}
	}
}

// Comment lines from a MiniAeon instance's diel.toml (miniaeon-acme): the
// engine names move, an outside name in quotes (its Langfuse project) stays,
// and "a MINIAEON_" still reads "a DIEL_".
func TestRenameLegacyCommentsRealInstance(t *testing.T) {
	cases := [][2]string{
		{"# GitHub origin, else \"local\". `miniaeon run <skill>` works anywhere.", "# GitHub origin, else \"local\". `diel run <skill>` works anywhere."},
		{"# A private source_repo needs a MINIAEON_SOURCE_TOKEN secret that can READ", "# A private source_repo needs a DIEL_SOURCE_TOKEN secret that can READ"},
		{"# read-only PAT: export MINIAEON_GH_READ_TOKEN to a fine-grained read-only PAT", "# read-only PAT: export DIEL_GH_READ_TOKEN to a fine-grained read-only PAT"},
		{"# Keys are repo secrets for the Langfuse project \"miniaeon\" (ops, 2026-11-04).", "# Keys are repo secrets for the Langfuse project \"miniaeon\" (ops, 2026-11-04)."},
		{"# Langfuse export is on once MINIAEON_LANGFUSE_PUBLIC_KEY and", "# Langfuse export is on once DIEL_LANGFUSE_PUBLIC_KEY and"},
		{"# Where `miniaeon secrets push --from pass` reads each value.", "# Where `diel secrets push --from pass` reads each value."},
		{"# MiniAeon never merges it.", "# Diel never merges it."},
		{"# a miniaeon-acme note, a \"miniaeon\" name and a miniaeon.yml run", "# a miniaeon-acme note, a \"miniaeon\" name and a diel.yml run"},
	}
	var in, want []string
	for _, c := range cases {
		in = append(in, c[0])
		want = append(want, c[1])
	}
	in = append(in, "profile = \"miniaeon\"")
	want = append(want, "profile = \"miniaeon\"")
	got, n := renameLegacyComments(strings.Join(in, "\n"))
	if got != strings.Join(want, "\n") {
		t.Fatalf("renamed:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	if n != 7 {
		t.Fatalf("changed lines = %d, want 7", n)
	}
}
