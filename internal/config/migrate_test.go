package config

import (
	"strings"
	"testing"
)

func TestMigrateRunsStepsInOrderAndKeepsComments(t *testing.T) {
	raw := []byte("# my notes\nversion = 1\n\n[omp]\nprovider = \"auto\" # keep me\n")
	steps := []Migration{
		{From: 2, Name: "two", Apply: func(s string) (string, error) { return s + "\n# step two\n", nil }},
		{From: 1, Name: "one", Apply: func(s string) (string, error) {
			return strings.Replace(s, `provider = "auto"`, `provider = "anthropic"`, 1), nil
		}},
	}
	out, ran, err := migrate(raw, steps, 3)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ran, ",") != "one,two" {
		t.Fatalf("ran %v", ran)
	}
	s := string(out)
	for _, want := range []string{"# my notes", "version = 3", `provider = "anthropic" # keep me`, "# step two"} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in\n%s", want, s)
		}
	}
	if _, _, err := migrate([]byte("version = 4\n"), steps, 3); err == nil {
		t.Fatal("a newer file must not be migrated down")
	}
	if _, _, err := migrate([]byte("version = 1\n"), nil, 2); err == nil {
		t.Fatal("a missing step must fail")
	}
	same, ran, err := Migrate([]byte("version = 1\n"))
	if err != nil || len(ran) != 0 || string(same) != "version = 1\n" {
		t.Fatalf("current file changed: %q %v %v", same, ran, err)
	}
}

func TestVersionErrorTellsWhatToRun(t *testing.T) {
	if !strings.Contains(VersionError(Version+1).Error(), "diel update") {
		t.Fatal("a newer diel.toml should point at diel update")
	}
}

func TestUpdateSection(t *testing.T) {
	f, err := ParseBytes([]byte("version = 1\n[update]\nchannel = \"edge\"\ncheck = false\n"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if f.UpdateChannel() != "edge" || f.UpdateCheck() {
		t.Fatalf("channel %s check %v", f.UpdateChannel(), f.UpdateCheck())
	}
	if _, err := ParseBytes([]byte("version = 1\n[update]\nchannel = \"beta\"\n"), t.TempDir()); err == nil {
		t.Fatal("unknown channel must not load")
	}
	d, _ := ParseBytes([]byte("version = 1\n"), t.TempDir())
	if d.UpdateChannel() != "stable" || !d.UpdateCheck() {
		t.Fatal("defaults: stable, check on")
	}
}

func TestMigrateLeavesTableVersionKeysAlone(t *testing.T) {
	raw := []byte("version = 1\n\n[skills.x]\nversion = 1\n")
	out, _, err := migrate(raw, []Migration{{From: 1, Name: "noop", Apply: func(s string) (string, error) { return s, nil }}}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "version = 2\n\n[skills.x]\nversion = 1\n" {
		t.Fatalf("got %q", out)
	}
}
