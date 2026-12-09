package remedy

import (
	"strings"
	"testing"
	"time"
)

var until = time.Date(2026, 10, 7, 18, 0, 0, 0, time.UTC)

func env(onActions bool, vars map[string]string) Env {
	return Env{OnActions: onActions, Repo: "acme/instance", Getenv: func(k string) string { return vars[k] }}
}

func TestFor(t *testing.T) {
	local, actions := env(false, nil), env(true, nil)
	for _, c := range []struct {
		name string
		f    Failure
		env  Env
		want []string
		not  []string
	}{
		{"subscription used up", Failure{Class: "subscription_exhausted", Provider: "anthropic", Until: until}, local,
			[]string{"anthropic subscription is used up until 2026-10-07 18:00 UTC", "resume by themselves", "add another subscription provider to [cascade].order"},
			[]string{"API key", "OPENROUTER", "ANTHROPIC_API_KEY"}},
		{"subscription login rejected on Actions", Failure{Class: "auth_invalid", Provider: "anthropic", Until: until}, env(true, map[string]string{"ANTHROPIC_OAUTH_TOKEN": "sk-ant-oat-x"}),
			[]string{"aeon auth token anthropic --repo acme/instance", "CLAUDE_CODE_OAUTH_TOKEN", "claude setup-token", "aeon provider unpause anthropic"},
			[]string{"ANTHROPIC_API_KEY"}},
		{"subscription login rejected locally", Failure{Class: "auth_invalid", Provider: "anthropic"}, local,
			[]string{"aeon auth login anthropic"}, []string{"setup-token", "unpause"}},
		{"env durable token rejected locally", Failure{Class: "auth_invalid", Provider: "anthropic", Until: until}, env(false, map[string]string{"ANTHROPIC_OAUTH_TOKEN": "sk-ant-oat01-fake"}),
			[]string{"anthropic rejected the token in ANTHROPIC_OAUTH_TOKEN", "claude setup-token", "aeon secrets set ANTHROPIC_OAUTH_TOKEN --store daemon", "unset ANTHROPIC_OAUTH_TOKEN", "aeon provider unpause anthropic"}, []string{"rejected its login"}},
		{"claude code token rejected locally", Failure{Class: "auth_invalid", Provider: "anthropic"}, env(false, map[string]string{"ANTHROPIC_OAUTH_TOKEN": "t", "CLAUDE_CODE_OAUTH_TOKEN": "t"}),
			[]string{"token in CLAUDE_CODE_OAUTH_TOKEN"}, nil},
		{"codex env token rejected locally", Failure{Class: "auth_invalid", Provider: "openai-codex"}, env(false, map[string]string{"OPENAI_CODEX_OAUTH_TOKEN": "t"}),
			[]string{"openai-codex rejected the token in OPENAI_CODEX_OAUTH_TOKEN", "mint a new one"}, []string{"setup-token"}},
		{"vault login on Actions", Failure{Class: "auth_invalid", Provider: "github-copilot"}, actions,
			[]string{"github-copilot signs in only through the omp vault", "aeon auth token anthropic --repo acme/instance", "CLAUDE_CODE_OAUTH_TOKEN"}, []string{"push-secret", "AEON_OAUTH_"}},
		{"key rejected on Actions", Failure{Class: "auth_invalid", Provider: "openrouter"}, actions,
			[]string{"openrouter rejected OPENROUTER_API_KEY", "gh secret set OPENROUTER_API_KEY --repo acme/instance"}, nil},
		{"key rejected locally", Failure{Class: "auth_invalid", Provider: "deepseek"}, local,
			[]string{"deepseek rejected DEEPSEEK_API_KEY", "set it in DEEPSEEK_API_KEY"}, nil},
		{"anthropic api key rejected", Failure{Class: "auth_invalid", Provider: "anthropic"}, env(false, map[string]string{"ANTHROPIC_API_KEY": "sk-ant-api-x"}),
			[]string{"anthropic rejected ANTHROPIC_API_KEY"}, nil},
		{"key missing on Actions", Failure{Class: "auth_missing", Provider: "openrouter"}, actions,
			[]string{"no openrouter credential here", "add the OPENROUTER_API_KEY repo secret", "remove openrouter from [cascade].order"}, nil},
		{"subscription missing locally", Failure{Class: "auth_missing", Provider: "openai-codex"}, local,
			[]string{"no openai-codex login here", "aeon auth login openai-codex", "remove openai-codex from [cascade].order"}, nil},
		{"openrouter credit", Failure{Class: "credits_exhausted", Provider: "openrouter", Until: until}, local,
			[]string{"https://openrouter.ai/settings/credits", "https://openrouter.ai/settings/keys"}, nil},
		{"anthropic api credit", Failure{Class: "credits_exhausted", Provider: "anthropic"}, env(false, map[string]string{"ANTHROPIC_API_KEY": "sk-ant-api-x"}),
			[]string{"run on the Claude subscription instead", "aeon auth login anthropic"}, nil},
		{"grok plan credit", Failure{Class: "credits_exhausted", Provider: "xai-oauth"}, local,
			[]string{"xai-oauth plan is out of credit"}, nil},
		{"retired model", Failure{Class: "model_not_found", Provider: "anthropic", Model: "anthropic/claude-3-opus"}, local,
			[]string{"anthropic does not serve anthropic/claude-3-opus", "repin [models]", "aeon doctor"}, nil},
		{"mistyped --model", Failure{Class: "model_not_found", Provider: "openrouter", Model: "openrouter/google/nosuch-model-9", ModelFlag: true}, local,
			[]string{"openrouter does not serve openrouter/google/nosuch-model-9", "--model"}, []string{"repin", "[models]"}},
		{"rate limit", Failure{Class: "rate_limited", Provider: "openai-codex", Until: until}, local,
			[]string{"openai-codex is rate limited until 2026-10-07 18:00 UTC"}, nil},
	} {
		got := For(c.f, c.env)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q lacks %q", c.name, got, w)
			}
		}
		for _, n := range c.not {
			if strings.Contains(got, n) {
				t.Errorf("%s: %q must not mention %q", c.name, got, n)
			}
		}
		if strings.ContainsRune(got, 0x2013) || strings.ContainsRune(got, 0x2014) {
			t.Errorf("%s: %q has a long dash", c.name, got)
		}
	}
	for _, class := range []string{"timeout", "error", ""} {
		if got := For(Failure{Class: class, Provider: "anthropic"}, local); got != "" {
			t.Errorf("%q has no remedy, got %q", class, got)
		}
	}
}

