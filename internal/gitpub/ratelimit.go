package gitpub

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// RateLimitNote is a one-line message for a GitHub REST answer that hit the
// rate limit (a 403 or 429 with no requests left, or GitHub's "rate limit
// exceeded" body), with when it resets when GitHub says; "" for any other
// answer. GitHub's multi-line JSON body says nothing more, so it is dropped.
func RateLimitNote(status int, h http.Header, body []byte) string {
	if status != http.StatusForbidden && status != http.StatusTooManyRequests {
		return ""
	}
	if h.Get("X-RateLimit-Remaining") != "0" && !strings.Contains(strings.ToLower(string(body)), "rate limit") {
		return ""
	}
	msg := "GitHub API rate limit reached"
	if reset, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil && reset > 0 {
		msg += ", resets at " + time.Unix(reset, 0).Local().Format("15:04 MST")
	} else if secs, err := strconv.Atoi(h.Get("Retry-After")); err == nil && secs > 0 {
		msg += fmt.Sprintf(", retry in %ds", secs)
	}
	return msg + " (`gh api rate_limit` shows it): try again after that"
}

// httpError is the error for a non-2xx GitHub answer: the rate-limit line
// when that is what it is, else the status and body.
func httpError(resp *http.Response, raw []byte) error {
	if note := RateLimitNote(resp.StatusCode, resp.Header, raw); note != "" {
		return fmt.Errorf("http %d: %s", resp.StatusCode, note)
	}
	return fmt.Errorf("http %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
}

// ActionsEnabled reads whether GitHub Actions is enabled on owner/repo
// (Settings > Actions > General). With it off, a workflow's run list answers
// 404 and nothing runs.
func (t TokenRuns) ActionsEnabled(ctx context.Context, repo string) (bool, error) {
	return actionsEnabled(ctx, t.Token, repo)
}

// ActionsEnabled is TokenRuns.ActionsEnabled with the env token.
func (Git) ActionsEnabled(ctx context.Context, repo string) (bool, error) {
	return actionsEnabled(ctx, githubToken(), repo)
}

func actionsEnabled(ctx context.Context, token, repo string) (bool, error) {
	if strings.Count(repo, "/") != 1 || token == "" {
		return false, fmt.Errorf("actions permissions: no repo or token")
	}
	base := githubAPIBase()
	if base == "" {
		base = "https://api.github.com"
	}
	var resp struct {
		Enabled *bool `json:"enabled"`
	}
	if err := githubJSONCtx(ctx, githubHTTP(), http.MethodGet, base+"/repos/"+repo+"/actions/permissions", token, nil, &resp, 1<<16); err != nil {
		return false, fmt.Errorf("actions permissions: %w", err)
	}
	if resp.Enabled == nil {
		return false, fmt.Errorf("actions permissions: no enabled field")
	}
	return *resp.Enabled, nil
}
