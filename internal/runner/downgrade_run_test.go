package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// recordingOMP is a REAL (non-fake) invoker: it deliberately omits Fake(), so
// runner.isFake reports false and the real-omp model-resolution + downgrade
// branch executes (the fakeOMP path skips it). It records how many times it was
// called and the model selector it was handed.
type recordingOMP struct {
	calls     int
	lastModel string
}

func (r *recordingOMP) Run(_ context.Context, req omp.Request) (omp.Result, error) {
	r.calls++
	r.lastModel = req.Model
	return omp.Result{Text: "DOWNGRADE_OK", Usage: omp.Usage{InputTokens: 1, OutputTokens: 1}}, nil
}

// writeDowngradeInstance scaffolds a workspace whose single skill requests the
// given tier with NO [models] mapping, and points omp at a binary that does not
// exist. Model discovery (`omp models`) therefore fails deterministically, and
// the provider has no config.DefaultModels entry, so no concrete model resolves
// for the tier -- the exact "no model for the requested tier" precondition the
// downgrade gate branches on, with no host omp or network involved.
func writeDowngradeInstance(t *testing.T, root, tier string, allowDowngrade bool) {
	writeDowngradeInstanceFor(t, root, "mistral", tier, allowDowngrade)
}

func writeDowngradeInstanceFor(t *testing.T, root, provider, tier string, allowDowngrade bool) {
	t.Helper()
	ad := ""
	if allowDowngrade {
		ad = "allow_downgrade = true\n"
	}
	files := map[string]string{
		"aeon.toml": `version = 1
[omp]
binary = "/nonexistent/aeon-omp-downgrade-test"
provider = "` + provider + `"
[skills.dg]
enabled = true
write_scope = "own-memory"
model = "` + tier + `"
`,
		"skills/dg/skill.toml": `name = "dg"
entrypoint = "SKILL.md"
write_scope = "own-memory"
model = "` + tier + `"
tools = ["read", "write"]
` + ad,
		"skills/dg/SKILL.md": "# dg\nReply with DOWNGRADE_OK.\n",
		"AGENTS.md":          "Aeon Next\n",
		"STRATEGY.md":        "defaults\n",
		"memory/MEMORY.md":   "index\n",
	}
	for p, b := range files {
		path := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func runDowngrade(t *testing.T, root string) (*recordingOMP, *ledger.Record, error) {
	t.Helper()
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	rec := &recordingOMP{}
	got, runErr := Run(context.Background(), cfg,
		Options{Skill: "dg", NoGit: true, NoScore: true, NoNotify: true},
		Deps{OMP: rec, Git: noopGit{}, Notify: skipNotify{},
			Now: func() time.Time { return time.Date(2026, 9, 5, 8, 0, 0, 0, time.UTC) }})
	return rec, got, runErr
}

// TestDowngradeGate covers gap 13's decision logic deterministically. When the
// requested tier resolves to no concrete model, allow_downgrade decides whether
// the run is skipped or proceeds on omp's own (cheaper) auto-selection; the
// baseline standard/auto tier always auto-selects rather than skip. A provider
// key makes the auth gate pass; the non-existent omp binary makes model
// discovery fail without a network, forcing the no-concrete-model precondition.
// The live half (a real omp actually picking a cheaper model) remains an
// A-scenario.
func TestDowngradeGate(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-downgrade-test") // HasAuth passes, no real sub needed
	// The instance's own provider has a key too, so the skip is the tier rule,
	// not the missing-login one.
	t.Setenv("MISTRAL_API_KEY", "mistral-downgrade-test")
	// A broken override keeps model discovery off a cached or PATH omp.
	t.Setenv(omp.PathEnv, "/nonexistent/aeon-omp-downgrade-test")

	// A non-baseline tier (top) with allow_downgrade = false is skipped before any
	// omp call, and the skip is fatal (returns an error). The bare tier keyword is
	// never handed to omp.
	t.Run("top blocked", func(t *testing.T) {
		root := t.TempDir()
		writeDowngradeInstance(t, root, "top", false)
		rec, got, err := runDowngrade(t, root)
		if err == nil {
			t.Fatal("a downgrade-blocked run should return the fatal skip error")
		}
		if rec.calls != 0 {
			t.Fatalf("omp must not be called when downgrade is blocked, calls=%d", rec.calls)
		}
		if got == nil || !strings.Contains(got.Error, "allow_downgrade") {
			t.Fatalf("want the allow_downgrade skip reason, got %+v", got)
		}
		if got.SkillSuccess == nil || *got.SkillSuccess {
			t.Fatal("a skipped skill must not report success")
		}
	})

	// The same tier with allow_downgrade = true proceeds and hands omp an EMPTY
	// selector (never the bare "top" keyword), so omp auto-selects a cheaper model.
	t.Run("top allowed", func(t *testing.T) {
		root := t.TempDir()
		writeDowngradeInstance(t, root, "top", true)
		rec, got, err := runDowngrade(t, root)
		if err != nil {
			t.Fatal(err)
		}
		if rec.calls != 1 {
			t.Fatalf("want exactly one omp call, got %d", rec.calls)
		}
		if rec.lastModel != "" {
			t.Fatalf("a downgrade should hand omp an empty selector, got %q", rec.lastModel)
		}
		if got.SkillSuccess == nil || !*got.SkillSuccess {
			t.Fatalf("an allowed downgrade run should succeed: %+v", got)
		}
	})

	// The baseline standard tier is exempt from the skip even with
	// allow_downgrade = false: nothing lower to refuse, so it auto-selects.
	t.Run("standard baseline auto-selects", func(t *testing.T) {
		root := t.TempDir()
		writeDowngradeInstance(t, root, "standard", false)
		rec, _, err := runDowngrade(t, root)
		if err != nil {
			t.Fatal(err)
		}
		if rec.calls != 1 {
			t.Fatalf("baseline standard must proceed, calls=%d", rec.calls)
		}
		if rec.lastModel != "" {
			t.Fatalf("baseline should hand omp an empty selector, got %q", rec.lastModel)
		}
	})

	// A provider with a config.DefaultModels entry runs the tier on its default
	// even when the catalog cannot be read, so there is nothing to downgrade.
	t.Run("covered provider runs its default", func(t *testing.T) {
		root := t.TempDir()
		writeDowngradeInstanceFor(t, root, "anthropic", "top", false)
		rec, got, err := runDowngrade(t, root)
		if err != nil {
			t.Fatal(err)
		}
		if want := config.DefaultModel("anthropic", "top"); rec.lastModel != want {
			t.Fatalf("model = %q, want the anthropic top default %q", rec.lastModel, want)
		}
		if got.Provider != "anthropic" {
			t.Fatalf("provider = %q, want anthropic", got.Provider)
		}
	})
}

// A run whose provider has no key names the key and the login, not the tier
// rule (a fresh openrouter instance said "allow_downgrade=false").
func TestNoLoginMessage(t *testing.T) {
	if got := noLoginMessage("openrouter"); !strings.Contains(got, "OPENROUTER_API_KEY") || !strings.Contains(got, "aeon auth login openrouter") {
		t.Fatalf("noLoginMessage = %q", got)
	}
	// A provider id Aeon Next does not know cannot be logged in to.
	if got := noLoginMessage("nosuchprov"); !strings.Contains(got, "unknown provider nosuchprov") || strings.Contains(got, "aeon auth login") {
		t.Fatalf("noLoginMessage(unknown) = %q", got)
	}
	// A key omp lists no models with is named as the likely cause.
	t.Setenv("XAI_API_KEY", "xai-fake")
	if got := unusableLoginMessage("xai-oauth", "small"); !strings.Contains(got, "replace XAI_API_KEY") || !strings.Contains(got, "[models] small") {
		t.Fatalf("unusableLoginMessage = %q", got)
	}
}

// A --model prefix Aeon Next or omp knows is never refused as unknown; the
// omp catalog is only read for one neither table has.
func TestUnknownSelectorProviderKnownIDs(t *testing.T) {
	for _, p := range []string{"openrouter", "anthropic", "openai", "google", "claude", "OpenRouter"} {
		if unknownSelectorProvider(&config.File{}, p) {
			t.Errorf("%s refused as unknown", p)
		}
	}
}
