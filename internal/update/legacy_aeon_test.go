package update

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/merge3"
	"github.com/aeonfun/diel/internal/scaffold"
)

// toAeonNext is today's text as Aeon Next shipped it: the same text under
// its names.
var toAeonNext = strings.NewReplacer("aeonfun/diel", "aeonfun/aeon-next", "DIEL_", "AEON_", "Diel", "Aeon Next", "diel", "aeon")

// aeonTemplate is this build's template name as Aeon Next shipped it.
func aeonTemplate(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(scaffold.Templates(), name)
	if err != nil {
		t.Fatal(err)
	}
	return toAeonNext.Replace(string(b))
}

// The rename back to today's names gives exactly this build's workflows.
func TestRenameAeonNextWorkflows(t *testing.T) {
	for _, name := range []string{"workflows-diel.yml", "workflows-diel-secrets.yml"} {
		want, _ := fs.ReadFile(scaffold.Templates(), name)
		if got := renameLegacyText(aeonTemplate(t, name)); got != string(want) {
			t.Fatalf("%s does not round trip", name)
		}
	}
	cases := map[string]string{
		"name: Aeon Next":                                                    "name: Diel",
		"ENGINE_PIN: aeonfun/aeon-next@v0.3.0":                               "ENGINE_PIN: aeonfun/diel@v0.3.0",
		"run: $AEON_RUN_ID and ./aeon run":                                   "run: $DIEL_RUN_ID and ./diel run",
		"# aeon:schedule begin":                                              "# diel:schedule begin",
		"types: [aeon-ping]":                                                 "types: [diel-ping]",
		"see https://www.aeon.fun and aeonfun/aeon":                          "see https://www.aeon.fun and aeonfun/aeon",
		"AEON_FEE_BPS: 30, AeonFee":                                          "AEON_FEE_BPS: 30, AeonFee",
		"aeonfun/aeon-next-archive":                                          "aeonfun/aeon-next-archive",
		"$MINIAEON_RUN_ID aeonfun/miniaeon-acme":                             "$DIEL_RUN_ID aeonfun/miniaeon-acme",
		"./aeon run\ngit clone https://github.com/aeonfun/aeon.git aeon-src": "./diel run\ngit clone https://github.com/aeonfun/aeon.git aeon-src",
	}
	for in, want := range cases {
		if got := renameLegacyText(in); got != want {
			t.Errorf("renameLegacyText(%q) = %q, want %q", in, got, want)
		}
	}
}

// An instance's own files get the engine's new names, and only those.
func TestRenameInstanceRefsAeonNext(t *testing.T) {
	cases := map[string]string{
		"echo $AEON_RUN_ID; ./aeon run x":                "echo $DIEL_RUN_ID; ./diel run x",
		"gh workflow run aeon.yml; event_type=aeon-ping": "gh workflow run diel.yml; event_type=diel-ping",
		"cat aeon.toml aeon.lock $WS/.aeon/x":            "cat diel.toml diel.lock $WS/.diel/x",
		"gh workflow run aeon-secrets.yml":               "gh workflow run diel-secrets.yml",
		"$AEON_FEE_BPS ../aeon ./aeon-src aeon":          "$AEON_FEE_BPS ../aeon ./aeon-src aeon",
		"https://www.aeon.fun aeonfun/aeon":              "https://www.aeon.fun aeonfun/aeon",
		"miniaeon.yml MINIAEON_X":                        "diel.yml DIEL_X",
		// A line that drives the Aeon product keeps its names.
		"gh workflow run aeon.yml -R aeonfun/aeon -f t=$AEON_GIT_TOKEN": "gh workflow run aeon.yml -R aeonfun/aeon -f t=$AEON_GIT_TOKEN",
		"AEON_X=1\ncurl https://www.aeon.fun/x?k=$AEON_X\n./aeon run":   "DIEL_X=1\ncurl https://www.aeon.fun/x?k=$AEON_X\n./diel run",
		"gh workflow run aeon.yml -R aeonfun/aeon-next":                 "gh workflow run diel.yml -R aeonfun/aeon-next",
	}
	for in, want := range cases {
		if got, _ := renameInstanceRefs(in); got != want {
			t.Errorf("renameInstanceRefs(%q) = %q, want %q", in, got, want)
		}
	}
	if _, n := renameInstanceRefs("$AEON_A $AEON_FEE_BPS aeon.yml"); n != 2 {
		t.Fatalf("count %d, want 2", n)
	}
	if _, n := renameInstanceRefs("$AEON_A\ngh workflow run aeon.yml -R aeonfun/aeon\n"); n != 1 {
		t.Fatalf("count %d, want 1", n)
	}
}

