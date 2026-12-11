package auth

import (
	"strings"
	"testing"
)

func hasKey(env []string, key string) bool {
	for _, e := range env {
		if strings.HasPrefix(e, key+"=") {
			return true
		}
	}
	return false
}

// TestDiscoveryEnvFiltersSecrets pins the env isolation for omp discovery calls
// (usage/models/auth-broker): provider keys and base vars pass, channel secrets
// and arbitrary variables are dropped. Previously these calls inherited the full
// parent environment.
func TestDiscoveryEnvFiltersSecrets(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-provider")
	t.Setenv("TELEGRAM_BOT_TOKEN", "tg-secret")
	t.Setenv("SLACK_WEBHOOK_URL", "https://hooks.example")
	t.Setenv("DIEL_TEST_JUNK", "leak-me")

	env := discoveryEnv()

	if !hasKey(env, "ANTHROPIC_API_KEY") {
		t.Error("provider key should pass through (needed to query usage)")
	}
	if !hasKey(env, "PATH") {
		t.Error("base PATH should pass through")
	}
	for _, k := range []string{"TELEGRAM_BOT_TOKEN", "SLACK_WEBHOOK_URL", "DIEL_TEST_JUNK"} {
		if hasKey(env, k) {
			t.Errorf("%s must not leak into discovery calls", k)
		}
	}
}
