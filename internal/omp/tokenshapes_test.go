package omp

import (
	"strings"
	"testing"
)

// fakeTokens are built at run time so no literal token shape sits in the repo
// for a push-protection scanner to stop on.
func fakeTokens() map[string]string {
	r := func(s string, n int) string { return strings.Repeat(s, n) }
	return map[string]string{
		"github classic": "gh" + "p_" + r("aB3d", 9),
		"github oauth":   "gh" + "o_" + r("Zx9Q", 9),
		"github pat":     "github" + "_pat_" + r("11AB2cd_", 8),
		"openrouter":     "sk-" + "or-v1-" + r("0f1e", 16),
		"anthropic":      "sk-" + "ant-api03-" + r("Ab_9-", 18),
		"openai project": "sk-" + "proj-" + r("Qw3_", 12),
		"aws":            "AK" + "IA" + r("Q7ZB", 4),
		"slack bot":      "xo" + "xb-" + "1234567890-" + r("aZ9", 8),
		"slack webhook":  "https://hooks.slack.com/services/" + "T0" + r("A1", 5) + "/B0" + r("C2", 5) + "/" + r("dE3f", 6),
		"google":         "AI" + "za" + r("Sy9_-", 7),
		"stripe":         "sk" + "_live_" + r("4eC3", 7),
		"telegram":       "123456789:" + "AA" + r("Hx_9", 8) + "z",
		"private key":    "-----BEGIN OPENSSH " + "PRIVATE KEY-----\nb3BlbnNzaA\n-----END OPENSSH " + "PRIVATE KEY-----",
	}
}

// TestRedactKnownTokenShapes: a credential a skill fetched (not one of the
// run's injected values) used to go out raw in the result, the notification,
// the trace and the Langfuse export. Every well-known shape is masked with no
// declared values at all.
func TestRedactKnownTokenShapes(t *testing.T) {
	for name, tok := range fakeTokens() {
		in := "found on the page: " + tok + " (quoted)"
		got := RedactString(nil, in)
		if strings.Contains(got, tok) || !strings.Contains(got, Redacted) {
			t.Errorf("%s: not masked: %q", name, got)
		}
		if !strings.HasPrefix(got, "found on the page: ") || !strings.HasSuffix(got, " (quoted)") {
			t.Errorf("%s: surrounding text changed: %q", name, got)
		}
	}
	for _, plain := range []string{
		"the ghp_ prefix marks a GitHub token",
		"OpenRouter keys start with sk-or-v1-",
		"AKIA is the AWS access key prefix",
		"see https://github.com/aeonfun/aeon-next/pull/12 and sha 0930f80a1b2c3d4e5f60718293a4b5c6d7e8f901",
		"xoxb- tokens come from Slack",
	} {
		if got := RedactString(nil, plain); got != plain {
			t.Errorf("ordinary text changed: %q -> %q", plain, got)
		}
	}
}

// TestRedactJSONLKnownTokens: the omp trace is masked for known shapes even
// when the run injected no credential.
func TestRedactJSONLKnownTokens(t *testing.T) {
	tok := fakeTokens()["openrouter"]
	raw := []byte(`{"type":"tool_execution_end","result":{"content":[{"type":"text","text":"key=` + tok + `"}]}}` + "\n" +
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"` + tok[:20] + `"}}` + "\n" +
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"` + tok[20:] + ` ok"}}` + "\n")
	got := string(RedactJSONL(nil, raw))
	if strings.Contains(got, tok) || strings.Contains(got, tok[20:]) || strings.Contains(got, tok[:20]) {
		t.Fatalf("token kept in trace: %s", got)
	}
}

// TestRedactDeclaredSecretInPieces: a declared secret echoed in two halves
// (${TOKEN:0:12} and ${TOKEN:12}) went out whole across the two pieces.
func TestRedactDeclaredSecretInPieces(t *testing.T) {
	v := "fake" + strings.Repeat("Svc7", 7) + "endX" // 36 bytes, no known shape
	for _, tc := range []struct{ in, gone string }{
		{"first=" + v[:12] + " rest=" + v[12:], v[12:]},
		{"first=" + v[:24] + " rest=" + v[24:], v[:24]},
		{"half=" + v[:18] + ".", v[:18]},
		{"tail=" + v[18:] + ".", v[18:]},
	} {
		got := RedactString([]string{v}, tc.in)
		if strings.Contains(got, tc.gone) {
			t.Errorf("%q -> %q: piece %q kept", tc.in, got, tc.gone)
		}
	}
	// Less than half of the value, or text that only shares a short prefix,
	// is left alone.
	for _, in := range []string{"short=" + v[:12], "fakeSvc7 is a word"} {
		if got := RedactString([]string{v}, in); got != in {
			t.Errorf("%q changed to %q", in, got)
		}
	}
	line := []byte(`{"type":"tool_execution_end","result":{"content":[{"type":"text","text":"a=` + v[:20] + ` b=` + v[20:] + `"}]}}` + "\n")
	if got := string(RedactJSONL([]string{v}, line)); strings.Contains(got, v[:20]) {
		t.Fatalf("piece kept in trace: %s", got)
	}
}