// aeonWS is an Aeon Next workspace in subdirectory sub of the repo ("" = the
// repo root): aeon.toml, aeon.lock, the ./aeon launcher, aeon.yml and
// aeon-secrets.yml as shipped, AEON_* pass names, an engine pin to
// aeonfun/aeon-next, a custom skill using the old names and a git-ignored
// .aeon/ state dir. HOME is a temp dir with omp logins under the old
// default profile. In git when inRepo, with everything committed.
func aeonWS(t *testing.T, inRepo bool, sub string) (ws, home string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.com")
	}
	home = t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".omp", "profiles", "aeon", "agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if inRepo {
		gitT(t, root, "init", "-q", "-b", "main")
	}
	ws = filepath.Join(root, sub)
	if err := scaffold.MustInit(ws, false); err != nil {
		t.Fatal(err)
	}
	// As init wrote them (a subdirectory workspace's workflow points at it).
	wf := toAeonNext.Replace(read(t, legacyPath(ws, root, ".github/workflows/diel.yml")))
	sec := toAeonNext.Replace(read(t, legacyPath(ws, root, ".github/workflows/diel-secrets.yml")))
	for _, p := range []string{"diel", ".github/workflows/diel.yml", ".github/workflows/diel-secrets.yml", "diel.toml"} {
		if err := os.Remove(legacyPath(ws, root, p)); err != nil {
			t.Fatal(err)
		}
	}
	launcher := "#!/bin/sh\nexec \"$WS/.aeon/bin/aeon\" \"$@\"\n"
	write(t, filepath.Join(ws, "aeon"), launcher)
	write(t, filepath.Join(root, ".github/workflows/aeon.yml"), wf)
	write(t, filepath.Join(root, ".github/workflows/aeon-secrets.yml"), sec)
	cfg := aeonTemplate(t, "diel.toml")
	cfg = strings.Replace(cfg, "source_repo = \"\"", "source_repo = \"aeonfun/aeon-next\"", 1)
	cfg += "\n[update]\nchannel = \"edge\"\n\n[secrets.pass]\nAEON_SOURCE_TOKEN = \"api/x\"\n"
	write(t, filepath.Join(ws, "aeon.toml"), cfg)
	key := func(p string) string { return lockKey(ws, root, p) }
	write(t, filepath.Join(ws, "aeon.lock"), `{"version":"v0.3.0","repo":"aeonfun/aeon-next","channel":"edge","files":{"aeon":"`+merge3.Hash([]byte(launcher))+`","AGENTS.md":"x","`+key(".github/workflows/aeon.yml")+`":"`+merge3.Hash([]byte(wf))+`","`+key(".github/workflows/aeon-secrets.yml")+`":"`+merge3.Hash([]byte(sec))+`"}}`+"\n")
	write(t, filepath.Join(ws, "skills", "mine", "run.sh"), "echo $AEON_RUN_ID $AEON_FEE_BPS\n./aeon run x && gh workflow run aeon.yml\ncat aeon.toml\ngh workflow run aeon.yml -R aeonfun/aeon -f token=$AEON_GIT_TOKEN # https://www.aeon.fun\n")
	write(t, filepath.Join(ws, ".gitignore"), read(t, filepath.Join(ws, ".gitignore"))+".aeon/\n")
	write(t, filepath.Join(ws, ".aeon", "state"), "AEON_RUN_ID=1\n")
	if inRepo {
		gitT(t, root, "add", "-A")
		gitT(t, root, "commit", "-qm", "aeon next workspace")
	}
	return ws, home
}

