//go:build live

package runner

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/providerpause"
)

// ---- A22-A24 provider failures and their remedies ---------------------------
//
// Each drives one real provider failure through real omp and checks the class,
// the pause and the remedy the operator is handed. None spends money: a bogus
// key, a model that does not exist and a missing key are all refused before
// any generation.

func liveFailureWS(t *testing.T, provider, model string, order ...string) func() *liveFailure {
	t.Helper()
	if _, err := exec.LookPath("omp"); err != nil {
		t.Skip("needs the omp binary on PATH")
	}
	cascade := ""
	if len(order) > 0 {
		cascade = "[cascade]\norder = [\"" + strings.Join(order, "\", \"") + "\"]\n"
	}
	cfg := liveWS(t, merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
# A clean profile: no vault login may stand in for the credential under test.
profile = "aeon-livetest-failures"
provider = "` + provider + `"
` + cascade + `[skills.greet]
enabled = true
write_scope = "own-memory"
model = "` + model + `"
`},
		skillFiles("greet", "Reply with a single short greeting sentence.", ""),
	))
	now := time.Now().UTC()
	deps := withUsage(liveDeps(now), 0)
	return func() *liveFailure {
		rec, err := Run(context.Background(), cfg, Options{Skill: "greet", NoScore: true, NoGit: true, NoNotify: true}, deps)
		if err != nil && rec == nil {
			t.Fatalf("run errored at the pipeline level: %v", err)
		}
		costf(t, rec)
		e, paused := providerpause.Check(cfg.WorkspaceDir, provider, now)
		return &liveFailure{class: firstReason(rec.AttemptLog), remedy: rec.Remedy, errText: rec.Error, pause: e.Reason, paused: paused}
	}
}

type liveFailure struct {
	class, remedy, errText, pause string
	paused                        bool
}

func firstReason(log []ledger.Attempt) string {
	if len(log) == 0 {
		return ""
	}
	return log[0].Reason
}

// TestLive_A22_BogusKeyIsAuthInvalid: OpenRouter refuses a well-formed but
// bogus key with a 401, which must read as auth_invalid, pause openrouter and
// tell the operator to rotate OPENROUTER_API_KEY.
func TestLive_A22_BogusKeyIsAuthInvalid(t *testing.T) {
	if strings.TrimSpace(os.Getenv("OPENROUTER_API_KEY")) == "" {
		t.Skip("A22 needs OPENROUTER_API_KEY (the live CI maps it from the optional secret of that name); it swaps in a bogus key")
	}
	t.Setenv("OPENROUTER_API_KEY", "sk-or-v1-"+strings.Repeat("0", 64))
	run := liveFailureWS(t, "openrouter", "openrouter/openai/gpt-4o-mini")
	got := run()
	if got.class != omp.ClassAuthInvalid {
		t.Fatalf("class = %q, want auth_invalid (error %q)", got.class, got.errText)
	}
	if !got.paused || got.pause != omp.ClassAuthInvalid {
		t.Errorf("openrouter pause = %q (paused=%v), want auth_invalid", got.pause, got.paused)
	}
	if !strings.Contains(got.remedy, "OPENROUTER_API_KEY") {
		t.Errorf("remedy = %q, want it to name OPENROUTER_API_KEY", got.remedy)
	}
	t.Logf("[A22] bogus key: %s -> %s", got.class, got.remedy)
}

// TestLive_A23_UnknownModelIsModelNotFound: a model id the provider does not
// serve must read as model_not_found, pause nothing, and ask for a repin.
func TestLive_A23_UnknownModelIsModelNotFound(t *testing.T) {
	if strings.TrimSpace(os.Getenv("OPENROUTER_API_KEY")) == "" {
		t.Skip("A23 needs OPENROUTER_API_KEY to reach a provider that answers for the model")
	}
	run := liveFailureWS(t, "openrouter", "openrouter/aeon/does-not-exist-a23")
	got := run()
	if got.class != omp.ClassModelNotFound {
		t.Fatalf("class = %q, want model_not_found (error %q)", got.class, got.errText)
	}
	if got.paused {
		t.Errorf("a missing model paused the provider (%s)", got.pause)
	}
	if !strings.Contains(got.remedy, "repin [models]") {
		t.Errorf("remedy = %q, want a repin", got.remedy)
	}
	t.Logf("[A23] unknown model: %s -> %s", got.class, got.remedy)
}

// TestLive_A24_MissingKeyIsAuthMissing: a cascade provider with no key at all
// must read as auth_missing, not pause it (a pause is for a provider that
// failed, not one never set up), and say to set the key or drop it from
// [cascade].order.
func TestLive_A24_MissingKeyIsAuthMissing(t *testing.T) {
	if strings.TrimSpace(os.Getenv("OPENROUTER_API_KEY")) == "" {
		t.Skip("A24 needs OPENROUTER_API_KEY (the live CI maps it from the optional secret of that name), to prove one missing key is told apart from a configured one")
	}
	t.Setenv("MISTRAL_API_KEY", "")
	run := liveFailureWS(t, "mistral", "mistral/mistral-small-latest", "mistral")
	got := run()
	if got.class != omp.ClassAuthMissing {
		t.Fatalf("class = %q, want auth_missing (error %q)", got.class, got.errText)
	}
	if got.paused {
		t.Errorf("mistral paused (%q) with no key at all", got.pause)
	}
	if !strings.Contains(got.remedy, "MISTRAL_API_KEY") || !strings.Contains(got.remedy, "remove mistral from [cascade].order") {
		t.Errorf("remedy = %q", got.remedy)
	}
	t.Logf("[A24] missing key: %s -> %s", got.class, got.remedy)
}
