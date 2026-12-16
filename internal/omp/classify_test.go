package omp

import (
	"fmt"
	"testing"
)

func TestClassify(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"omp exit 1: 429 rate limit": "rate_limited",
		"context deadline exceeded":  "timeout",
		"omp exit 1: quota exceeded": "quota_exceeded",
		"http 503 unavailable":       "unavailable",
		"invalid skill prompt":       "error",
		"malformed tool arguments":   "error",
		// Real exhaustion signals surfaced from the omp stream (Parse) - a masked
		// provider limit must classify as a cascade reason, not `error`.
		"Codex error event: The usage limit has been reached (code=usage_limit_reached)": "subscription_exhausted",
		"403 You have run out of credits or need a Grok subscription":                    "credits_exhausted",
		// #221: an OpenRouter total-limit rejection, the exact shape a nonzero omp
		// exit with empty stderr used to mask entirely as "exit status 1".
		"omp exit 1: 403 Key limit exceeded (total limit). Manage it using https://openrouter.ai/workspaces/default/keys/redacted": "credits_exhausted",
		"no assistant text in omp json stream": "error",
		// A missing/expired/revoked credential is cascade-eligible, not a
		// dead-stop `error` - the real string omp prints when the vault has no key.
		"omp exit 1: No API key found for anthropic. Use /login": "auth_missing",
		"401 unauthorized":                      "auth_invalid",
		"invalid_grant: token has been revoked": "auth_invalid",
		// The upstream reply for a credential the provider has dead-ended. It is
		// an auth failure, so the cascade gets a turn on the next provider.
		"invalidated oauth token": "auth_invalid",
		// 429 must be the status, not digits inside a larger number: a run that
		// fails the same way every time must not read as a provider limit.
		"prompt is too long: 204291 tokens > 200000 maximum": "error",
		"HTTP 429: slow down":                                "rate_limited",
		"status=429":                                         "rate_limited",
		// omp 18.8: --max-time fired during a retry backoff, or while the
		// retried turn was still failing. The provider never served the run, so
		// it is the provider failure (paused, cascade-eligible), not a timeout
		// the operator should fix with a longer --timeout. Anything else being
		// retried, or nothing named, stays a timeout.
		"Retry cancelled (while retrying: 429 rate_limit_error)":         "rate_limited",
		"Deadline exceeded (while retrying: 503 fake error 503)":         "unavailable",
		"omp exit 1: Deadline exceeded (while retrying: 529 overloaded)": "unavailable",
		"Retry cancelled (while retrying: stream closed)":                "timeout",
		"Retry cancelled":   "timeout",
		"Deadline exceeded": "timeout",
		// omp 18.8 OAuthRefreshUnavailableError: credentials intact, refresh
		// failed transiently. Not auth, but this provider cannot serve now.
		"OAuth token refresh failed for provider anthropic: fetch failed":               "unavailable",
		"OAuth token refresh failed for provider openai-codex: 401 from token endpoint": "unavailable",
		// omp's empty-output retry cap advises switching models.
		"Assistant returned no final output after retry cap; try switching models":                                                                                   "unavailable",
		"Assistant returned empty stop after retry cap; try switching models or `/shake images` to remove archived frames":                                           "unavailable",
		"Assistant returned an empty stop after retry cap, but the provider billed 429 output tokens for it; content was generated and then dropped before delivery": "unavailable",
	}
	for in, want := range cases {
		if got := Classify(fmt.Errorf("%s", in)); got != want {
			t.Fatalf("%q: got %s want %s", in, got, want)
		}
	}
	if Classify(nil) != "" {
		t.Fatal("nil should be empty")
	}
}