// An Aeon Next workspace is detected and migrate moves it to today's names:
// config and lock renamed (the version kept, the repo moved, the channel
// left alone), launcher and workflows gone, pass and source moved, the omp
// profile kept where the logins live, the instance's own files renamed, the
// secrets to set again listed, and this workspace's old LaunchAgent named.
func TestMigrateAeonNextWorkspace(t *testing.T) {
	ws, home := aeonWS(t, true, "")
	agents := filepath.Join(home, "Library", "LaunchAgents")
	write(t, filepath.Join(agents, "fun.aeon.aeon.ws-12345678.plist"), "<string>"+ws+"/.aeon/daemon.log</string>\n")
	write(t, filepath.Join(agents, "fun.aeon.aeon.other-87654321.plist"), "<string>/elsewhere/.aeon/daemon.log</string>\n")
	if found := Legacy(ws, nil); len(found) < 4 || found[0] != "aeon.toml" {
		t.Fatalf("legacy found %v", found)
	}
	if got, ok := LegacyWorkspace(filepath.Join(ws, "skills")); !ok || got != ws {
		t.Fatalf("LegacyWorkspace = %q %v", got, ok)
	}
	rep, err := Migrate(ws, false)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Committed || strings.Join(rep.From, ",") != "Aeon Next" {
		t.Fatalf("report %+v", rep)
	}
	if msg := gitT(t, ws, "log", "-1", "--format=%s"); strings.TrimSpace(msg) != "diel: migrate from Aeon Next" {
		t.Fatalf("commit %q", msg)
	}
	for _, p := range []string{"aeon", "aeon.lock", "aeon.toml", ".github/workflows/aeon.yml", ".github/workflows/aeon-secrets.yml"} {
		if _, err := os.Stat(filepath.Join(ws, filepath.FromSlash(p))); !os.IsNotExist(err) {
			t.Errorf("%s still there", p)
		}
		if _, err := os.Stat(filepath.Join(ws, filepath.FromSlash(p)) + editedSuffix); !os.IsNotExist(err) {
			t.Errorf("%s kept although not edited", p)
		}
	}
	l, ok, _ := ReadLock(ws)
	if !ok || l.Repo != DefaultRepo || l.BaseRepo != "" || l.Version != "v0.3.0" || l.Channel != "edge" || len(l.Files) != 1 || l.Files["AGENTS.md"] != "x" {
		t.Fatalf("lock %+v", l)
	}
	c, err := config.Load(filepath.Join(ws, "diel.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Actions.SourceRepo != DefaultRepo || c.UpdateChannel() != "edge" || c.OMP.Profile != "aeon" {
		t.Fatalf("diel.toml source %q channel %q profile %q", c.Actions.SourceRepo, c.UpdateChannel(), c.OMP.Profile)
	}
	cfg := read(t, filepath.Join(ws, "diel.toml"))
	if !strings.Contains(cfg, "DIEL_SOURCE_TOKEN = \"api/x\"") || strings.Contains(cfg, "AEON_SOURCE_TOKEN") {
		t.Fatalf("pass name not renamed:\n%s", cfg)
	}
	if got := read(t, filepath.Join(ws, "skills", "mine", "run.sh")); got != "echo $DIEL_RUN_ID $AEON_FEE_BPS\n./diel run x && gh workflow run diel.yml\ncat diel.toml\ngh workflow run aeon.yml -R aeonfun/aeon -f token=$AEON_GIT_TOKEN # https://www.aeon.fun\n" {
		t.Fatalf("custom skill:\n%s", got)
	}
	if got := read(t, filepath.Join(ws, ".aeon", "state")); got != "AEON_RUN_ID=1\n" {
		t.Fatalf("ignored state rewritten: %q", got)
	}
	secrets := strings.Join(rep.Secrets, ",")
	if !strings.Contains(secrets, "AEON_SOURCE_TOKEN -> DIEL_SOURCE_TOKEN") || strings.Contains(secrets, "MINIAEON") || strings.Contains(secrets, "AEON_FEE") {
		t.Fatalf("secrets %v", rep.Secrets)
	}
	manual := strings.Join(rep.Manual, "\n")
	for _, want := range []string{"diel-ping (was aeon-ping)", ".aeon/ is Aeon Next's local state", `[omp] profile is now set to "aeon"`, "fun.aeon.aeon.ws-12345678.plist", "aeonfun/aeon-next renamed"} {
		if !strings.Contains(manual, want) {
			t.Errorf("manual lacks %q:\n%s", want, manual)
		}
	}
	if strings.Contains(manual, "other-87654321") || strings.Contains(manual, "MiniAeon source token") {
		t.Fatalf("manual:\n%s", manual)
	}
	if found := Legacy(ws, c); len(found) != 0 {
		t.Fatalf("still legacy: %v", found)
	}
	if st := gitT(t, ws, "status", "--porcelain"); st != "" {
		t.Fatalf("not all committed:\n%s", st)
	}
}

// An edited Aeon Next workflow (here in a subdirectory workspace, whose
// lock names it ../.github/...) is kept as aeon.yml.edited, and the first
// update carries the edit over under today's names.
func TestMigrateAeonNextKeepsEditedWorkflow(t *testing.T) {
	ws, _ := aeonWS(t, true, "inst")
	root := filepath.Dir(ws)
	wf := filepath.Join(root, ".github", "workflows", "aeon.yml")
	old := read(t, wf)
	edited := strings.Replace(old, "    types: [aeon-ping]\n", "    types: [aeon-ping]\n  # my note: $AEON_SCAN_DIR\n", 1)
	if edited == old {
		t.Fatal("fixture has no aeon-ping trigger")
	}
	write(t, wf, edited)
	gitT(t, root, "commit", "-qam", "edit")
	rep, err := Migrate(ws, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, wf+editedSuffix); got != edited {
		t.Fatal("kept copy is not the edited workflow")
	}
	if _, err := os.Stat(filepath.Join(root, ".github", "workflows", "aeon-secrets.yml.edited")); !os.IsNotExist(err) {
		t.Fatal("unedited secrets workflow kept")
	}
	if !strings.Contains(strings.Join(rep.Manual, "\n"), "merged against the Aeon Next template") {
		t.Fatalf("manual: %v", rep.Manual)
	}
	l, _, _ := ReadLock(ws)
	if len(l.Files) != 1 {
		t.Fatalf("lock %+v", l.Files)
	}
	kw, ok := keptWorkflow(ws, "../.github/workflows/diel.yml")
	if !ok || kw.old != "../.github/workflows/aeon.yml" {
		t.Fatalf("kept workflow %+v %v", kw, ok)
	}
	theirs, _ := scaffold.Managed(ws)
	var tpl []byte
	for _, f := range theirs {
		if f.Path == "../.github/workflows/diel.yml" {
			tpl = f.Content
		}
	}
	out, clean, err := carryWorkflow(context.Background(), kw.data, []byte(old), tpl, "ours", "base", "new")
	if err != nil || !clean {
		t.Fatalf("clean %v err %v", clean, err)
	}
	if want := strings.Replace(string(tpl), "    types: [diel-ping]\n", "    types: [diel-ping]\n  # my note: $DIEL_SCAN_DIR\n", 1); string(out) != want {
		t.Fatalf("carried:\n%s", out)
	}
}

// The first update after migrate carries the kept Aeon Next workflow's
// edits over, its template read from the base version.
func TestApplyCarriesKeptAeonNextWorkflow(t *testing.T) {
	f := newFixture(t, false)
	old := aeonTemplate(t, "workflows-diel.yml")
	tdir := filepath.Join(f.srcRoot, filepath.FromSlash(scaffold.TemplatesDir))
	write(t, filepath.Join(tdir, "workflows-aeon.yml"), old)
	gitT(t, f.srcRoot, "add", "-A")
	gitT(t, f.srcRoot, "commit", "-qm", "old workflow")
	gitT(t, f.srcRoot, "tag", "-f", "v0.1.0")
	wf := ".github/workflows/diel.yml"
	kept := ".github/workflows/aeon.yml" + editedSuffix
	if err := os.Remove(filepath.Join(f.ws, filepath.FromSlash(wf))); err != nil {
		t.Fatal(err)
	}
	l, _, _ := ReadLock(f.ws)
	delete(l.Files, wf)
	if err := WriteLock(f.ws, l); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(f.ws, filepath.FromSlash(kept)), strings.Replace(old, "    types: [aeon-ping]\n", "    types: [aeon-ping]\n  # runner note\n", 1))
	gitT(t, f.ws, "add", "-A")
	gitT(t, f.ws, "commit", "-qm", "migrated")
	rep, err := Apply(context.Background(), f.opts(ModeHere))
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(f.ws, filepath.FromSlash(wf))); !strings.Contains(got, "    types: [diel-ping]\n  # runner note\n") || actions(rep)[wf] != merge3.Merged {
		t.Fatalf("not carried over (%s): %v", actions(rep)[wf], rep.Notes)
	}
	if _, err := os.Stat(filepath.Join(f.ws, filepath.FromSlash(kept))); !os.IsNotExist(err) {
		t.Fatal("kept copy still there")
	}
}

