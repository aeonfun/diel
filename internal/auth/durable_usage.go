package auth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
)

// omp's pinned usage provider does not recognize a durable environment bearer
// as an OAuth account. Query that account only when omp has no quota for it.
func fillDurableUsage(cfg *config.File, snap *UsageSnap) {
	token := strings.TrimSpace(os.Getenv("ANTHROPIC_OAUTH_TOKEN"))
	if token == "" {
		token = strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY"))
	}
	if !strings.HasPrefix(token, "sk-ant-oat") || snap.For("anthropic").Known {
		return
	}
	client := &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	u := readDurableClaudeUsage(cfg, client, "https://api.anthropic.com", token)
	if !u.Known {
		return
	}
	if snap.ByProvider == nil {
		snap.ByProvider = map[string]float64{}
		if snap.Known && snap.Provider != "" {
			snap.ByProvider[snap.Provider] = snap.Percent
		}
	}
	snap.ByProvider["anthropic"] = u.Percent
	if !snap.Known || u.Percent > snap.Percent {
		snap.Known, snap.Percent, snap.Provider = true, u.Percent, "anthropic"
	}
}

// readDurableClaudeUsage reads a durable Anthropic bearer's allowance. Usage
// routing always uses the zero-output header probe. The legacy gate asks the
// OAuth profile endpoint first and falls back to the probe when it gives no
// reading: a setup-token cannot read profile usage, and an unknown reading
// with allow_unknown_usage let an instance spend the plan into a 429.
func readDurableClaudeUsage(cfg *config.File, client *http.Client, base, token string) UsageSnap {
	if cfg == nil || cfg.Cascade.UsageThresholdPercent <= 0 {
		if u, _ := fetchClaudeUsage(client, base+"/api/oauth/usage", token); u.Known {
			return u
		}
	}
	model := config.DefaultModel("anthropic", "standard")
	if cfg != nil {
		if pin := cfg.ResolveModel("standard"); strings.HasPrefix(pin, "anthropic/") {
			model = pin
		}
	}
	if i := strings.LastIndex(model, ":"); i > 0 && slices.Contains(config.ThinkingLevels, model[i+1:]) {
		model = model[:i]
	}
	u, _ := fetchClaudeHeaderUsage(client, base+"/v1/messages", token, strings.TrimPrefix(model, "anthropic/"))
	return u
}

func fetchClaudeUsage(client *http.Client, endpoint, token string) (UsageSnap, error) {
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return UsageSnap{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return UsageSnap{}, fmt.Errorf("anthropic quota request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return UsageSnap{}, fmt.Errorf("anthropic quota HTTP %d", resp.StatusCode)
	}
	var payload map[string]struct {
		Utilization *float64 `json:"utilization"`
		ResetsAt    string   `json:"resets_at"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&payload); err != nil {
		return UsageSnap{}, fmt.Errorf("invalid anthropic quota response")
	}
	u := UsageSnap{Provider: "anthropic"}
	for _, key := range []string{"five_hour", "seven_day", "seven_day_sonnet", "seven_day_opus"} {
		window := payload[key]
		if window.Utilization == nil || math.IsNaN(*window.Utilization) || math.IsInf(*window.Utilization, 0) || *window.Utilization < 0 {
			continue
		}
		if reset, err := time.Parse(time.RFC3339, window.ResetsAt); err == nil && !reset.After(time.Now()) {
			continue
		}
		if !u.Known || *window.Utilization > u.Percent {
			u.Known, u.Percent = true, *window.Utilization
		}
	}
	if u.Known {
		u.ByProvider = map[string]float64{"anthropic": u.Percent}
	}
	return u, nil
}

// Setup-tokens cannot read OAuth profile usage. A zero-output request exposes
// their own allowance in response headers and uses only a small input prompt.
func fetchClaudeHeaderUsage(client *http.Client, endpoint, token, model string) (UsageSnap, error) {
	body, err := json.Marshal(map[string]any{
		"model":      model,
		"max_tokens": 0,
		"system":     "You are Claude Code, Anthropic's official CLI for Claude.",
		"messages":   []map[string]string{{"role": "user", "content": "hi"}},
	})
	if err != nil {
		return UsageSnap{}, err
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return UsageSnap{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("anthropic-beta", "claude-code-20250219,oauth-2025-04-20")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	// Matches the subscription transport of pinned omp v18.8.3.
	req.Header.Set("User-Agent", "claude-cli/2.1.280 (external, cli)")
	req.Header.Set("x-app", "cli")
	resp, err := client.Do(req)
	if err != nil {
		return UsageSnap{}, fmt.Errorf("anthropic quota probe failed")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusTooManyRequests {
		return UsageSnap{}, fmt.Errorf("anthropic quota probe HTTP %d", resp.StatusCode)
	}
	u := UsageSnap{Provider: "anthropic"}
	rejected := resp.Header.Get("anthropic-ratelimit-unified-status") == "rejected"
	for _, window := range []string{"5h", "7d"} {
		prefix := "anthropic-ratelimit-unified-" + window + "-"
		rejected = rejected || resp.Header.Get(prefix+"status") == "rejected"
		fraction, err := strconv.ParseFloat(resp.Header.Get(prefix+"utilization"), 64)
		if err != nil || math.IsNaN(fraction) || math.IsInf(fraction, 0) || fraction < 0 {
			continue
		}
		if reset := resp.Header.Get(prefix + "reset"); reset != "" {
			at, err := strconv.ParseInt(reset, 10, 64)
			if err != nil || at <= time.Now().Unix() {
				continue
			}
		}
		pct := math.Min(fraction, 1) * 100
		if !u.Known || pct > u.Percent {
			u.Known, u.Percent = true, pct
		}
	}
	// An omitted binding window must not let a rejected subscription through.
	if rejected && u.Percent < 100 {
		return UsageSnap{}, nil
	}
	if u.Known {
		u.ByProvider = map[string]float64{"anthropic": u.Percent}
	}
	return u, nil
}
