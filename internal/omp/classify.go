package omp

import (
	"errors"
	"regexp"
	"strings"
)

// statusCode matches an HTTP status as a whole number: not digits inside a
// token count (204291), a request id (req_401abc, msg-503-x) or a path.
func statusCode(code string) *regexp.Regexp {
	return regexp.MustCompile(`(?:^|[^\w./-])` + code + `(?:[^\w/-]|$)`)
}

var (
	status401 = statusCode("401")
	status402 = statusCode("402")
	status404 = statusCode("404")
	status429 = statusCode("429")
	status5xx = statusCode("(?:502|503|529)")
	// A provider naming the model it does not serve: Anthropic's not_found_error
	// "model: claude-x", OpenAI's "The model `x` does not exist", OpenRouter's
	// "x is not a valid model ID" and "No endpoints found for x".
	modelMissing = regexp.MustCompile(`model_not_found|unknown model|invalid model|not a valid model|no endpoints found|model\b[^\n]{0,160}?\b(?:does not exist|not found|not_found|is not available|is not supported)`)
)

// The failure classes Classify returns. Each belongs to a family, the coarser
// name diel.toml [cascade] on used before the classes were split (see Family).
const (
	ClassTimeout               = "timeout"
	ClassRateLimited           = "rate_limited"
	ClassQuotaExceeded         = "quota_exceeded"
	ClassSubscriptionExhausted = "subscription_exhausted"
	ClassCreditsExhausted      = "credits_exhausted"
	ClassUnavailable           = "unavailable"
	ClassModelNotFound         = "model_not_found"
	ClassAuth                  = "auth"
	ClassAuthInvalid           = "auth_invalid"
	ClassAuthMissing           = "auth_missing"
	// ClassRefusal is the model declining the work under its provider's usage
	// policy (Anthropic's "Refusal (cyber): ..."). The provider is fine, so it
	// is never paused; another provider's model may take the work.
	ClassRefusal = "refusal"
	ClassError   = "error"
)

var families = map[string]string{
	ClassTimeout:               ClassTimeout,
	ClassRateLimited:           ClassRateLimited,
	ClassQuotaExceeded:         ClassQuotaExceeded,
	ClassSubscriptionExhausted: ClassQuotaExceeded,
	ClassCreditsExhausted:      ClassQuotaExceeded,
	ClassUnavailable:           ClassUnavailable,
	// A retired or mistyped model is unavailable on that provider; another
	// provider resolves its own model for the tier, so it is worth a fallback.
	ClassModelNotFound: ClassUnavailable,
	ClassAuth:          ClassAuth,
	ClassAuthInvalid:   ClassAuth,
	ClassAuthMissing:   ClassAuth,
	ClassRefusal:       ClassRefusal,
	ClassError:         ClassError,
}

// Family maps a class to the name it had before the split, so a config or a
// record written with the old names keeps matching: subscription_exhausted and
// credits_exhausted are quota_exceeded, auth_invalid and auth_missing are auth,
// model_not_found is unavailable. Every other class is its own family; an
// unknown one is returned unchanged.
func Family(class string) string {
	if f, ok := families[class]; ok {
		return f
	}
	return class
}

// whileRetrying is how Parse names the error an open retry saga was waiting
// out when the run stopped ("Retry cancelled (while retrying: 429 ...)").
const whileRetrying = "(while retrying: "

// retriedClass classifies the error an open retry saga was retrying when the
// run's time ran out, and returns it only when it is a provider that could not
// serve (rate limited or unavailable); "" otherwise.
func retriedClass(s string) string {
	i := strings.Index(s, whileRetrying)
	if i < 0 {
		return ""
	}
	inner := strings.TrimSuffix(strings.TrimSpace(s[i+len(whileRetrying):]), ")")
	if strings.Contains(inner, whileRetrying) || strings.TrimSpace(inner) == "" {
		return ""
	}
	switch c := Classify(errors.New(inner)); Family(c) {
	case ClassRateLimited, ClassUnavailable:
		if c == ClassModelNotFound {
			return ""
		}
		return c
	}
	return ""
}

