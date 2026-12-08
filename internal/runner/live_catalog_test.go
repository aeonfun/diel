//go:build live

package runner

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
)

// TestLive_A25_OpenRouterDefaultOnFreshHome runs the OpenRouter small default,
// pinned in [models] the way `aeon init --provider openrouter` writes it,
// from a fresh HOME, the way every Actions runner starts. A provider/model pin
// is passed to omp verbatim with no catalog lookup, and omp 18.8.3's bundled
// OpenRouter catalog lacked claude-haiku-5.5, so before the engine refreshed
// the catalog this pin was fuzzy-matched to the retired claude-3.5-haiku and
// failed "404 No endpoints found". The model must run as pinned, with no swap.
// One short OpenRouter call; needs OPENROUTER_API_KEY and omp on PATH (or
// AEON_OMP_PATH).
func TestLive_A25_OpenRouterDefaultOnFreshHome(t *testing.T) {
	if strings.TrimSpace(os.Getenv("OPENROUTER_API_KEY")) == "" {
		t.Skip("A25 needs OPENROUTER_API_KEY to run the OpenRouter default")
	}
	// A fresh HOME (no ~/.omp, no catalog cache, no refresh stamp) and the
	// provider default, not the suite's pin.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("AEON_LIVE_MODEL", "")
	want := config.DefaultModel("openrouter", "small")
	cfg := liveWS(t, merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
profile = "aeon-livetest-catalog"
provider = "openrouter"
[models]
small = "` + want + `"
[skills.greet]
enabled = true
write_scope = "own-memory"
model = "small"
`},
		skillFiles("greet", "Reply with a single short greeting sentence.", ""),
	))
	deps := withUsage(liveDeps(time.Now().UTC()), 0)
	rec, err := Run(context.Background(), cfg, Options{Skill: "greet", NoScore: true, NoGit: true, NoNotify: true}, deps)
	if rec == nil {
		t.Fatalf("run errored at the pipeline level: %v", err)
	}
	costf(t, rec)
	if err != nil || rec.Error != "" {
		t.Fatalf("%s failed on a fresh HOME: %v %s", want, err, rec.Error)
	}
	if len(rec.AttemptLog) == 0 || rec.AttemptLog[0].Model != want {
		t.Fatalf("attempts %+v, want the OpenRouter small default %s", rec.AttemptLog, want)
	}
	if rec.AttemptLog[0].CatalogRefresh != "" {
		t.Fatalf("catalog refresh failed: %s", rec.AttemptLog[0].CatalogRefresh)
	}
	if rec.ModelSwap != "" {
		t.Fatalf("omp swapped the pinned default: %s", rec.ModelSwap)
	}
	t.Logf("[A25] %s ran as pinned from a fresh HOME (actual %s)", want, rec.ActualModel)
}
