package secrets

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/diel/internal/auth"
	"github.com/aeonfun/diel/internal/omp"
	"github.com/aeonfun/diel/internal/skill"
)

// readmeProviders are the providers README.md names. Each either has a key
// the template's Run skill step maps, or signs in only through the omp vault,
// which `diel auth gate` fails loudly on (docs/actions.md, Providers on
// Actions).
var readmeProviders = []string{"anthropic", "openai-codex", "cursor", "kimi-code", "zai", "xai-oauth", "openrouter", "bankr", "github-copilot", "moonshot", "deepseek"}

var vaultOnly = []string{"kimi-code", "github-copilot"}

func TestTemplateMapsEveryReadmeProvider(t *testing.T) {
	w := ParseWorkflow(templateWorkflow(t))
	run := w.Steps[RunStep]
	for _, p := range readmeProviders {
		keys := omp.ProviderEnvKeys(p)
		if d := auth.DurableTokenEnv(p); d != "" {
			keys = append(keys, d)
		}
		if len(keys) == 0 {
			if !slices.Contains(vaultOnly, p) {
				t.Errorf("%s has no env key; list it in vaultOnly and docs/actions.md", p)
			}
			continue
		}
		if !slices.ContainsFunc(keys, func(k string) bool { _, ok := run[k]; return ok }) {
			t.Errorf("Run skill step maps none of %s's keys %v", p, keys)
		}
	}
	// Every provider credential the step maps is one the pinned omp reads.
	read := map[string]bool{}
	for _, id := range append(omp.ProviderIDs(), omp.SelectorProviderIDs()...) {
		for _, k := range append(omp.ProviderEnvKeys(id), omp.SelectorEnvKeys(id)...) {
			read[k] = true
		}
	}
	for env := range run {
		if (strings.HasSuffix(env, "_API_KEY") || strings.HasSuffix(env, "_OAUTH_TOKEN") || strings.HasSuffix(env, "_ACCESS_TOKEN")) &&
			!strings.HasPrefix(env, "DIEL_") && !read[env] {
			t.Errorf("Run skill step maps %s, which the pinned omp does not read", env)
		}
	}
}

// A [cascade] or [omp] provider whose API key the template does not map gets
// it in the managed block, so `diel secrets workflow` (and the sync `diel
// update` runs) deliver it; a key the template maps, or a durable token read
// from another secret name, stays out.
func TestBlockNamesMapsProviderKeyLogins(t *testing.T) {
	cfg := testCfg(t, "[omp]\nprovider = \"mistral\"\n[cascade]\norder = [\"deepseek\", \"fireworks\", \"anthropic\"]\n")
	items := RequiredFor(cfg, []*skill.Skill{sk("digest", "actions", nil)}, "o/n", time.Now().UTC())
	raw := templateWorkflow(t)
	names := BlockNames(items, ParseWorkflow(raw))
	if !slices.Equal(names, []string{"FIREWORKS_API_KEY", "MISTRAL_API_KEY"}) {
		t.Fatalf("BlockNames = %v, want the unmapped provider keys only", names)
	}
	next, _, err := SyncWorkflow(raw, names)
	if err != nil {
		t.Fatal(err)
	}
	w := ParseWorkflow(next)
	for _, it := range items {
		if it.Kind == KindLogin && !w.Delivers(it) {
			t.Errorf("login %s (%s) is not delivered", it.Name, it.Note)
		}
	}
	if RunJobSecretsProblem(next) != "" {
		t.Fatalf("run job names a forbidden secret: %s", RunJobSecretsProblem(next))
	}
}

// Every step that sends through the engine's Telegram channel gets the
// optional forum topic beside the chat id.
func TestTemplateMapsTelegramTopic(t *testing.T) {
	w := ParseWorkflow(templateWorkflow(t))
	for _, step := range []string{RunStep, "prs/Open and settle pull requests", DispatchJob + "/" + DispatchStep} {
		refs, ok := w.Steps[step]["TELEGRAM_MESSAGE_THREAD_ID"]
		if !ok || !slices.Equal(refs, []string{"TELEGRAM_MESSAGE_THREAD_ID"}) {
			t.Errorf("%s does not map TELEGRAM_MESSAGE_THREAD_ID (%v)", step, refs)
		}
	}
	if !IsChannelKey("TELEGRAM_MESSAGE_THREAD_ID") {
		t.Fatal("TELEGRAM_MESSAGE_THREAD_ID is not a telegram channel key, so secrets push --channels leaves it out")
	}
}
