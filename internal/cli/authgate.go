package cli

import (
	"fmt"
	"io"
	"os"

	"github.com/aeonfun/diel/internal/auth"
	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/omp"
	"github.com/aeonfun/diel/internal/remedy"
)

// gateSkip is the exit code of `diel auth gate` when no provider credential
// reached the runner: the workflow's Run skill step skips the tick on it.
const gateSkip = 3

// codexSeededEnv is set by the workflow's Restore Codex subscription step
// once it seeded the vault from DIEL_OAUTH_OPENAI_CODEX.
const codexSeededEnv = "DIEL_CODEX_SEEDED"

// runnerCannotSignIn reports whether provider p signs in only through the
// omp vault: no env key or durable token omp reads, and no vault seed the
// workflow restores (Kimi Code, GitHub Copilot, Gemini CLI).
func runnerCannotSignIn(p string) bool {
	return auth.KnownProvider(p) && len(omp.ProviderEnvKeys(p)) == 0 && auth.DurableTokenEnv(p) == "" && !seededLogins(p)
}

func seededLogins(p string) bool { return p == "openai-codex" }

// providerKeySet reports whether any env key omp reads a provider credential
// from (omp.HasProviderKey, through getenv) is set.
func providerKeySet(getenv func(string) string) bool {
	for _, id := range omp.ProviderIDs() {
		for _, k := range omp.ProviderEnvKeys(id) {
			if getenv(k) != "" {
				return true
			}
		}
	}
	for _, id := range omp.SelectorProviderIDs() {
		for _, k := range omp.SelectorEnvKeys(id) {
			if getenv(k) != "" {
				return true
			}
		}
	}
	return false
}

// authGate is the Actions Run skill step's gate. It returns 0 when a
// credential omp reads is in the environment (or the Codex vault was seeded),
// 1 with the fix when [omp] provider is one a runner cannot sign in to, and
// gateSkip when nothing is set yet.
func authGate(cfg *config.File, getenv func(string) string, stdout, stderr io.Writer) int {
	if providerKeySet(getenv) || getenv(codexSeededEnv) != "" {
		return 0
	}
	p := auth.CanonicalProvider(cfg.OMP.Provider)
	env := remedy.Current()
	env.Getenv = getenv
	if p != "" && p != "auto" && runnerCannotSignIn(p) {
		fmt.Fprintf(stderr, "[omp] provider = %q cannot run on GitHub Actions: %s\n", p, remedy.NoCredentialsFor(p, env))
		return 1
	}
	fmt.Fprintf(stdout, "no provider credential in secrets (%s); skipping run\n", remedy.NoCredentialsFor(p, env))
	return gateSkip
}

func cmdAuthGate(cfg *config.File) int {
	return authGate(cfg, os.Getenv, os.Stdout, os.Stderr)
}
