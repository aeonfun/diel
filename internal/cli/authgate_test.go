package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/aeonfun/diel/internal/config"
)

func TestAuthGate(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_REPOSITORY", "o/n")
	cases := []struct {
		name, provider string
		env            map[string]string
		code           int
		out            string
	}{
		{"zai key runs", "zai", map[string]string{"ZAI_API_KEY": "k"}, 0, ""},
		{"deepseek key runs", "deepseek", map[string]string{"DEEPSEEK_API_KEY": "k"}, 0, ""},
		{"moonshot key runs", "moonshot", map[string]string{"MOONSHOT_API_KEY": "k"}, 0, ""},
		{"setup-token runs", "anthropic", map[string]string{"ANTHROPIC_OAUTH_TOKEN": "t"}, 0, ""},
		{"seeded codex runs", "openai-codex", map[string]string{codexSeededEnv: "1"}, 0, ""},
		{"selector key runs", "auto", map[string]string{"OPENAI_API_KEY": "k"}, 0, ""},
		// The pinned omp reads no ZAI_OAUTH_TOKEN, so it is not a login.
		{"zai oauth token skips", "zai", map[string]string{"ZAI_OAUTH_TOKEN": "t"}, gateSkip, "ZAI_API_KEY"},
		{"nothing skips", "", nil, gateSkip, "skipping run"},
		{"deepseek without key skips", "deepseek", nil, gateSkip, "DEEPSEEK_API_KEY"},
		{"copilot fails", "github-copilot", nil, 1, "cannot run on GitHub Actions"},
		{"kimi code fails", "kimi-code", nil, 1, "cannot run on GitHub Actions"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := &config.File{}
			cfg.OMP.Provider = c.provider
			var out, errOut bytes.Buffer
			got := authGate(cfg, func(k string) string { return c.env[k] }, &out, &errOut)
			if got != c.code {
				t.Fatalf("code = %d, want %d (out %q, err %q)", got, c.code, out.String(), errOut.String())
			}
			if all := out.String() + errOut.String(); !strings.Contains(all, c.out) {
				t.Fatalf("output %q lacks %q", all, c.out)
			}
		})
	}
}
