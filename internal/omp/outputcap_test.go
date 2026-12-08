package omp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestOutputCapModelIDs(t *testing.T) {
	t.Parallel()
	cases := map[string][]string{
		"openrouter/z-ai/glm-4.7-flash":      {"z-ai/glm-4.7-flash"},
		"openrouter/openai/gpt-oss-20b:free": {"openai/gpt-oss-20b:free"},
		"openrouter/openai/gpt-4.1-mini:low": {"openai/gpt-4.1-mini:low", "openai/gpt-4.1-mini"},
		"anthropic/claude-sonnet-5":          nil,
		"openrouter/":                        nil,
		"standard":                           nil,
		"":                                   nil,
	}
	for model, want := range cases {
		if got := OutputCapModelIDs(model); !reflect.DeepEqual(got, want) {
			t.Errorf("OutputCapModelIDs(%q) = %v, want %v", model, got, want)
		}
	}
}

// capOverride decodes the generated models.yml (JSON is valid YAML) into the
// fields omp reads for one OpenRouter model override.
type capOverride struct {
	MaxTokens int `json:"maxTokens"`
	Compat    struct {
		AlwaysSendMaxTokens bool `json:"alwaysSendMaxTokens"`
	} `json:"compat"`
}

func parseCapModels(t *testing.T, raw []byte) map[string]capOverride {
	t.Helper()
	var doc struct {
		Providers map[string]struct {
			ModelOverrides map[string]capOverride `json:"modelOverrides"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("models.yml is not the expected override document: %v\n%s", err, raw)
	}
	return doc.Providers["openrouter"].ModelOverrides
}

// fakeCapOMP installs a fake omp that answers `--version`, lists an OpenRouter
// catalog (in the `omp models <provider> --json` shape of v18.1.22) in which openai/gpt-4.1-mini has maxTokens 32768 (the catalog value
// from the #333 report), and on a run copies the models.yml and HOME it sees
// into dir so the test can inspect what the real omp would have loaded.
func fakeCapOMP(t *testing.T, dir string) string {
	t.Helper()
	bin := filepath.Join(dir, "omp")
	stub := `#!/bin/sh
[ "$1" = "--version" ] && { echo fake-omp 1.0.0; exit 0; }
for a in "$@"; do
  if [ "$a" = "models" ]; then
    echo '{"models":[{"provider":"openrouter","id":"openai/gpt-4.1-mini","maxTokens":32768},{"provider":"openrouter","id":"z-ai/glm-4.7-flash","maxTokens":117964}]}'
    exit 0
  fi
done
printf '%s' "$HOME" > "` + dir + `/seen-home"
cp "$HOME/.omp/profiles/aeon/agent/models.yml" "` + dir + `/seen-models.yml" 2>/dev/null
cat "$HOME/.omp/profiles/aeon/agent/agent.db" > "` + dir + `/seen-vault" 2>/dev/null
echo '{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"DONE"}]}}'
`
	if err := os.WriteFile(bin, []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(PathEnv, bin)
	return bin
}

// fakeOperatorHome creates an operator ~/.omp with a aeon profile vault and
// points HOME (and TMPDIR, for the isolated home) into the test dir.
func fakeOperatorHome(t *testing.T, dir string) (realOmp string) {
	t.Helper()
	t.Setenv("TMPDIR", filepath.Join(dir, "tmp"))
	if err := os.MkdirAll(filepath.Join(dir, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	realHome := filepath.Join(dir, "home")
	realOmp = filepath.Join(realHome, ".omp")
	agent := filepath.Join(realOmp, "profiles", "aeon", "agent")
	if err := os.MkdirAll(agent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agent, "agent.db"), []byte("vault"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(realOmp, "agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", realHome)
	return realOmp
}

// TestExecCapsOpenRouterCompletion is the #333 regression: a run on an
// OpenRouter model whose catalog ceiling (32768) is below OpenRouter's implicit
// reservation (65536) must launch omp with a models.yml override that makes it
// send an explicit ceiling, clamped to the catalog value, while the operator's
// vault stays reachable and the operator's ~/.omp is left untouched.
func TestExecCapsOpenRouterCompletion(t *testing.T) {
	dir := t.TempDir()
	realOmp := fakeOperatorHome(t, dir)
	bin := fakeCapOMP(t, dir)

	res, err := Exec{}.Run(context.Background(), Request{
		Binary:          bin,
		Workspace:       dir,
		Prompt:          "go",
		Profile:         "aeon",
		Model:           "openrouter/openai/gpt-4.1-mini",
		MaxOutputTokens: 60000,
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Text != "DONE" {
		t.Fatalf("text = %q", res.Text)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "seen-models.yml"))
	if err != nil {
		t.Fatal("omp saw no models.yml in its profile agent dir: the cap never reached omp")
	}
	got := parseCapModels(t, raw)["openai/gpt-4.1-mini"]
	if got.MaxTokens != 32768 {
		t.Errorf("maxTokens = %d, want 32768 (60000 clamped to the catalog ceiling)", got.MaxTokens)
	}
	if !got.Compat.AlwaysSendMaxTokens {
		t.Error("compat.alwaysSendMaxTokens not set: omp would still omit the ceiling on OpenRouter")
	}
	if vault, _ := os.ReadFile(filepath.Join(dir, "seen-vault")); string(vault) != "vault" {
		t.Errorf("operator vault not reachable through the capped HOME (read %q)", vault)
	}
	seenHome, _ := os.ReadFile(filepath.Join(dir, "seen-home"))
	if _, err := os.Stat(string(seenHome)); !os.IsNotExist(err) {
		t.Errorf("per-run HOME %s not removed after the run (stat err %v)", seenHome, err)
	}
	for _, name := range modelsConfigFiles {
		if _, err := os.Stat(filepath.Join(realOmp, "profiles", "aeon", "agent", name)); err == nil {
			t.Errorf("operator ~/.omp gained %s", name)
		}
	}
}

// A cap below the catalog value is used as configured.
func TestExecOutputCapBelowCatalog(t *testing.T) {
	dir := t.TempDir()
	fakeOperatorHome(t, dir)
	bin := fakeCapOMP(t, dir)
	if _, err := (Exec{}).Run(context.Background(), Request{
		Binary: bin, Workspace: dir, Prompt: "go", Profile: "aeon",
		Model: "openrouter/z-ai/glm-4.7-flash", MaxOutputTokens: 16000,
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "seen-models.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if got := parseCapModels(t, raw)["z-ai/glm-4.7-flash"].MaxTokens; got != 16000 {
		t.Errorf("maxTokens = %d, want 16000", got)
	}
}

// No cap, a non-OpenRouter model, or an operator-owned models.yml leaves omp on
// the shared isolated HOME with no generated models config.
func TestExecOutputCapNotApplied(t *testing.T) {
	cases := []struct {
		name     string
		model    string
		limit    int
		operator bool
	}{
		{"unset", "openrouter/openai/gpt-4.1-mini", 0, false},
		{"anthropic", "anthropic/claude-sonnet-5", 16000, false},
		{"operator models.yml", "openrouter/openai/gpt-4.1-mini", 16000, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			realOmp := fakeOperatorHome(t, dir)
			bin := fakeCapOMP(t, dir)
			opFile := filepath.Join(realOmp, "profiles", "aeon", "agent", "models.yml")
			if tc.operator {
				if err := os.WriteFile(opFile, []byte("providers: {}\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := (Exec{}).Run(context.Background(), Request{
				Binary: bin, Workspace: dir, Prompt: "go", Profile: "aeon",
				Model: tc.model, MaxOutputTokens: tc.limit,
			}); err != nil {
				t.Fatal(err)
			}
			seenHome, _ := os.ReadFile(filepath.Join(dir, "seen-home"))
			if want := filepath.Join(os.TempDir(), "aeon-omp-home", "aeon"); string(seenHome) != want {
				t.Errorf("HOME = %q, want the shared isolated home %q", seenHome, want)
			}
			raw, _ := os.ReadFile(filepath.Join(dir, "seen-models.yml"))
			if tc.operator {
				if string(raw) != "providers: {}\n" {
					t.Errorf("operator models.yml replaced: %q", raw)
				}
			} else if len(raw) != 0 {
				t.Errorf("unexpected models.yml: %s", raw)
			}
		})
	}
}

// A delegated child inherits the parent's capped HOME. Its own isolated home
// and its own capped home must both resolve the operator's real ~/.omp, not
// the parent's temporary view, which is deleted when the parent run ends.
func TestOutputCapHomeNestedChild(t *testing.T) {
	dir := t.TempDir()
	realOmp := fakeOperatorHome(t, dir)
	bin := fakeCapOMP(t, dir)
	req := Request{Profile: "aeon", Model: "openrouter/openai/gpt-4.1-mini", MaxOutputTokens: 8000}
	parent, cleanup, _, err := outputCapHome(context.Background(), bin, os.Environ(), req)
	if err != nil || parent == "" {
		t.Fatalf("parent cap home = %q, %v", parent, err)
	}
	defer cleanup()

	t.Setenv("HOME", parent)
	if got, err := realOmpDir(); err != nil || got != realOmp {
		t.Fatalf("child realOmpDir = %q (%v), want %q", got, err, realOmp)
	}
	iso := isolatedHome("aeon")
	want := filepath.Join(realOmp, "profiles", "aeon")
	if target, err := os.Readlink(filepath.Join(iso, ".omp", "profiles", "aeon")); err != nil || target != want {
		t.Fatalf("child isolated home links %q (%v), want %q", target, err, want)
	}
	child, cleanupChild, _, err := outputCapHome(context.Background(), bin, os.Environ(), req)
	if err != nil || child == "" {
		t.Fatalf("child cap home = %q, %v", child, err)
	}
	defer cleanupChild()
	vault := filepath.Join(child, ".omp", "profiles", "aeon", "agent", "agent.db")
	if target, err := os.Readlink(vault); err != nil || !strings.HasPrefix(target, realOmp) {
		t.Fatalf("child vault links %q (%v), want under %q", target, err, realOmp)
	}
}
