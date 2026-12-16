package skill

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestUnknownKeys(t *testing.T) {
	cases := []struct {
		name string
		toml string
		want []UnknownKey
	}{
		{"clean", "name = \"x\"\ntools = [\"read\"]\nsecrets = [\"A\"]\n", nil},
		{"nested known tables", "name = \"x\"\n[required_tool_work]\ntask = 2\n[model_hints]\nopenai-codex = \"openai-codex/gpt-5\"\n", nil},
		{"singular slips", "tool = [\"read\"]\nsecret = [\"FOO\"]\ncapabilites = [\"repository_read\"]\n", []UnknownKey{
			{"tool", "tools"}, {"secret", "secrets"}, {"capabilites", "capabilities"},
		}},
		{"no near match", "name = \"x\"\nfrobnicate = true\n", []UnknownKey{{"frobnicate", ""}}},
		{"unknown table", "name = \"x\"\n[mcp]\nbrew = true\n", []UnknownKey{{"mcp", ""}}},
		{"keys match case-insensitively, as Load reads them", "Tools = [\"read\"]\n", nil},
	}
	for _, c := range cases {
		got, err := UnknownKeys([]byte(c.toml))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
	if _, err := UnknownKeys([]byte("name = ")); err == nil {
		t.Error("a syntax error must be returned, not reported as unknown keys")
	}
}

// Every skill.toml shipped in the repo (skills, examples, scaffold templates)
// must read cleanly, so the doctor finding never cries wolf on a
// manifest we publish.
func TestNoUnknownKeysInRepoManifests(t *testing.T) {
	root := filepath.Join("..", "..")
	n := 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == "testdata") {
			return filepath.SkipDir
		}
		if d.IsDir() || d.Name() != "skill.toml" {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		n++
		keys, err := UnknownKeys(raw)
		if err != nil {
			t.Errorf("%s: %v", p, err)
		} else if len(keys) > 0 {
			t.Errorf("%s: unknown keys %+v", p, keys)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("found no skill.toml files; the walk root is wrong")
	}
	t.Logf("checked %d manifests", n)
}
