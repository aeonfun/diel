package scaffold

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWorkflowPublicEngineSource pins UX-05 for the workflow: the engine repo
// is public, so an unreadable source must not tell an operator that the only
// fix is a source token, and the dispatch job must clone with github.token
// when no source token is set. An empty token in the auth header makes
// GitHub refuse even a public clone ("Invalid username or token").
func TestWorkflowPublicEngineSource(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("templates", "workflows-aeon.yml"))
	if err != nil {
		t.Fatal(err)
	}
	wf := string(raw)
	if strings.Contains(wf, "Fix: aeon secrets push AEON_SOURCE_TOKEN\"") {
		t.Error("an unreadable-source error still names the source token as the only fix")
	}
	if strings.Contains(wf, "# A private source repo needs a token") {
		t.Error("the engine fetch step still reads as if the engine repo were private")
	}
	i := stepIndex(wf, "Build dispatch engine")
	if i < 0 {
		t.Fatal("no Build dispatch engine step")
	}
	body := wf[i:]
	if j := strings.Index(body[1:], "\n      - "); j >= 0 {
		body = body[:j+1]
	}
	if !strings.Contains(body, "GH_TOKEN: ${{ github.token }}") || !strings.Contains(body, `"${AEON_SOURCE_TOKEN:-$GH_TOKEN}"`) {
		t.Errorf("dispatch build must fall back to github.token, not send an empty token:\n%s", body)
	}
}
