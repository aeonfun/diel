package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSuggest(t *testing.T) {
	opts := []string{"own-memory", "shared-memory", "skills", "none"}
	for got, want := range map[string]string{"own": "own-memory", "skils": "skills", "nothing": "", "shared": "shared-memory"} {
		if s := Suggest(got, opts); s != want {
			t.Errorf("Suggest(%q) = %q, want %q", got, s, want)
		}
	}
}

// A wrong enum names every allowed value and the likely one; a TOML mistake
// names the line and the diel.toml key, not the Go struct field.
func TestReadableConfigErrors(t *testing.T) {
	if _, err := ParseBytes([]byte("version = 1\n[skills.heartbeat]\nwrite_scope = \"own\"\n"), t.TempDir()); err == nil ||
		!strings.Contains(err.Error(), "use one of: ") || !strings.Contains(err.Error(), `did you mean "own-memory"?`) {
		t.Fatalf("enum error = %v", err)
	}
	for in, want := range map[string][]string{
		"version = 1\n[scheduler]\nmax_turns = \"lots\"\n":  {"diel.toml line 3, scheduler.max_turns: must be a number, not a TOML string", `3| max_turns = "lots"`},
		"version = 1\n[scheduler]\ntimezone = \"UTC\n":      {"diel.toml line 3 col", "closing quote missing"},
		"version = 1\n[skills.heartbeat]\nenabled = treu\n": {"diel.toml line 3 col", `expected keyword "true"`},
	} {
		path := filepath.Join(t.TempDir(), "diel.toml")
		if err := os.WriteFile(path, []byte(in), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		if err == nil {
			t.Fatalf("%q loaded", in)
		}
		for _, w := range want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("error for %q lacks %q:\n%v", in, w, err)
			}
		}
		if strings.Contains(err.Error(), "config.Scheduler") {
			t.Errorf("error names the Go field:\n%v", err)
		}
	}
}
