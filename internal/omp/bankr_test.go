package omp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

// fakeBankrModels serves a gateway price list and points the lookup at it.
func fakeBankrModels(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "bk_test_secret_value" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":[
{"id":"claude-haiku-5.5","pricing":{"input":0.1,"output":0.5,"cache_read":0.01,"cache_write":0.125,"unit":"million_tokens"}},
{"id":"deepseek-v4.1-flash","pricing":{"input":0.3,"output":1.2,"cache_read":0.006,"unit":"million_tokens"}},
{"id":"odd-unit","pricing":{"input":1,"output":2,"unit":"thousand_tokens"}}]}`))
	}))
	t.Cleanup(srv.Close)
	old := bankrModelsURL
	bankrModelsURL = srv.URL
	t.Cleanup(func() { bankrModelsURL = old })
}

func TestBankrCost(t *testing.T) {
	fakeBankrModels(t)
	ctx := context.Background()
	for _, c := range []struct {
		key, id string
		want    map[string]any
	}{
		{"bk_test_secret_value", "claude-haiku-5.5", map[string]any{"input": 0.1, "output": 0.5, "cacheRead": 0.01, "cacheWrite": 0.125}},
		{"bk_test_secret_value", "deepseek-v4.1-flash", map[string]any{"input": 0.3, "output": 1.2, "cacheRead": 0.006}},
		{"bk_test_secret_value", "odd-unit", nil},
		{"bk_test_secret_value", "not-listed", nil},
		{"bk_wrong", "claude-haiku-5.5", nil},
		{"", "claude-haiku-5.5", nil},
	} {
		if got := bankrCost(ctx, c.key, c.id); !reflect.DeepEqual(got, c.want) {
			t.Errorf("bankrCost(%q, %q) = %v, want %v", c.key, c.id, got, c.want)
		}
	}
	if got := bankrModelID("bankr/deepseek-v4.1-flash:high"); got != "deepseek-v4.1-flash" {
		t.Errorf("bankrModelID = %q", got)
	}
}

func TestIsBankrModel(t *testing.T) {
	t.Parallel()
	for model, want := range map[string]bool{
		"bankr/claude-sonnet-5.5":   true,
		" bankr/gemma-4-31b-it ":    true,
		"bankr/":                    false,
		"bankr":                     false,
		"openrouter/bankr/x":        false,
		"anthropic/claude-sonnet-5": false,
		"standard":                  false,
		"":                          false,
	} {
		if got := IsBankrModel(model); got != want {
			t.Errorf("IsBankrModel(%q) = %v, want %v", model, got, want)
		}
	}
}

// A bankr run launches omp with a per-run models.yml that declares the gateway
// (Anthropic Messages endpoint, key read from BANKR_API_KEY, never the value),
// keeps the operator vault reachable, and leaves the operator's ~/.omp alone.
func TestExecDeclaresBankrProvider(t *testing.T) {
	dir := t.TempDir()
	realOmp := fakeOperatorHome(t, dir)
	bin := fakeCapOMP(t, dir)
	t.Setenv(bankrKeyEnv, "bk_test_secret_value")
	fakeBankrModels(t)

	if _, err := (Exec{}).Run(context.Background(), Request{
		Binary: bin, Workspace: dir, Prompt: "go", Profile: "aeon",
		Model: "bankr/claude-haiku-5.5",
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "seen-models.yml"))
	if err != nil {
		t.Fatal("omp saw no models.yml: the bankr provider never reached omp")
	}
	var doc struct {
		Providers map[string]struct {
			BaseURL   string `json:"baseUrl"`
			APIKey    string `json:"apiKey"`
			API       string `json:"api"`
			Discovery struct {
				Type string `json:"type"`
			} `json:"discovery"`
			ModelOverrides map[string]struct {
				Cost map[string]float64 `json:"cost"`
			} `json:"modelOverrides"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("models.yml: %v\n%s", err, raw)
	}
	p, ok := doc.Providers["bankr"]
	if !ok {
		t.Fatalf("models.yml declares no bankr provider:\n%s", raw)
	}
	if p.BaseURL != bankrBaseURL || p.API != "anthropic-messages" || p.APIKey != bankrKeyEnv || p.Discovery.Type != "openai-models-list" {
		t.Errorf("bankr provider = %+v", p)
	}
	if got := p.ModelOverrides["claude-haiku-5.5"].Cost; got["input"] != 0.1 || got["output"] != 0.5 || got["cacheWrite"] != 0.125 {
		t.Errorf("claude-haiku-5.5 cost = %v, want the gateway's price list", got)
	}
	if vault, _ := os.ReadFile(filepath.Join(dir, "seen-vault")); string(vault) != "vault" {
		t.Errorf("operator vault not reachable through the per-run HOME (read %q)", vault)
	}
	for _, name := range modelsConfigFiles {
		if _, err := os.Stat(filepath.Join(realOmp, "profiles", "aeon", "agent", name)); err == nil {
			t.Errorf("operator ~/.omp gained %s", name)
		}
	}
}

// An operator models.yml owns the models config: a bankr run leaves it as is.
func TestExecBankrOperatorModelsWins(t *testing.T) {
	dir := t.TempDir()
	realOmp := fakeOperatorHome(t, dir)
	bin := fakeCapOMP(t, dir)
	opFile := filepath.Join(realOmp, "profiles", "aeon", "agent", "models.yml")
	if err := os.WriteFile(opFile, []byte("providers: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := (Exec{}).Run(context.Background(), Request{
		Binary: bin, Workspace: dir, Prompt: "go", Profile: "aeon",
		Model: "bankr/claude-haiku-5.5",
	}); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "seen-models.yml")); string(raw) != "providers: {}\n" {
		t.Errorf("operator models.yml replaced: %q", raw)
	}
}

func TestBuildEnvForwardsBankrKey(t *testing.T) {
	t.Parallel()
	parent := []string{"PATH=/bin", bankrKeyEnv + "=bk_x", "OPENROUTER_API_KEY=or_x"}
	env := BuildEnv(parent, EnvSpec{Providers: []string{"bankr"}})
	if !slices.Contains(env, bankrKeyEnv+"=bk_x") {
		t.Errorf("BANKR_API_KEY not forwarded to a bankr run: %v", env)
	}
	if slices.Contains(env, "OPENROUTER_API_KEY=or_x") {
		t.Errorf("another provider's key reached a bankr-only run: %v", env)
	}
	if !DeclaresProvider("bankr") || DeclaresProvider("openrouter") {
		t.Error("DeclaresProvider")
	}
}
