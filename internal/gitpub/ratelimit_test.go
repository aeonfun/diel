package gitpub

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A REST answer that hit the rate limit is one line with the reset time,
// not GitHub's multi-line JSON; any other 403 is left as it is.
func TestRateLimitNote(t *testing.T) {
	h := http.Header{}
	h.Set("X-RateLimit-Remaining", "0")
	reset := time.Date(2026, 12, 9, 14, 38, 0, 0, time.UTC)
	h.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
	body := []byte("{\n\t\"message\": \"API rate limit exceeded for user ID 1.\",\n\t\"status\": \"403\"\n}")
	got := RateLimitNote(http.StatusForbidden, h, body)
	if !strings.HasPrefix(got, "GitHub API rate limit reached, resets at "+reset.Local().Format("15:04")) || strings.Contains(got, "\n") || strings.Contains(got, "message") {
		t.Fatalf("note %q", got)
	}
	err := httpError(&http.Response{StatusCode: 403, Header: h}, body)
	if strings.Contains(err.Error(), "\n") || !strings.Contains(err.Error(), "rate limit reached") {
		t.Fatalf("error %q", err)
	}
	if got := RateLimitNote(http.StatusForbidden, http.Header{}, []byte(`{"message":"Resource not accessible by integration"}`)); got != "" {
		t.Fatalf("a plain 403 read as a rate limit: %q", got)
	}
	if got := RateLimitNote(http.StatusTooManyRequests, http.Header{"Retry-After": {"30"}}, []byte("secondary rate limit")); !strings.Contains(got, "retry in 30s") {
		t.Fatalf("429: %q", got)
	}
}
