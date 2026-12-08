package auth

import (
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
)

// TestResolveRunModelProviderQualified pins the finding-11 belt-and-braces path:
// a provider-qualified model id (one containing "/") is returned to omp verbatim
// and bypasses PickSelector entirely, so it is NEVER remapped to omp's catalog
// default. This branch early-returns before any `omp models` call, so it needs no
// omp binary.
func TestResolveRunModelProviderQualified(t *testing.T) {
	cfg := &config.File{}
	cfg.OMP.Provider = "claude" // an alias; must canonicalize to anthropic
	cfg.Models.Standard = "anthropic/claude-sonnet-5"

	provider, selector, err := ResolveRunModel(cfg, "standard")
	if err != nil {
		t.Fatal(err)
	}
	if provider != "anthropic" {
		t.Errorf("provider = %q, want anthropic (canonicalized from the alias)", provider)
	}
	if selector != "anthropic/claude-sonnet-5" {
		t.Errorf("selector = %q, want the qualified id verbatim (no PickSelector remap)", selector)
	}
}

func TestPreferredProvider(t *testing.T) {
	t.Run("prefers the ranked provider over a lower-ranked one", func(t *testing.T) {
		got := preferredProvider([]Subscription{
			{Provider: "xai-oauth"},
			{Provider: "anthropic"},
			{Provider: "openai-codex"},
		})
		if got != "anthropic" {
			t.Fatalf("preferredProvider = %q, want anthropic (highest in the order)", got)
		}
	})

	t.Run("falls back to the first sub when none are ranked", func(t *testing.T) {
		got := preferredProvider([]Subscription{
			{Provider: "someunknownvendor"},
			{Provider: "another"},
		})
		if got != "someunknownvendor" {
			t.Fatalf("preferredProvider = %q, want the first sub as fallback", got)
		}
	})
}

// TestSQLQuoting pins the escaping used to move a credential row into the vault
// (SeedCredential builds an INSERT from these). A single quote in a value must be
// doubled, not left to break out of the string literal.
func TestSQLQuoting(t *testing.T) {
	cases := map[string]string{
		"anthropic":         "'anthropic'",
		"o'brien":           "'o''brien'",
		"'; DROP TABLE x--": "'''; DROP TABLE x--'",
		"":                  "''",
	}
	for in, want := range cases {
		if got := sqlQuote(in); got != want {
			t.Errorf("sqlQuote(%q) = %q, want %q", in, got, want)
		}
	}

	if got := sqlNullable(nil); got != "NULL" {
		t.Errorf("sqlNullable(nil) = %q, want NULL", got)
	}
	v := "x'y"
	if got := sqlNullable(&v); got != "'x''y'" {
		t.Errorf("sqlNullable(&%q) = %q, want 'x''y'", v, got)
	}
}