// Outside git, migrate keeps each file it removes or rewrites as
// <name>.migrate.bak, aeon.toml included.
func TestMigrateAeonNextOutsideGit(t *testing.T) {
	ws, _ := aeonWS(t, false, "")
	cfg := read(t, filepath.Join(ws, "aeon.toml"))
	if _, err := Migrate(ws, false); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(ws, "aeon.toml"+backupSuffix)); got != cfg {
		t.Fatal("aeon.toml backup is not the old config")
	}
	if _, err := os.Stat(filepath.Join(ws, "aeon.toml")); !os.IsNotExist(err) {
		t.Fatal("aeon.toml still there")
	}
	if _, err := config.Load(filepath.Join(ws, "diel.toml")); err != nil {
		t.Fatal(err)
	}
}

// A MiniAeon workspace as it really was (its config already aeon.toml) moves
// straight to today's names, and a file git ignores is named, not changed.
func TestMigrateMiniAeonWithAeonToml(t *testing.T) {
	ws := legacyWS(t, true, "")
	gitT(t, ws, "mv", "diel.toml", "aeon.toml")
	write(t, filepath.Join(ws, ".gitignore"), read(t, filepath.Join(ws, ".gitignore"))+"local.sh\n")
	write(t, filepath.Join(ws, "local.sh"), "echo $AEON_RUN_ID\n")
	gitT(t, ws, "add", "-A")
	gitT(t, ws, "commit", "-qm", "aeon.toml")
	rep, err := Migrate(ws, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(rep.From, ",") != "MiniAeon" {
		t.Fatalf("from %v", rep.From)
	}
	c, err := config.Load(filepath.Join(ws, "diel.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Actions.SourceRepo != DefaultRepo || c.UpdateChannel() != "stable" {
		t.Fatalf("source %q channel %q", c.Actions.SourceRepo, c.UpdateChannel())
	}
	if !strings.Contains(strings.Join(rep.Manual, "\n"), "git ignores local.sh") || read(t, filepath.Join(ws, "local.sh")) != "echo $AEON_RUN_ID\n" {
		t.Fatalf("ignored file: %v", rep.Manual)
	}
	if found := Legacy(ws, c); len(found) != 0 {
		t.Fatalf("still legacy: %v", found)
	}
}

// pinAeonNext is an Aeon Next workflow as a release init wrote it: the
// engine pin filled, while the lock still hashes the template as shipped.
func pinAeonNext(t *testing.T, wf string) string {
	t.Helper()
	pinned, changed, err := scaffold.SyncPin([]byte(renameLegacyText(wf)), "aeonfun/diel@v0.7.3")
	if err != nil || !changed {
		t.Fatalf("pin: changed %v err %v", changed, err)
	}
	return toAeonNext.Replace(string(pinned))
}

// A workflow init pinned (its lock hash the raw template) is not an edit:
// migrate removes it without keeping a copy or a to-do about edits.
func TestMigrateAeonNextPinnedWorkflowIsNotEdited(t *testing.T) {
	ws, _ := aeonWS(t, true, "")
	wf := filepath.Join(ws, ".github", "workflows", "aeon.yml")
	pinned := pinAeonNext(t, read(t, wf))
	if !strings.Contains(pinned, `ENGINE_PIN: "aeonfun/aeon-next@v0.7.3"`) {
		t.Fatalf("fixture not pinned:\n%s", pinned)
	}
	write(t, wf, pinned)
	gitT(t, ws, "commit", "-qam", "release init")
	rep, err := Migrate(ws, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wf + editedSuffix); !os.IsNotExist(err) {
		t.Fatal("pinned workflow kept as edited")
	}
	if all := strings.Join(append(rep.Steps, rep.Manual...), "\n"); strings.Contains(all, "edited") {
		t.Fatalf("report speaks of edits:\n%s", all)
	}
}

// A kept copy whose only difference from its old template is the filled
// engine pin (kept by an earlier migrate) goes on the first update, with no
// note about carried edits.
func TestApplyDropsKeptPinnedAeonNextWorkflow(t *testing.T) {
	f := newFixture(t, false)
	old := aeonTemplate(t, "workflows-diel.yml")
	tdir := filepath.Join(f.srcRoot, filepath.FromSlash(scaffold.TemplatesDir))
	write(t, filepath.Join(tdir, "workflows-aeon.yml"), old)
	gitT(t, f.srcRoot, "add", "-A")
	gitT(t, f.srcRoot, "commit", "-qm", "old workflow")
	gitT(t, f.srcRoot, "tag", "-f", "v0.1.0")
	wf := ".github/workflows/diel.yml"
	kept := ".github/workflows/aeon.yml" + editedSuffix
	if err := os.Remove(filepath.Join(f.ws, filepath.FromSlash(wf))); err != nil {
		t.Fatal(err)
	}
	l, _, _ := ReadLock(f.ws)
	delete(l.Files, wf)
	if err := WriteLock(f.ws, l); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(f.ws, filepath.FromSlash(kept)), pinAeonNext(t, old))
	gitT(t, f.ws, "add", "-A")
	gitT(t, f.ws, "commit", "-qm", "migrated")
	rep, err := Apply(context.Background(), f.opts(ModeHere))
	if err != nil {
		t.Fatal(err)
	}
	if actions(rep)[wf] != merge3.Add {
		t.Fatalf("%s: %s", wf, actions(rep)[wf])
	}
	if _, err := os.Stat(filepath.Join(f.ws, filepath.FromSlash(kept))); !os.IsNotExist(err) {
		t.Fatal("kept copy still there")
	}
	for _, n := range rep.Notes {
		if strings.Contains(n, "aeon.yml") {
			t.Fatalf("note about the kept copy: %s", n)
		}
	}
}

// A folder named aeon/ (a clone of the Aeon product, say) is not the old
// launcher: a Diel workspace that has one is not an old workspace.
func TestLegacyIgnoresAeonFolder(t *testing.T) {
	ws := t.TempDir()
	if err := scaffold.MustInit(ws, false); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(ws, "aeon", "README.md"), "notes\n")
	write(t, filepath.Join(ws, "miniaeon", "x"), "x\n")
	if found := Legacy(ws, nil); len(found) != 0 {
		t.Fatalf("legacy found %v", found)
	}
	write(t, filepath.Join(ws, "aeon.sh"), "")
	if err := os.Rename(filepath.Join(ws, "aeon"), filepath.Join(ws, "aeon.d")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(ws, "aeon.sh"), filepath.Join(ws, "aeon")); err != nil {
		t.Fatal(err)
	}
	// A launcher file alone is an Aeon (Diel Cloud) fork's ./aeon; next to
	// aeon.lock it is Aeon Next's.
	if found := Legacy(ws, nil); len(found) != 0 {
		t.Fatalf("bare launcher counted: %v", found)
	}
	write(t, filepath.Join(ws, "aeon.lock"), "{}\n")
	if found := Legacy(ws, nil); strings.Join(found, ",") != "aeon,aeon.lock" {
		t.Fatalf("launcher file not found: %v", found)
	}
}

