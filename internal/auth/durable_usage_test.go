package auth

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
)

func TestDurableClaudeQuota(t *testing.T) {
	for _, c := range []struct {
		name    string
		status  int
		body    string
		known   bool
		percent float64
	}{
		{"weekly peak", 200, `{"five_hour":{"utilization":30},"seven_day":{"utilization":95}}`, true, 95},
		{"unused", 200, `{"five_hour":{"utilization":0}}`, true, 0},
		{"missing", 200, `{}`, false, 0},
		{"invalid", 200, `not json`, false, 0},
		{"rate limited", 429, `{}`, false, 0},
		{"unauthorized", 403, `{}`, false, 0},
		{"expired window", 200, `{"five_hour":{"utilization":99,"resets_at":"2000-01-01T00:00:00Z"}}`, false, 0},
		{"invalid counter", 200, `{"five_hour":{"utilization":-5}}`, false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer test-bearer" || r.Header.Get("anthropic-beta") != "oauth-2025-04-20" {
					t.Error("quota request missing OAuth headers")
				}
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			}))
			defer s.Close()
			u, _ := fetchClaudeUsage(s.Client(), s.URL, "test-bearer")
			if u.Known != c.known || u.Percent != c.percent {
				t.Fatalf("quota=%+v want known=%v percent=%v", u, c.known, c.percent)
			}
		})
	}
}