// TestClassifyRealProviderBodies pins the class of the error bodies providers
// really return, as omp surfaces them (status first, then the body).
func TestClassifyRealProviderBodies(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, in, want string }{
		// Anthropic.
		{"anthropic 401", `401 {"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"},"request_id":"req_011CTx9hD4gYb"}`, "auth_invalid"},
		{"anthropic oauth expired", `401 {"type":"error","error":{"type":"authentication_error","message":"OAuth token has expired. Please obtain a new token or refresh your existing token."}}`, "auth_invalid"},
		{"anthropic 403", `403 {"type":"error","error":{"type":"permission_error","message":"Your API key does not have permission to use the specified resource."}}`, "auth_invalid"},
		{"anthropic 429", `429 {"type":"error","error":{"type":"rate_limit_error","message":"This request would exceed the rate limit for your organization of 50 requests per minute."}}`, "rate_limited"},
		{"anthropic 529", `529 {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`, "unavailable"},
		{"anthropic 404 model", `404 {"type":"error","error":{"type":"not_found_error","message":"model: claude-3-opus-20240229"}}`, "model_not_found"},
		{"anthropic credit", `400 {"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API. Please go to Plans & Billing to upgrade or purchase credits."}}`, "credits_exhausted"},
		{"claude subscription", "Claude AI usage limit reached|1759856400", "subscription_exhausted"},
		{"claude code window", "5-hour limit reached ∙ resets 3pm (America/New_York)", "subscription_exhausted"},
		// OpenAI.
		{"openai 401", "401 Incorrect API key provided: sk-proj-****abcd. You can find your API key at https://platform.openai.com/account/api-keys.", "auth_invalid"},
		{"openai insufficient_quota", "429 You exceeded your current quota, please check your plan and billing details. (code: insufficient_quota)", "credits_exhausted"},
		{"openai 429", "429 Rate limit reached for gpt-4o in organization org-x on tokens per min (TPM): Limit 30000, Used 29000, Requested 2000. Please try again in 2s.", "rate_limited"},
		{"openai model", "404 The model `gpt-4-32k` does not exist or you do not have access to it.", "model_not_found"},
		// OpenRouter.
		{"openrouter 402", "402 Insufficient credits. This account never purchased credits. Make sure your key is on the correct account or org, and if so, purchase more at https://openrouter.ai/settings/credits", "credits_exhausted"},
		{"openrouter key limit", "403 Key limit exceeded (total limit). Manage it using https://openrouter.ai/settings/keys", "credits_exhausted"},
		{"openrouter no key", "401 No auth credentials found", "auth_missing"},
		{"openrouter deleted key", "401 User not found.", "auth_invalid"},
		{"openrouter bad model", "400 openai/gpt-9 is not a valid model ID", "model_not_found"},
		{"openrouter no endpoints", "404 No endpoints found for meta-llama/llama-2-13b-chat.", "model_not_found"},
		// Codex.
		{"codex usage json", `{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached","plan_type":"plus","resets_at":1759856400,"resets_in_seconds":7200}}`, "subscription_exhausted"},
		{"codex refresh", "Your access token could not be refreshed because your refresh token was already used. Please log out and sign in again.", "auth_invalid"},
		// The exact 403 body codex returned for access_programs.cyber =
		// daybreak_blue on gpt-6.1-sol (2026-10-16), and the rejection codes
		// omp's access-programs.ts names.
		{"codex daybreak model", `{"detail":"Daybreak isn't available for this model. Turn off Daybreak or choose another model."}`, "refusal"},
		{"codex access program 403", `403 {"error":{"code":"access_program_not_enabled","message":"Cyber access program is not authorized for this account"}}`, "refusal"},
		{"codex access program 400", `400 {"error":{"code":"invalid_access_program"}}`, "refusal"},
		// Others.
		{"gemini per-minute", "429 RESOURCE_EXHAUSTED: You exceeded your current quota, please check your plan and billing details. Quota exceeded for metric: generate_content_free_tier_requests", "rate_limited"},
		{"deepseek 402", "402 Insufficient Balance", "credits_exhausted"},
		{"omp no key", "omp exit 1: No API key found for openrouter", "auth_missing"},
		{"omp not signed in", "Not signed in to openai-codex. Use /login", "auth_missing"},
	} {
		if got := Classify(fmt.Errorf("%s", c.in)); got != c.want {
			t.Errorf("%s: %q classified %s, want %s", c.name, c.in, got, c.want)
		}
	}
}

// TestClassifyFalsePositives pins that a status code, "credit" or "model"
// inside ordinary text is not read as a provider failure.
func TestClassifyFalsePositives(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		"run req_401abc returned no assistant text",
		"processed 5034 rows for id 15030 and stopped",
		"message msg-503-abc failed validation",
		"request_id: 4012 failed",
		"the skill wrote a summary about the credit market and stopped",
		"write output/credit-report/latest.md: permission denied",
		"see https://example.com/errors/401 for the tool docs",
		"tool read_file: file not found",
	} {
		if got := Classify(fmt.Errorf("%s", in)); got != "error" {
			t.Errorf("%q classified %s, want error", in, got)
		}
	}
}

// TestFamily pins the backward-compatible family of every class, which
// [cascade] on and older ledger readers match on.
func TestFamily(t *testing.T) {
	t.Parallel()
	for class, want := range map[string]string{
		"subscription_exhausted": "quota_exceeded",
		"credits_exhausted":      "quota_exceeded",
		"quota_exceeded":         "quota_exceeded",
		"auth_invalid":           "auth",
		"auth_missing":           "auth",
		"auth":                   "auth",
		"model_not_found":        "unavailable",
		"unavailable":            "unavailable",
		"rate_limited":           "rate_limited",
		"timeout":                "timeout",
		"error":                  "error",
		"something-new":          "something-new",
	} {
		if got := Family(class); got != want {
			t.Errorf("Family(%s) = %s, want %s", class, got, want)
		}
	}
}
