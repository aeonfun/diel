package auth

import (
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
)

func TestOAuthEnvKey(t *testing.T) {
	cases := map[string]string{
		"anthropic":    "AEON_OAUTH_ANTHROPIC",
		"claude-pro":   "AEON_OAUTH_ANTHROPIC", // canonicalized first
		"codex":        "AEON_OAUTH_OPENAI_CODEX",
		"openai-codex": "AEON_OAUTH_OPENAI_CODEX",
		"grok":         "AEON_OAUTH_XAI_OAUTH",
	}
	for in, want := range cases {
		if got := OAuthEnvKey(in); got != want {
			t.Errorf("OAuthEnvKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSeedCredentialRejectsBadInput(t *testing.T) {
	cfg := &config.File{}

	// Empty/auto provider is refused before any omp call.
	if err := SeedCredential(cfg, "", []byte(`{"a":1}`)); err == nil {
		t.Error("SeedCredential with empty provider should error")
	}

	// Non-JSON blob is refused before any omp call (so a corrupt secret fails
	// fast with a clear message instead of shelling out).
	err := SeedCredential(cfg, "anthropic", []byte("not-json"))
	if err == nil || !strings.Contains(err.Error(), "not a vault export") {
		t.Errorf("SeedCredential with non-JSON blob: got %v, want a 'not a vault export' error", err)
	}

	// A well-formed but empty vault export (no rows) is refused too.
	if err := SeedCredential(cfg, "anthropic", []byte("[]")); err == nil || !strings.Contains(err.Error(), "no rows") {
		t.Errorf("SeedCredential with empty array: got %v, want a 'no rows' error", err)
	}
}