// A Diel workspace in an Aeon fork (now Diel Cloud, aeonfun/diel-cloud):
// ./aeon and .github/workflows/aeon.yml are that product's launcher and
// runner shim, with diel-cloud.yml beside them. No aeon.toml or aeon.lock,
// so nothing is Aeon Next's: Legacy is empty and Migrate leaves them.
func TestLegacyIgnoresAeonFork(t *testing.T) {
	for _, withDielCloud := range []bool{false, true} {
		ws := t.TempDir()
		if err := scaffold.MustInit(ws, false); err != nil {
			t.Fatal(err)
		}
		fork := map[string]string{
			"aeon":                       "#!/usr/bin/env bash\nexec ./diel-cloud \"$@\"\n",
			".github/workflows/aeon.yml": "name: Aeon Skill Runner\non: workflow_dispatch\nenv:\n  AEON_MODEL: x\njobs:\n  run:\n    uses: ./.github/workflows/diel-cloud.yml\n    secrets: inherit\n",
		}
		if withDielCloud {
			fork["diel-cloud"] = "#!/usr/bin/env bash\n"
			fork[".github/workflows/diel-cloud.yml"] = "name: Diel Cloud Skill Runner\non: workflow_dispatch\n"
		}
		for p, body := range fork {
			write(t, filepath.Join(ws, filepath.FromSlash(p)), body)
		}
		if found := Legacy(ws, nil); len(found) != 0 {
			t.Fatalf("diel-cloud.yml=%v: Aeon fork counted as Aeon Next: %v", withDielCloud, found)
		}
		if _, err := Migrate(ws, true); err != nil {
			t.Fatal(err)
		}
		if _, err := Migrate(ws, false); err != nil {
			t.Fatal(err)
		}
		for p := range fork {
			if _, err := os.Stat(filepath.Join(ws, filepath.FromSlash(p))); err != nil {
				t.Errorf("diel-cloud.yml=%v: migrate removed the fork's %s", withDielCloud, p)
			}
		}
	}
}

