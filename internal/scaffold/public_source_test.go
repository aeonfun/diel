package scaffold

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWorkflowPublicEngineSource pins UX-05 for the workflow: an unreadable
// source must not tell an operator that the only fix is a source token, and
// the dispatch job must clone with github.token when no source token is set
// (a public engine repo needs none). An empty token in the auth header makes
// GitHub refuse even a public clone ("Invalid username or token").
func TestWorkflowPublicEngineSource(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("templates", "workflows-diel.yml"))
	if err != nil {
		t.Fatal(err)
	}
	wf := string(raw)
	if strings.Contains(wf, "Fix: diel secrets push DIEL_SOURCE_TOKEN\"") {
		t.Error("an unreadable-source error still names the source token as the only fix")
	}
	if strings.Contains(wf, "# A private source repo needs a token") {
		t.Error("the engine fetch step still reads as if the engine repo were private")
	}
	// Whether the engine repo is private lives in one marked place, the
	// DIEL_SOURCE_HINT env every unreadable-source error prints; no message
	// blames a private fork any more.
	if strings.Count(wf, "DIEL_SOURCE_HINT: ") != 1 || strings.Count(wf, "${DIEL_SOURCE_HINT:-}") != 3 || strings.Contains(wf, "private fork") {
		t.Error("the engine visibility note is not in exactly one place, or a message still blames a private fork")
	}
	for _, v := range []string{`go-version: "1.24"`, "go1.24"} {
		if strings.Contains(wf, v) {
			t.Errorf("the workflow still pins %s instead of the go.mod version", v)
		}
	}
	i := stepIndex(wf, "Fetch dispatch engine source")
	if i < 0 {
		t.Fatal("no Fetch dispatch engine source step")
	}
	body := wf[i:]
	if j := strings.Index(body[1:], "\n      - "); j >= 0 {
		body = body[:j+1]
	}
	if !strings.Contains(body, "GH_TOKEN: ${{ github.token }}") || !strings.Contains(body, `"${DIEL_SOURCE_TOKEN:-$GH_TOKEN}"`) {
		t.Errorf("dispatch fetch must fall back to github.token, not send an empty token:\n%s", body)
	}
}
