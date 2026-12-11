package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyProposalCatchesBadArtifacts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		files  []mutationFile
		onDisk map[string]string // pre-existing workspace files, relative to root
		wantR  string            // substring expected in a reason, or "" if it should pass
	}{
		{"good-config", []mutationFile{{Path: "diel.toml", Kind: "modified", Bytes: []byte("version = 1\n")}}, nil, ""},
		{"bad-config", []mutationFile{{Path: "diel.toml", Kind: "modified", Bytes: []byte("version = 1\n[skills.x]\nrisk = \"bogus\"\n")}}, nil, "diel.toml"},
		{"bad-toml", []mutationFile{{Path: "diel.toml", Kind: "modified", Bytes: []byte("this = = broken\n")}}, nil, "diel.toml"},
		// A good skill ships its skill.toml and its entrypoint together.
		{"good-skill", []mutationFile{
			{Path: "skills/digest/skill.toml", Kind: "added", Bytes: []byte("name = \"digest\"\n")},
			{Path: "skills/digest/SKILL.md", Kind: "added", Bytes: []byte("# digest\n")},
		}, nil, ""},
		// Editing only skill.toml is fine when its entrypoint already exists on disk.
		{"good-skill-entry-on-disk", []mutationFile{
			{Path: "skills/digest/skill.toml", Kind: "modified", Bytes: []byte("name = \"digest\"\nrisk = \"low\"\n")},
		}, map[string]string{"skills/digest/SKILL.md": "# digest\n"}, ""},
		// The reported bug: entrypoint doubles the skill's own directory.
		{"doubled-entrypoint", []mutationFile{
			{Path: "skills/inventory-brief/skill.toml", Kind: "added", Bytes: []byte("name = \"inventory-brief\"\nentrypoint = \"inventory-brief/SKILL.md\"\n")},
			{Path: "skills/inventory-brief/SKILL.md", Kind: "added", Bytes: []byte("# inventory-brief\n")},
		}, nil, "entrypoint"},
		// A manifest that parses but names a nonexistent entrypoint.
		{"missing-entrypoint", []mutationFile{
			{Path: "skills/digest/skill.toml", Kind: "added", Bytes: []byte("name = \"digest\"\n")},
		}, nil, "entrypoint"},
		// Name that does not match its directory is held at proposal time, not run time.
		{"name-mismatch", []mutationFile{
			{Path: "skills/digest/skill.toml", Kind: "added", Bytes: []byte("name = \"other\"\n")},
			{Path: "skills/digest/SKILL.md", Kind: "added", Bytes: []byte("# x\n")},
		}, nil, "does not match its directory"},
		{"bad-skill", []mutationFile{{Path: "skills/digest/skill.toml", Kind: "added", Bytes: []byte("name = \n")}}, nil, "skill.toml"},
		{"blanked", []mutationFile{{Path: "STRATEGY.md", Kind: "modified", Bytes: []byte("   \n")}}, nil, "blanks"},
		{"deleted-ok", []mutationFile{{Path: "skills/old/skill.toml", Kind: "deleted"}}, nil, ""},
		// skill-writer moves long code into skills/<name>/scripts/ and calls it by path.
		{"skill-with-script", []mutationFile{
			{Path: "skills/feed-watch/skill.toml", Kind: "added", Bytes: []byte("name = \"feed-watch\"\ntools = [\"read\", \"write\", \"bash\"]\n")},
			{Path: "skills/feed-watch/SKILL.md", Kind: "added", Bytes: []byte("# feed-watch\n\nRun `timeout 300 python3 -I skills/feed-watch/scripts/fetch.py --since 1d`.\n")},
			{Path: "skills/feed-watch/scripts/fetch.py", Kind: "added", Bytes: []byte("print('ok')\n")},
		}, nil, ""},
		// A SKILL.md edit may call a script that is already on disk.
		{"skill-script-on-disk", []mutationFile{
			{Path: "skills/feed-watch/SKILL.md", Kind: "modified", Bytes: []byte("Run skills/feed-watch/scripts/fetch.py.\n")},
		}, map[string]string{"skills/feed-watch/scripts/fetch.py": "print('ok')\n"}, ""},
		// Another skill's scripts are not this proposal's to ship.
		{"other-skill-script", []mutationFile{
			{Path: "skills/feed-watch/SKILL.md", Kind: "modified", Bytes: []byte("Reuse skills/my-tweets/scripts/tweets.py.\n")},
		}, nil, ""},
		{"missing-script", []mutationFile{
			{Path: "skills/feed-watch/skill.toml", Kind: "added", Bytes: []byte("name = \"feed-watch\"\n")},
			{Path: "skills/feed-watch/SKILL.md", Kind: "added", Bytes: []byte("Run `python3 -I skills/feed-watch/scripts/fetch.py`.\n")},
		}, nil, "skills/feed-watch/scripts/fetch.py, which the proposal does not add"},
		{"blank-script", []mutationFile{
			{Path: "skills/feed-watch/SKILL.md", Kind: "added", Bytes: []byte("Run skills/feed-watch/scripts/fetch.py\n")},
			{Path: "skills/feed-watch/scripts/fetch.py", Kind: "added", Bytes: []byte("\n")},
		}, nil, "blanks"},
		{"script-escapes-dir", []mutationFile{
			{Path: "skills/feed-watch/SKILL.md", Kind: "added", Bytes: []byte("Run skills/feed-watch/scripts/../../evolve/SKILL.md\n")},
		}, nil, "leaves skills/feed-watch/scripts/"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ws := t.TempDir()
			for rel, body := range c.onDisk {
				abs := filepath.Join(ws, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			reasons := verifyProposal(ws, c.files)
			if c.wantR == "" {
				if len(reasons) != 0 {
					t.Fatalf("expected pass, got %v", reasons)
				}
				return
			}
			if len(reasons) == 0 || !strings.Contains(strings.Join(reasons, "|"), c.wantR) {
				t.Fatalf("want reason containing %q, got %v", c.wantR, reasons)
			}
		})
	}
}