// Engine-owned files the operator edited under Aeon Next (instance-a's
// test.yml path filter and an AGENTS.md line naming aeon.toml) get today's
// names in the first update after migrate: migrate leaves them alone, and
// the merge against the Aeon Next base would otherwise keep the old names.
// The Aeon product's names and AEON_FEE_* stay.
func TestApplyRenamesEditsToEngineFilesAfterMigrate(t *testing.T) {
	f := newFixture(t, false)
	tdir := filepath.Join(f.srcRoot, filepath.FromSlash(scaffold.TemplatesDir))
	// The base is Aeon Next's: its workflow, its names in AGENTS.md.
	write(t, filepath.Join(tdir, "workflows-aeon.yml"), aeonTemplate(t, "workflows-diel.yml"))
	newAgents := string(f.newOf[agents])
	grants := "Capability grants live in `diel.toml` `[grants.*]`."
	at := strings.Index(newAgents, grants)
	if at < 0 {
		t.Fatal("AGENTS.md template has no grants paragraph")
	}
	end := at + strings.Index(newAgents[at:], "\n") + 1
	baseAgents := toAeonNext.Replace("# Old title\n" + strings.SplitN(newAgents, "\n", 2)[1])
	write(t, filepath.Join(tdir, agents), baseAgents)
	gitT(t, f.srcRoot, "add", "-A")
	gitT(t, f.srcRoot, "commit", "-qm", "aeon next base")
	gitT(t, f.srcRoot, "tag", "-f", "v0.1.0")

	oldAt := strings.Index(baseAgents, toAeonNext.Replace(grants))
	oldEnd := oldAt + strings.Index(baseAgents[oldAt:], "\n") + 1
	mine := "\nThe Scanner catalog grants are in `aeon.toml` `[grants.scanner]`; scratch goes to `$AEON_SCAN_DIR`, run it with `aeon run scanner`, state in `.aeon/`.\nFees: `$AEON_FEE_BPS` stays, and so does this line: `$AEON_X` for aeonfun/aeon.\n"
	write(t, filepath.Join(f.ws, agents), baseAgents[:oldEnd]+mine+baseAgents[oldEnd:])
	testYML := ".github/workflows/test.yml"
	tpl := string(f.newOf[testYML])
	paths := `".github/workflows/test.yml"]`
	if strings.Count(tpl, paths) != 2 {
		t.Fatal("test.yml template has no paths filter")
	}
	write(t, filepath.Join(f.ws, filepath.FromSlash(testYML)), strings.ReplaceAll(tpl, paths, `".github/workflows/test.yml", "aeon.toml"]`))
	l, _, _ := ReadLock(f.ws)
	l.Files[agents] = merge3.Hash([]byte(baseAgents))
	if err := WriteLock(f.ws, l); err != nil {
		t.Fatal(err)
	}
	gitT(t, f.ws, "add", "-A")
	gitT(t, f.ws, "commit", "-qm", "migrated from aeon next")

	rep, err := Apply(context.Background(), f.opts(ModeHere))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Conflicts) > 0 || rep.Pending {
		t.Fatalf("conflicts %v", rep.Conflicts)
	}
	want := newAgents[:end] + "\nThe Scanner catalog grants are in `diel.toml` `[grants.scanner]`; scratch goes to `$DIEL_SCAN_DIR`, run it with `diel run scanner`, state in `.diel/`.\nFees: `$AEON_FEE_BPS` stays, and so does this line: `$AEON_X` for aeonfun/aeon.\n" + newAgents[end:]
	if got := read(t, filepath.Join(f.ws, agents)); got != want || actions(rep)[agents] != merge3.Merged {
		t.Fatalf("AGENTS.md (%s):\n%s", actions(rep)[agents], got)
	}
	if got := read(t, filepath.Join(f.ws, filepath.FromSlash(testYML))); got != strings.ReplaceAll(tpl, paths, `".github/workflows/test.yml", "diel.toml"]`) || actions(rep)[testYML] != merge3.Merged {
		t.Fatalf("test.yml (%s):\n%s", actions(rep)[testYML], got)
	}
	if notes := strings.Join(rep.Notes, "\n"); !strings.Contains(notes, testYML+": your edits were given today's names") {
		t.Fatalf("notes: %v", rep.Notes)
	}
}