func TestAllFailedListsEveryAttempt(t *testing.T) {
	got := AllFailed([]Failure{
		{Class: "subscription_exhausted", Provider: "anthropic", Until: until},
		{Class: "credits_exhausted", Provider: "openrouter"},
		{Class: "timeout", Provider: "openai-codex"},
	}, env(false, nil))
	for _, w := range []string{"every provider failed", "1) anthropic subscription_exhausted:", "2) openrouter credits_exhausted: OpenRouter", "3) openai-codex timeout: no fix to suggest"} {
		if !strings.Contains(got, w) {
			t.Errorf("%q lacks %q", got, w)
		}
	}
}

func TestUnknownUsageAndNoCredentials(t *testing.T) {
	got := UnknownUsage("primary", "anthropic")
	for _, w := range []string{"[subscriptions.primary]", "allow_unknown_usage = true", "aeon auth login anthropic"} {
		if !strings.Contains(got, w) {
			t.Errorf("%q lacks %q", got, w)
		}
	}
	if got := NoCredentials(env(false, nil)); !strings.HasPrefix(got, "run `aeon auth login`") || !strings.Contains(got, "ANTHROPIC_API_KEY") {
		t.Errorf("local = %q", got)
	}
	if got := NoCredentials(env(true, nil)); !strings.Contains(got, "aeon auth token anthropic --repo acme/instance") || !strings.Contains(got, "CLAUDE_CODE_OAUTH_TOKEN") {
		t.Errorf("actions = %q", got)
	}
}

// An instance pinned to an API-key provider is told to set that key, not to
// sign in to Claude; a named subscription is told to sign in to it.
func TestNoCredentialsForNamesTheProvider(t *testing.T) {
	if got := NoCredentialsFor("openrouter", env(false, nil)); !strings.Contains(got, "aeon secrets set OPENROUTER_API_KEY --store daemon") || strings.Contains(got, "ANTHROPIC") {
		t.Errorf("openrouter local = %q", got)
	}
	if got := NoCredentialsFor("openrouter", env(true, nil)); !strings.Contains(got, "OPENROUTER_API_KEY repo secret") {
		t.Errorf("openrouter actions = %q", got)
	}
	if got := NoCredentialsFor("openai-codex", env(false, nil)); !strings.Contains(got, "aeon auth login openai-codex") {
		t.Errorf("codex local = %q", got)
	}
	if got := NoCredentialsFor("auto", env(false, nil)); got != NoCredentials(env(false, nil)) {
		t.Errorf("auto = %q", got)
	}
	if cmd, _ := SignInStep("openrouter"); cmd != "aeon secrets set OPENROUTER_API_KEY --store daemon" {
		t.Errorf("SignInStep(openrouter) = %q", cmd)
	}
	if cmd, _ := SignInStep("auto"); cmd != "aeon auth login" {
		t.Errorf("SignInStep(auto) = %q", cmd)
	}
}

func TestActionable(t *testing.T) {
	for class, want := range map[string]bool{
		"auth_invalid": true, "auth_missing": true, "subscription_exhausted": true, "credits_exhausted": true,
		"quota_exceeded": true, "model_not_found": true,
		"rate_limited": false, "unavailable": false, "timeout": false, "error": false,
	} {
		if got := Actionable(class); got != want {
			t.Errorf("Actionable(%s) = %v", class, got)
		}
	}
}

// A Codex refusal of a run that sent a cyber access program does not tell the
// operator to set access_programs.cyber, which the Codex error suggests: the
// program rode on the request (live check 2026-10-22: gpt-6-sol refused
// sc-audit's brief 3 of 3 times with daybreak_blue sent). It names the
// program and model and points at the skill's codex model hint.
func TestForCodexRefusalWithAccessProgram(t *testing.T) {
	got := For(Failure{Class: "refusal", Provider: "openai-codex", Model: "openai-codex/gpt-6-sol", AccessProgram: "daybreak_blue"}, env(true, nil))
	for _, want := range []string{"daybreak_blue cyber access program on openai-codex/gpt-6-sol", "program is not missing", "model_hints.openai-codex"} {
		if !strings.Contains(got, want) {
			t.Errorf("remedy lacks %q:\n%s", want, got)
		}
	}
	plain := For(Failure{Class: "refusal", Provider: "openai-codex", Model: "openai-codex/gpt-6-sol"}, env(true, nil))
	if strings.Contains(plain, "access program") || !strings.Contains(plain, "usage policy") {
		t.Errorf("a refusal without a program keeps the generic remedy:\n%s", plain)
	}
	if other := For(Failure{Class: "refusal", Provider: "anthropic", AccessProgram: "daybreak_blue"}, env(true, nil)); strings.Contains(other, "access program") {
		t.Errorf("the program is a codex field; an anthropic refusal must not cite it:\n%s", other)
	}
}
