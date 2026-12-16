package omp

import (
	"testing"
	"time"
)

// TestHasProviderKey pins the auth gate's key check: any known provider key
// present -> true; all cleared -> false.
func TestHasProviderKey(t *testing.T) {
	// Clear every known provider key for a deterministic false baseline. t.Setenv
	// restores them after the test.
	for _, keys := range providerEnv {
		for _, k := range keys {
			t.Setenv(k, "")
		}
	}
	if HasProviderKey() {
		t.Fatal("no provider key set, want false")
	}
	t.Setenv("OPENROUTER_API_KEY", "sk-test")
	if !HasProviderKey() {
		t.Fatal("a set provider key should be detected")
	}
}

func TestFormatDuration(t *testing.T) {
	t.Parallel()
	cases := map[time.Duration]string{
		30 * time.Second: "30s",
		90 * time.Second: "90s", // not a whole minute -> seconds
		2 * time.Minute:  "2m",
		0:                "0s",
	}
	for d, want := range cases {
		if got := formatDuration(d); got != want {
			t.Errorf("formatDuration(%v) = %q, want %q", d, got, want)
		}
	}
}
