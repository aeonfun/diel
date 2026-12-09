package omp

import (
	"errors"
	"testing"
)

// A missing key makes omp die with bun's crash dump; the run error keeps only
// the message, and stderr that is not a dump is left alone.
func TestStripCrashDump(t *testing.T) {
	dump := "500835 | ` + `Use /login, set an API key environment variable, or create ${zr()}\n500836 | \n500837 | ` + \"Then use /model to select a model.\");\n500838 |       }\n500840 |         throw new Error(`No API key found for ${this.model.provider}.\n                       ^\nerror: No API key found for openrouter.\n\nUse /login, set an API key environment variable, or create /var/folders/x/T/aeon-omp-home/aeon/.omp/profiles/aeon/agent/agent.db\n      at #nn (/$bunfs/root/omp-darwin-arm64:500840:15)\n      at async #tr (/$bunfs/root/omp-darwin-arm64:500598:25)"
	if got := StripCrashDump(dump); got != "No API key found for openrouter." {
		t.Fatalf("got %q", got)
	}
	cause, _ := runErrorMessage(dump, nil, nil)
	if cause != "No API key found for openrouter." {
		t.Fatalf("cause %q", cause)
	}
	if got := Classify(errors.New("omp exit 1: " + cause)); got != "auth_missing" {
		t.Fatalf("class %q", got)
	}
	for _, s := range []string{
		"429 rate limit at the provider",
		"warning: mcp not ready\n401 invalid x-api-key",
		// A numbered listing next to an error line, but no bun stack: kept whole.
		"lint report\n  12 | const x = 1\nerror: unused variable x\nsee docs/lint.md for the rule",
	} {
		if got := StripCrashDump(s); got != s {
			t.Fatalf("changed plain stderr %q -> %q", s, got)
		}
	}
}
