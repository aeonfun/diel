package omp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Bankr LLM gateway (https://docs.bankr.bot/llm-gateway/overview/).
//
// omp has no built-in bankr provider, so a run on a bankr/<model> selector
// gets a per-run models.yml (the per-run $HOME the OpenRouter output cap uses)
// that declares it. It talks to the gateway's Anthropic Messages endpoint,
// which keeps prompt caching where the gateway offers it (the Chat Completions
// endpoint reported none), and omp reads the key from BANKR_API_KEY in the
// run's env. The run's model gets a cost override from the gateway's own price
// list, so omp reports what Bankr charges instead of the engine estimating it.

const (
	bankrProvider = "bankr"
	bankrBaseURL  = "https://llm.bankr.bot"
	bankrKeyEnv   = "BANKR_API_KEY"
)

// bankrPriceTimeout bounds the price lookup. On failure the run still starts
// and the engine's pricing table estimates it.
const bankrPriceTimeout = 10 * time.Second

var bankrModelsURL = bankrBaseURL + "/v1/models"

// IsBankrModel reports whether model is a bankr/<id> selector.
func IsBankrModel(model string) bool {
	provider, id, ok := strings.Cut(strings.TrimSpace(model), "/")
	return ok && provider == bankrProvider && id != ""
}

// bankrModelID is the gateway id of a bankr/<id> selector, without omp's
// trailing thinking suffix.
func bankrModelID(model string) string {
	_, id, _ := strings.Cut(strings.TrimSpace(model), "/")
	if i := strings.LastIndex(id, ":"); i > 0 && slices.Contains(thinkingSuffixes, id[i+1:]) {
		id = id[:i]
	}
	return id
}

// bankrProviderConfig is the models.yml provider entry for the gateway. Model
// ids come from its /v1/models listing, so a new Bankr model needs no release.
// model is priced from that listing with key; an empty key or a failed lookup
// leaves omp without a cost for it.
func bankrProviderConfig(ctx context.Context, key, model string) map[string]any {
	cfg := map[string]any{
		"baseUrl":   bankrBaseURL,
		"apiKey":    bankrKeyEnv,
		"api":       "anthropic-messages",
		"discovery": map[string]any{"type": "openai-models-list"},
	}
	id := bankrModelID(model)
	if cost := bankrCost(ctx, key, id); cost != nil {
		cfg["modelOverrides"] = map[string]any{id: map[string]any{"cost": cost}}
	}
	return cfg
}

// bankrCost returns omp's cost entry (USD per million tokens) for id from the
// gateway's price list, or nil when the lookup fails or does not price id.
func bankrCost(ctx context.Context, key, id string) map[string]any {
	if key == "" || id == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, bankrPriceTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, bankrModelsURL, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("X-API-Key", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var listing struct {
		Data []struct {
			ID      string `json:"id"`
			Pricing *struct {
				Input      *float64 `json:"input"`
				Output     *float64 `json:"output"`
				CacheRead  *float64 `json:"cache_read"`
				CacheWrite *float64 `json:"cache_write"`
				Unit       string   `json:"unit"`
			} `json:"pricing"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&listing) != nil {
		return nil
	}
	for _, m := range listing.Data {
		p := m.Pricing
		if m.ID != id || p == nil || p.Unit != "million_tokens" || p.Input == nil || p.Output == nil {
			continue
		}
		cost := map[string]any{"input": *p.Input, "output": *p.Output}
		if p.CacheRead != nil {
			cost["cacheRead"] = *p.CacheRead
		}
		if p.CacheWrite != nil {
			cost["cacheWrite"] = *p.CacheWrite
		}
		return cost
	}
	return nil
}

// DeclaresProvider reports whether the engine declares provider in each run's
// models.yml itself, so the profile's omp catalog never lists its models.
func DeclaresProvider(provider string) bool {
	return strings.EqualFold(strings.TrimSpace(provider), bankrProvider)
}