// An Aeon Next instance that was a MiniAeon one (instance-a) can still call
// `miniaeon run` and the like and name .miniaeon/ run dirs in its own skills:
// migrate gives them today's names too, and leaves the instance's own
// miniaeon- names and prose alone.
func TestMigrateRenamesMiniAeonLeftovers(t *testing.T) {
	cases := map[string]string{
		"`DIEL_OUTBOUND=off miniaeon run \"$t\" --json`":                                             "`DIEL_OUTBOUND=off diel run \"$t\" --json`",
		"canonicalize with `miniaeon tool repo-target owner/repo`":                                   "canonicalize with `diel tool repo-target owner/repo`",
		"`miniaeon delegate vuln-verify` and miniaeon run-event":                                     "`diel delegate vuln-verify` and diel run-event",
		"--trace \"$SUBWS/.miniaeon/<id>/omp.jsonl\"; never `.miniaeon/`":                            "--trace \"$SUBWS/.diel/<id>/omp.jsonl\"; never `.diel/`",
		"./miniaeon run x ../miniaeon":                                                               "./diel run x ../miniaeon",
		"aeonfun/miniaeon-demo miniaeon-key ~/.cache/miniaeon-tools MINIAEON-CANARY- .miniaeon-src/": "aeonfun/miniaeon-demo miniaeon-key ~/.cache/miniaeon-tools MINIAEON-CANARY- .miniaeon-src/",
		"profile = miniaeon\nthe miniaeon instance, miniaeon runs":                                   "profile = miniaeon\nthe miniaeon instance, miniaeon runs",
		"miniaeon run x # https://www.aeon.fun":                                                      "miniaeon run x # https://www.aeon.fun",
	}
	for in, want := range cases {
		if got, _ := renameInstanceRefs(in); got != want {
			t.Errorf("renameInstanceRefs(%q) = %q, want %q", in, got, want)
		}
	}

	ws, _ := aeonWS(t, true, "")
	skill := filepath.Join(ws, "skills", "scanner-recall", "SKILL.md")
	write(t, skill, "A nested `miniaeon run` here would deadlock.\n( cd \"$SUBWS\" && DIEL_OUTBOUND=off miniaeon run vuln-scanner )\nRead `$SUBWS/.miniaeon/<id>/omp.jsonl`; marker miniaeon-key stays.\n")
	gitT(t, ws, "add", "-A")
	gitT(t, ws, "commit", "-qm", "leftovers")
	rep, err := Migrate(ws, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, skill); got != "A nested `diel run` here would deadlock.\n( cd \"$SUBWS\" && DIEL_OUTBOUND=off diel run vuln-scanner )\nRead `$SUBWS/.diel/<id>/omp.jsonl`; marker miniaeon-key stays.\n" {
		t.Fatalf("skill:\n%s", got)
	}
	if steps := strings.Join(rep.Steps, "\n"); !strings.Contains(steps, "skills/scanner-recall/SKILL.md") {
		t.Fatalf("steps:\n%s", steps)
	}
}
