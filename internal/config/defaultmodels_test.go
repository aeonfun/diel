package config

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// aheadOfPin are defaults newer than the pinned omp's catalog, with the first
// omp release that lists them. Drop an entry when the pin reaches it.
var aheadOfPin = map[string]string{}

// TestDefaultModelsInPinnedCatalog: every default must be a selector the pinned
// omp lists for that provider. omp v18.6.3 silently runs a near match for an id
// it does not list (claude-haiku-5-5 runs as claude-haiku-4-5), so a default
// that is not in the catalog is a wrong model, not a slow error. An id listed
// in aheadOfPin is a known exception, and must leave it once it is listed.
func TestDefaultModelsInPinnedCatalog(t *testing.T) {
	f, err := os.Open(filepath.Join("testdata", "omp-models.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	catalog := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); line != "" && !strings.HasPrefix(line, "#") {
			catalog[line] = true
		}
	}
	for provider, d := range DefaultModels {
		for tier, sel := range map[string]string{"top": d.Top, "standard": d.Standard, "small": d.Small, "scorer": d.Scorer} {
			// The engine declares bankr per run (omp.DeclaresProvider); its ids
			// come from the gateway's own listing, not omp's catalog.
			if provider == "bankr" && strings.HasPrefix(sel, "bankr/") {
				continue
			}
			if sel == "" {
				t.Errorf("%s: %s default is empty", provider, tier)
				continue
			}
			if !strings.HasPrefix(sel, provider+"/") {
				t.Errorf("%s: %s default %q is not qualified with its own provider", provider, tier, sel)
			}
			if _, ahead := aheadOfPin[sel]; ahead == catalog[sel] {
				if ahead {
					t.Errorf("%s: %s default %q is in the pinned omp catalog now; drop it from aheadOfPin", provider, tier, sel)
				} else {
					t.Errorf("%s: %s default %q is not in the pinned omp catalog", provider, tier, sel)
				}
			}
		}
	}
}

func TestDefaultModelTiers(t *testing.T) {
	for _, c := range []struct{ provider, tier, want string }{
		{"anthropic", "", "anthropic/claude-sonnet-5-5"},
		{"anthropic", "auto", "anthropic/claude-sonnet-5-5"},
		{"anthropic", "standard", "anthropic/claude-sonnet-5-5"},
		{"anthropic", "top", "anthropic/claude-opus-5-5"},
		{"anthropic", "slow", "anthropic/claude-opus-5-5"},
		{"anthropic", "small", "anthropic/claude-haiku-5-5"},
		{"anthropic", "smol", "anthropic/claude-haiku-5-5"},
		{"anthropic", "scorer", "anthropic/claude-haiku-5-5"},
		{" Anthropic ", "top", "anthropic/claude-opus-5-5"},
		{"openai-codex", "small", "openai-codex/gpt-6-luna"},
		{"auto", "standard", ""},
		{"no-such-provider", "standard", ""},
		{"anthropic", "anthropic/claude-sonnet-5", ""},
	} {
		if got := DefaultModel(c.provider, c.tier); got != c.want {
			t.Errorf("DefaultModel(%q, %q) = %q, want %q", c.provider, c.tier, got, c.want)
		}
	}
}

// TestWorkflowModelsMatchDefaults keeps the model literals CI pins by hand on
// the table: AEON_LIVE_MODEL runs the live and scorer-eval suites on the
// anthropic small default, so a table change that forgets the YAML fails here.
func TestWorkflowModelsMatchDefaults(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", ".github", "workflows", "*.yml"))
	if err != nil {
		t.Fatal(err)
	}
	live := regexp.MustCompile(`AEON_LIVE_MODEL:\s*(\S+)`)
	want := DefaultModels["anthropic"].Small
	checked := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range live.FindAllStringSubmatch(string(raw), -1) {
			checked++
			if m[1] != want {
				t.Errorf("%s: AEON_LIVE_MODEL %s, want %s (DefaultModels anthropic small)", f, m[1], want)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no workflow sets AEON_LIVE_MODEL; the pattern or paths are stale")
	}
}

// TestReadmeModelTableMatchesDefaults keeps the default-model table in
// docs/models.md and the scaffold's [models] comment on the table they describe.
func TestReadmeModelTableMatchesDefaults(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "models.md"))
	if err != nil {
		t.Fatal(err)
	}
	cell := func(s string) string { return strings.Trim(strings.TrimSpace(s), "`") }
	rows := map[string][]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		parts := strings.Split(strings.TrimSpace(line), "|")
		if len(parts) != 6 {
			continue
		}
		if _, ok := DefaultModels[cell(parts[1])]; ok {
			rows[cell(parts[1])] = []string{cell(parts[2]), cell(parts[3]), cell(parts[4])}
		}
	}
	for provider, d := range DefaultModels {
		row, ok := rows[provider]
		if !ok {
			t.Errorf("README default-model table has no %s row", provider)
			continue
		}
		if d.Scorer != d.Small {
			t.Errorf("%s: the README shows small and scorer in one column; split it", provider)
		}
		for i, want := range []string{d.Top, d.Standard, d.Small} {
			if got := provider + "/" + row[i]; got != want {
				t.Errorf("README %s column %d = %s, want %s", provider, i+1, got, want)
			}
		}
	}
	ref, err := os.ReadFile(filepath.Join("..", "..", "docs", "configuration.md"))
	if err != nil {
		t.Fatal(err)
	}
	d := DefaultModels["anthropic"]
	for _, sel := range []string{d.Top, d.Standard, d.Small} {
		if !strings.Contains(string(ref), `"`+sel+`"`) {
			t.Errorf("docs/configuration.md [models] example does not name %s", sel)
		}
	}
}
