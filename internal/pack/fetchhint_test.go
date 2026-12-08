package pack

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A remote pack fetch that fails for want of a login says so and how to fix it,
// and points at installing from a local copy.
func TestFetchEngineNamesTheAuthCause(t *testing.T) {
	old := FetchEngine
	t.Cleanup(func() { FetchEngine = old })
	es := EngineSource{Repo: "o/aeon", Ref: "v1.0.0", Dir: "examples/research"}

	FetchEngine = func(_ context.Context, _, _ string) (string, string, error) {
		return "", "", errors.New("git fetch: exit status 128: fatal: could not read Username for 'https://github.com': terminal prompts disabled")
	}
	_, _, _, err := fetchEngine(es)
	for _, w := range []string{"fetching it from o/aeon@v1.0.0 failed", "private or needs a login: run gh auth login", "aeon pack install <path to a copy of examples/research>"} {
		if err == nil || !strings.Contains(err.Error(), w) {
			t.Fatalf("error %v, want %q", err, w)
		}
	}

	FetchEngine = func(_ context.Context, _, _ string) (string, string, error) {
		return "", "", errors.New("git fetch: timeout")
	}
	if _, _, _, err := fetchEngine(es); err == nil || strings.Contains(err.Error(), "gh auth login") {
		t.Fatalf("a non-auth failure blames the login: %v", err)
	}
}
