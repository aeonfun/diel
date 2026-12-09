package update

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/merge3"
	"github.com/aeonfun/aeon-next/internal/scaffold"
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
	for _, p := range []string{"aeon", ".github/workflows/aeon.yml", ".github/workflows/aeon-secrets.yml"} {
		if err := os.Remove(filepath.Join(ws, filepath.FromSlash(p))); err != nil {
			t.Fatal(err)
		}
	}
	wf := "on: push\n# miniaeon:engine-source begin\nENGINE_PIN: \"aeonfun/miniaeon@9dac9dc\"\n# miniaeon:engine-source end\nenv:\n  K: ${{ secrets.MINIAEON_SOURCE_TOKEN }}\n  W: $MINIAEON_WORKSPACE\n"
	write(t, filepath.Join(ws, ".github/workflows/miniaeon.yml"), wf)
	write(t, filepath.Join(ws, "miniaeon"), "#!/bin/sh\n")
	write(t, filepath.Join(ws, NoticeFile), "{\"key\":\"6a3b60b\"}\n")
	cfg := read(t, filepath.Join(ws, "aeon.toml"))
	cfg = strings.Replace(cfg, "source_repo = \"\"", "source_repo = \"aeonfun/miniaeon\"", 1)
	cfg += "\n[update]\nchannel = \"edge\"\n\n[secrets.pass]\nMINIAEON_SOURCE_TOKEN = \"api/x\"\n"
	write(t, filepath.Join(ws, "aeon.toml"), cfg)
	write(t, filepath.Join(ws, "miniaeon.lock"), `{"version":"9dac9dc","repo":"aeonfun/miniaeon","channel":"edge","files":{"miniaeon":"`+merge3.Hash([]byte("#!/bin/sh\n"))+`","AGENTS.md":"x",".github/workflows/miniaeon.yml":"y"}}`+"\n")
	gitT(t, ws, "add", "-A")
	gitT(t, ws, "commit", "-qm", "miniaeon workspace")

	c, err := config.Load(filepath.Join(ws, "aeon.toml"))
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
	if !ok || l.Repo != DefaultRepo || l.Channel != "stable" || l.Files["AGENTS.md"] != "x" || l.Files["aeon"] != "" || l.Files[".github/workflows/aeon.yml"] != "" {
		t.Fatalf("lock %+v", l)
	}
	c, err = config.Load(filepath.Join(ws, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Actions.SourceRepo != DefaultRepo || c.UpdateChannel() != "stable" {
		t.Fatalf("aeon.toml source %q channel %q", c.Actions.SourceRepo, c.UpdateChannel())
	}
	if !strings.Contains(read(t, filepath.Join(ws, "aeon.toml")), "AEON_SOURCE_TOKEN = \"api/x\"") {
		t.Fatal("pass name not renamed")
	}
	if strings.Join(rep.Secrets, ",") != "MINIAEON_SOURCE_TOKEN -> AEON_SOURCE_TOKEN" {
		t.Fatalf("secrets %v", rep.Secrets)
	}
	if found := Legacy(ws, c); len(found) != 0 {
		t.Fatalf("still legacy: %v", found)
	}
	if st := gitT(t, ws, "status", "--porcelain"); st != "" {
		t.Fatalf("not all committed:\n%s", st)
	}
}
