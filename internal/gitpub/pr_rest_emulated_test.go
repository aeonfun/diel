//go:build emulated

// Emulated integration test for the REST pull-request path. It drives the real
// createPRViaREST against emulate's GitHub service (github.com/vercel-labs/emulate)
// - a stateful local GitHub API - proving the request and response shape without a
// real repo, a token, or the network. It is the GitHub half of the emulate-backed
// suite: the Slack half lives in test/emulated.
//
// EMULATE_GITHUB_URL points at the running GitHub service; the test skips when it
// is unset. Run it via the emulated workflow, or locally:
//
//	npx emulate --service github --port 41000
//	EMULATE_GITHUB_URL=http://127.0.0.1:41000 go test -tags emulated ./internal/gitpub/
package gitpub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func emulateGitHubBase(t *testing.T) string {
	t.Helper()
	base := strings.TrimRight(os.Getenv("EMULATE_GITHUB_URL"), "/")
	if base == "" {
		t.Skip("EMULATE_GITHUB_URL unset; start emulate (npx emulate --service github) to run this test")
	}
	return base
}

func emulateGitHubToken() string {
	if t := os.Getenv("EMULATE_GITHUB_TOKEN"); t != "" {
		return t
	}
	return "test_token_admin" // emulate's default admin token
}

func ghDo(t *testing.T, method, url, token string, body any, out any) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		t.Fatalf("%s %s -> http %d: %s", method, url, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("decode %s: %v", url, err)
		}
	}
}

// TestEmulatedCreatePRViaREST seeds a repo in emulate, points a local git remote at
// it, and asserts createPRViaREST opens a PR whose html_url and title come back
// through emulate's REST API - the same path a GitHub Enterprise host would take.
func TestEmulatedCreatePRViaREST(t *testing.T) {
	base := emulateGitHubBase(t)
	token := emulateGitHubToken()

	// A unique repo per run so re-running against the same emulate process does
	// not collide on an existing name.
	name := fmt.Sprintf("diel-%d", time.Now().UnixNano())
	ghDo(t, http.MethodPost, base+"/user/repos", token, map[string]any{"name": name, "auto_init": true}, nil)

	var who struct {
		Login string `json:"login"`
	}
	ghDo(t, http.MethodGet, base+"/user", token, nil, &who)
	if who.Login == "" {
		t.Fatal("could not resolve authenticated user login from emulate")
	}
	slug := who.Login + "/" + name

	// A local git repo whose origin points at the emulate-hosted repo; repoSlug
	// reads that remote, the rest of the flow is REST.
	dir := t.TempDir()
	if err := run(dir, "init"); err != nil {
		t.Fatalf("git init: %v", err)
	}
	if err := run(dir, "remote", "add", "origin", base+"/"+slug+".git"); err != nil {
		t.Fatalf("git remote add: %v", err)
	}
	if got := repoSlug(dir); got != slug {
		t.Fatalf("repoSlug = %q, want %q", got, slug)
	}
	t.Setenv("GH_TOKEN", token)

	url, err := createPRViaREST(dir, base, Proposal{
		Title:  "emulated pr title\nsecond line ignored",
		Body:   "pull request body from the emulated suite",
		Branch: "feature-x",
	})
	if err != nil {
		t.Fatalf("createPRViaREST: %v", err)
	}
	if !strings.Contains(url, "/pull/") {
		t.Fatalf("html_url = %q, want a .../pull/N url", url)
	}

	// Read the PR back through emulate to prove it was actually created with our
	// title (firstLine of the proposal title).
	var pulls []struct {
		Title   string `json:"title"`
		HTMLURL string `json:"html_url"`
	}
	ghDo(t, http.MethodGet, base+"/repos/"+slug+"/pulls", token, nil, &pulls)
	found := false
	for _, p := range pulls {
		if p.Title == "emulated pr title" && p.HTMLURL == url {
			found = true
		}
	}
	if !found {
		t.Fatalf("created PR not found in emulate; url=%q pulls=%+v", url, pulls)
	}
}