// Classify reads an omp failure as one class. Order matters, first match wins:
// a credential problem is checked before any quota wording (an auth error body
// can mention billing), and a prepaid-credit signal before the 429 it can
// arrive as (OpenAI's insufficient_quota).
func Classify(err error) string {
	if err == nil {
		return ""
	}
	s := strings.ToLower(err.Error())
	// A nonzero exit is classified on its cause alone: the stderr kept beside it
	// is omp's warnings (an MCP server not ready, a models.yml compat note), and
	// a status code or "unauthorized" in one of those says nothing about why
	// the run failed.
	var re *RunError
	if errors.As(err, &re) {
		s = strings.ToLower(re.Cause)
	}
	switch {
	case strings.HasPrefix(strings.TrimSpace(s), "refusal"), strings.Contains(s, "refusal ("), strings.Contains(s, "violative"),
		strings.Contains(s, "usage policy"), strings.Contains(s, "cyber_policy"):
		// A policy refusal can quote anything from the work it declined (a
		// timeout, a status code), so it is read first.
		return ClassRefusal
	case strings.Contains(s, "daybreak isn't available"), strings.Contains(s, "daybreak is not available"),
		strings.Contains(s, "access_program_not_enabled"), strings.Contains(s, "invalid_access_program"),
		strings.Contains(s, "access program is not"):
		// Codex turning down the cyber access program the skill asked for
		// (skill.toml cyber_access_program) on this model or account, e.g.
		// 403 {"detail":"Daybreak isn't available for this model. ..."} for
		// daybreak_blue on gpt-6.1-sol. Like a policy refusal the provider is
		// fine for other work, so it is never paused, and it is read before
		// the auth and status cases the 403 body could match.
		return ClassRefusal
	case strings.Contains(s, "retry cancelled"), strings.Contains(s, "deadline exceeded") && strings.Contains(s, whileRetrying):
		// omp cancels a retry saga when --max-time fires during its backoff, or
		// ends the retried turn with "Deadline exceeded" while the saga is still
		// open. The run ran out of time waiting on a provider that was still
		// failing: a rate limit or an unavailable provider is what it hit, so
		// the provider is paused and the cascade gets its turn instead of the
		// operator being told to raise the timeout. Any other retried error
		// (or none named) leaves it a timeout.
		if c := retriedClass(s); c != "" {
			return c
		}
		return ClassTimeout
	case strings.Contains(s, "oauth token refresh failed"):
		// omp 18.8: every OAuth credential for the provider failed to refresh
		// with a transient error. The credentials are intact, so this is not
		// `auth`, but this provider cannot serve the run now.
		return ClassUnavailable
	case strings.Contains(s, "no final output after retry cap"), strings.Contains(s, "empty stop after retry cap"):
		// omp retried a model that kept returning nothing and advises switching
		// models; another provider is exactly that.
		return ClassUnavailable
	case strings.Contains(s, "context deadline"), strings.Contains(s, "deadline exceeded"), strings.Contains(s, "timed out"), strings.Contains(s, "timeout"), strings.Contains(s, "max-time"):
		return ClassTimeout
	// A missing/expired/revoked provider credential (e.g. "No API key found for
	// anthropic", or invalid_grant when a rotating refresh token is revoked)
	// makes this provider unusable for the run. Both auth classes are a cascade
	// reason so a configured fallback provider gets a turn, rather than a hard
	// dead-stop on a single provider's auth.
	case strings.Contains(s, "no api key"), strings.Contains(s, "not signed in"), strings.Contains(s, "not logged in"),
		strings.Contains(s, "use /login"), strings.Contains(s, "no credentials"), strings.Contains(s, "no auth credentials"),
		strings.Contains(s, "missing api key"), strings.Contains(s, "api key not found"):
		return ClassAuthMissing
	case status401.MatchString(s), strings.Contains(s, "authentication_error"), strings.Contains(s, "permission_error"),
		strings.Contains(s, "invalid_grant"), strings.Contains(s, "invalid api key"), strings.Contains(s, "invalid_api_key"),
		strings.Contains(s, "invalid x-api-key"), strings.Contains(s, "incorrect api key"), strings.Contains(s, "unauthorized"),
		strings.Contains(s, "authentication failed"), strings.Contains(s, "token has expired"), strings.Contains(s, "token expired"),
		strings.Contains(s, "token has been revoked"), strings.Contains(s, "invalidated oauth token"), strings.Contains(s, "refresh token"),
		strings.Contains(s, "invalid_token"), strings.Contains(s, "user not found"):
		return ClassAuthInvalid
	// A subscription window (Claude, Codex) used up until it resets.
	case strings.Contains(s, "usage_limit_reached"), strings.Contains(s, "usage limit"), strings.Contains(s, "hit your limit"),
		strings.Contains(s, "5-hour limit"), strings.Contains(s, "weekly limit"), strings.Contains(s, "session limit reached"):
		return ClassSubscriptionExhausted
	// Prepaid credit or a key spend limit, which does not lift by itself.
	case status402.MatchString(s), strings.Contains(s, "insufficient credits"), strings.Contains(s, "insufficient_credits"),
		strings.Contains(s, "insufficient balance"), strings.Contains(s, "insufficient_quota"), strings.Contains(s, "credit balance is too low"),
		strings.Contains(s, "out of credits"), strings.Contains(s, "key limit exceeded"), strings.Contains(s, "payment required"):
		return ClassCreditsExhausted
	case status429.MatchString(s), strings.Contains(s, "rate limit"), strings.Contains(s, "rate_limit"), strings.Contains(s, "too many requests"):
		return ClassRateLimited
	case modelMissing.MatchString(s), strings.Contains(s, "not_found_error"), status404.MatchString(s) && strings.Contains(s, "model"):
		return ClassModelNotFound
	case strings.Contains(s, "quota"), strings.Contains(s, "run out of"), strings.Contains(s, "key limit"), strings.Contains(s, "billing"):
		return ClassQuotaExceeded
	case status5xx.MatchString(s), strings.Contains(s, "unavailable"), strings.Contains(s, "overloaded"), strings.Contains(s, "bad gateway"),
		strings.Contains(s, "connection refused"), strings.Contains(s, "no such host"), strings.Contains(s, "network is unreachable"):
		return ClassUnavailable
	default:
		return ClassError
	}
}