func TestClaudeSetupTokenHeaderQuota(t *testing.T) {
	future := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	for _, c := range []struct {
		name    string
		status  int
		headers map[string]string
		known   bool
		percent float64
	}{
		{"weekly peak", 200, map[string]string{"5h-utilization": "0", "7d-utilization": "0.99", "7d-reset": future}, true, 99},
		{"exact threshold", 200, map[string]string{"7d-utilization": "0.95"}, true, 95},
		{"unused", 200, map[string]string{"5h-utilization": "0"}, true, 0},
		{"five hour peak", 200, map[string]string{"5h-utilization": "0.97", "7d-utilization": "0.3"}, true, 97},
		{"quota rejection", 429, map[string]string{"7d-utilization": "1", "status": "rejected"}, true, 100},
		{"rejected missing binding window", 429, map[string]string{"5h-utilization": "0.2", "status": "rejected"}, false, 0},
		{"rejected window", 200, map[string]string{"7d-utilization": "0.2", "7d-status": "rejected"}, false, 0},
		{"overage disabled", 200, map[string]string{"7d-utilization": "0.3", "overage-status": "rejected"}, true, 30},
		{"above full", 200, map[string]string{"7d-utilization": "1.2"}, true, 100},
		{"overflow", 200, map[string]string{"7d-utilization": "1e308"}, true, 100},
		{"missing", 200, nil, false, 0},
		{"generic rate limit", 429, nil, false, 0},
		{"invalid", 200, map[string]string{"7d-utilization": "bad"}, false, 0},
		{"negative", 200, map[string]string{"7d-utilization": "-0.1"}, false, 0},
		{"nan", 200, map[string]string{"7d-utilization": "NaN"}, false, 0},
		{"infinity", 200, map[string]string{"7d-utilization": "+Inf"}, false, 0},
		{"expired", 200, map[string]string{"7d-utilization": "0.99", "7d-reset": "1"}, false, 0},
		{"invalid reset", 200, map[string]string{"7d-utilization": "0.99", "7d-reset": "bad"}, false, 0},
		{"bad request", 400, map[string]string{"7d-utilization": "0.3"}, false, 0},
		{"unauthorized", 401, map[string]string{"7d-utilization": "0.3"}, false, 0},
		{"forbidden", 403, map[string]string{"7d-utilization": "0.3"}, false, 0},
		{"server failure", 500, map[string]string{"7d-utilization": "0.3"}, false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer test-bearer" || r.Header.Get("anthropic-version") != "2023-06-01" || r.Header.Get("anthropic-beta") != "claude-code-20250219,oauth-2025-04-20" || r.Header.Get("x-app") != "cli" {
					t.Error("quota probe missing subscription transport")
				}
				var body struct {
					Model     string           `json:"model"`
					MaxTokens *int             `json:"max_tokens"`
					System    string           `json:"system"`
					Messages  []map[string]any `json:"messages"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "claude-sonnet-5-5" || body.MaxTokens == nil || *body.MaxTokens != 0 || len(body.Messages) != 1 || body.System == "" {
					t.Errorf("invalid zero-output probe: %+v, %v", body, err)
				}
				for k, v := range c.headers {
					w.Header().Set("anthropic-ratelimit-unified-"+k, v)
				}
				w.WriteHeader(c.status)
				_, _ = io.WriteString(w, `{}`)
			}))
			defer s.Close()
			u, _ := fetchClaudeHeaderUsage(s.Client(), s.URL, "test-bearer", "claude-sonnet-5-5")
			if u.Known != c.known || u.Percent != c.percent {
				t.Fatalf("quota=%+v want known=%v percent=%v", u, c.known, c.percent)
			}
			if u.Known && u.ByProvider["anthropic"] != c.percent {
				t.Fatalf("provider quota=%+v", u)
			}
		})
	}
}

type quotaTransport func(*http.Request) (*http.Response, error)

func (f quotaTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDurableClaudeProbeRequiresOptIn(t *testing.T) {
	previous := http.DefaultTransport
	defer func() { http.DefaultTransport = previous }()
	t.Setenv("ANTHROPIC_OAUTH_TOKEN", "sk-ant-oat-test")
	for _, c := range []struct {
		enabled bool
		pin     string
	}{
		{false, "anthropic/claude-sonnet-5-5"},
		{true, "anthropic/claude-sonnet-5-5"},
		{true, "anthropic/claude-sonnet-5-5:high"},
		{true, "anthropic/claude-sonnet-5-5:auto"},
		{true, "openai-codex/gpt-6-luna"},
	} {
		enabled := c.enabled
		cfg := &config.File{}
		cfg.Models.Standard = c.pin
		if enabled {
			cfg.Cascade.UsageThresholdPercent = 95
		}
		calls := 0
		http.DefaultTransport = quotaTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			h := make(http.Header)
			body := `{"seven_day":{"utilization":99}}`
			wantMethod, wantPath := http.MethodGet, "/api/oauth/usage"
			if enabled {
				wantMethod, wantPath = http.MethodPost, "/v1/messages"
				h.Set("anthropic-ratelimit-unified-7d-utilization", "0.99")
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload["model"] != "claude-sonnet-5-5" {
					t.Errorf("configured model not used: %+v, %v", payload, err)
				}
			}
			if r.Method != wantMethod || r.URL.Host != "api.anthropic.com" || r.URL.Path != wantPath || r.Header.Get("Authorization") != "Bearer sk-ant-oat-test" {
				t.Errorf("unexpected quota request: %s %s", r.Method, r.URL)
			}
			return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		snap := UsageSnap{Known: true, Provider: "openai-codex", Percent: 49, ByProvider: map[string]float64{"openai-codex": 49}}
		fillDurableUsage(cfg, &snap)
		if calls != 1 || !snap.For("anthropic").Known || snap.For("anthropic").Percent != 99 || snap.For("openai-codex").Percent != 49 {
			t.Fatalf("enabled=%v calls=%d snap=%+v", enabled, calls, snap)
		}
	}
}

// TestLegacyGateFallsBackToHeaderProbe: a setup-token cannot read the OAuth
// profile endpoint, so without usage routing the legacy gate saw "unknown"
// and an allow_unknown_usage instance spent the shared plan into a 429. The
// zero-output probe now fills that gap.
func TestLegacyGateFallsBackToHeaderProbe(t *testing.T) {
	previous := http.DefaultTransport
	defer func() { http.DefaultTransport = previous }()
	t.Setenv("ANTHROPIC_OAUTH_TOKEN", "sk-ant-oat-test")
	var paths []string
	http.DefaultTransport = quotaTransport(func(r *http.Request) (*http.Response, error) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		h := make(http.Header)
		status := http.StatusForbidden
		if r.URL.Path == "/v1/messages" {
			status = http.StatusOK
			h.Set("anthropic-ratelimit-unified-7d-utilization", "0.97")
		}
		return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})
	var snap UsageSnap
	fillDurableUsage(&config.File{}, &snap)
	if strings.Join(paths, ",") != "GET /api/oauth/usage,POST /v1/messages" {
		t.Fatalf("requests = %v", paths)
	}
	if got := snap.For("anthropic"); !got.Known || got.Percent != 97 {
		t.Fatalf("snap = %+v, want anthropic 97%% known", snap)
	}
}
