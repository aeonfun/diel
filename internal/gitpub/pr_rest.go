package gitpub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// githubAPIBase returns a non-default GitHub REST API root to open pull requests
// through instead of the gh CLI, or "" to keep using gh. It reads GITHUB_API_URL,
// the standard GitHub Enterprise override, but treats the public github.com value
// as "no override": a github.com Actions run always has GITHUB_API_URL set to
// https://api.github.com, and there gh (with its GraphQL PR-create path) is the
// intended tool. A GHE host or a local emulate base activates the REST path -
// which is the only way to open a PR against a host that serves no GraphQL.
func githubAPIBase() string {
	u := strings.TrimRight(strings.TrimSpace(os.Getenv("GITHUB_API_URL")), "/")
	switch u {
	case "", "https://api.github.com", "http://api.github.com":
		return ""
	}
	return u
}

// githubToken returns the first GitHub token in the environment, in the precedence
// doctor documents. Empty means the REST path cannot authenticate.
func githubToken() string {
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_GLOBAL"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

// repoSlug parses "owner/repo" from a dir's origin remote for any host (github.com,
// a GHE host, or a local emulate base) by taking the last two path segments. It is
// the host-agnostic counterpart to OriginRepo, which only special-cases github.com
// and would return a wrong slug for an enterprise or emulate remote.
func repoSlug(dir string) string {
	u, err := out(dir, "remote", "get-url", "origin")
	if err != nil {
		return ""
	}
	return slugFromRemote(u)
}

// slugFromRemote extracts "owner/repo" from a remote URL of any shape - https,
// scp-like git@host:owner/repo, or a bare host/owner/repo - by dropping the scheme
// and user, normalizing the scp colon to a slash, and taking the last two path
// segments. Returns "" when it cannot find two segments.
func slugFromRemote(u string) string {
	s := strings.TrimSuffix(strings.TrimSpace(u), ".git")
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	s = strings.TrimPrefix(s, "git@")
	s = strings.ReplaceAll(s, ":", "/") // host:owner/repo -> host/owner/repo
	var parts []string
	for _, p := range strings.Split(s, "/") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) < 2 {
		return ""
	}
	return parts[len(parts)-2] + "/" + parts[len(parts)-1]
}

func githubHTTP() *http.Client { return &http.Client{Timeout: 20 * time.Second} }

// createPRViaREST opens a pull request through the GitHub REST API at base, the
// GitHub-Enterprise/emulate-friendly alternative to `gh pr create` (which uses
// GraphQL and so cannot target a REST-only host). The head branch has already
// been pushed by Propose; base resolves to the repo's default branch. Returns the
// created PR's html_url.
func createPRViaREST(dir, base string, p Proposal) (string, error) {
	slug := repoSlug(dir)
	if slug == "" {
		return "", fmt.Errorf("create pr: cannot resolve owner/repo from origin remote")
	}
	token := githubToken()
	if token == "" {
		return "", fmt.Errorf("create pr: no GH_TOKEN/GITHUB_TOKEN/GH_GLOBAL in env for %s", base)
	}
	client := githubHTTP()
	baseBranch, err := defaultBranch(client, base, slug, token)
	if err != nil {
		return "", err
	}
	payload, _ := json.Marshal(map[string]any{
		"title": firstLine(p.Title),
		"head":  p.Branch,
		"base":  baseBranch,
		"body":  p.Body,
		"draft": p.Draft,
	})
	var resp struct {
		HTMLURL string `json:"html_url"`
		Message string `json:"message"`
	}
	if err := githubJSON(client, http.MethodPost, base+"/repos/"+slug+"/pulls", token, payload, &resp); err != nil {
		return "", fmt.Errorf("create pr: %w", err)
	}
	if resp.HTMLURL == "" {
		return "", fmt.Errorf("create pr: response had no html_url (%s)", resp.Message)
	}
	return resp.HTMLURL, nil
}

// defaultBranch resolves the repo's default branch (the PR base), falling back to
// "main" only when the API omits it.
func defaultBranch(client *http.Client, base, slug, token string) (string, error) {
	var repo struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := githubJSON(client, http.MethodGet, base+"/repos/"+slug, token, nil, &repo); err != nil {
		return "", fmt.Errorf("resolve default branch: %w", err)
	}
	if repo.DefaultBranch == "" {
		return "main", nil
	}
	return repo.DefaultBranch, nil
}

// githubJSON performs one GitHub REST call and decodes a JSON response into v
// (skip decoding with v == nil). A non-2xx status is an error carrying the body.
func githubJSON(client *http.Client, method, url, token string, body []byte, v any) error {
	return githubJSONCtx(context.Background(), client, method, url, token, body, v, 1<<20)
}

// githubJSONCtx is githubJSON under a caller's context, reading at most limit
// bytes of response body. A list endpoint (the workflow run list) answers with
// far more than a single object, so it needs a larger limit than the default.
func githubJSONCtx(ctx context.Context, client *http.Client, method, url, token string, body []byte, v any, limit int64) error {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, r)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, limit))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("http %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if v != nil {
		if err := json.Unmarshal(raw, v); err != nil {
			return err
		}
	}
	return nil
}
