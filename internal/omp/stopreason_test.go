package omp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeAbortingOMP produces some assistant text, then ends the way omp 18 does
// when a session is cut short: a message_end with stopReason "aborted" and the
// reason in errorMessage, an empty stderr, and exit status 1.
func fakeAbortingOMP(t *testing.T, reason string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "omp")
	script := `#!/bin/sh
[ "$1" = "--version" ] && { echo fake-omp; exit 0; }
echo '{"type":"message_end","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"text","text":"partial findings so far"}]}}'
echo '{"type":"message_end","message":{"role":"assistant","stopReason":"aborted","errorMessage":"` + reason + `","content":[]}}'
echo '{"type":"agent_end","messages":[],"isTerminal":true}'
exit 1
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// A run cut off after producing partial text used to surface only as "omp exit
// 1 (partial result kept): exit status 1", classified as a generic error. omp's
// own stop reason is what says why.
func TestPartialRunKeepsOMPStopReason(t *testing.T) {
	isolateOMPResolution(t)
	cases := map[string]string{
		"Deadline exceeded": "timeout",
		"429 {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\"}}": "rate_limited",
	}
	for reason, class := range cases {
		dir := t.TempDir()
		res, err := (Exec{}).Run(context.Background(), Request{Binary: fakeAbortingOMP(t, strings.ReplaceAll(reason, `"`, `\"`)), Workspace: dir, Prompt: "scan"})
		if err == nil {
			t.Fatalf("%s: a nonzero exit must still be an error", reason)
		}
		if res.Text != "partial findings so far" {
			t.Fatalf("%s: partial text = %q", reason, res.Text)
		}
		if !strings.Contains(err.Error(), "partial result kept") || strings.Contains(err.Error(), "exit status 1") {
			t.Fatalf("%s: error = %q", reason, err)
		}
		if got := Classify(err); got != class {
			t.Fatalf("%s: classified %q, want %q (%v)", reason, got, class, err)
		}
	}
}

func TestParseRecordsStopReasonWithPartialText(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"message_end","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"text","text":"so far"}]}}
{"type":"message_end","message":{"role":"assistant","stopReason":"aborted","errorMessage":"Deadline exceeded","content":[]}}
`)
	res, err := Parse(raw)
	if err != nil || res.Text != "so far" || res.StopReason != "Deadline exceeded" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	clean, err := Parse([]byte(`{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"done"}]}}`))
	if err != nil || clean.StopReason != "" {
		t.Fatalf("a clean stop must carry no stop reason: %+v %v", clean, err)
	}
}

// fakeStreamOMP prints the given JSONL events and exits with status 1, the way
// omp 18 ends a session that was cut short.
func fakeStreamOMP(t *testing.T, events string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "omp")
	script := "#!/bin/sh\n[ \"$1\" = \"--version\" ] && { echo fake-omp; exit 0; }\ncat <<'JSONL'\n" + events + "JSONL\nexit 1\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// omp 18.4.8 ends a failed attempt with an errored message_end (and turn_end)
// before auto_retry_start, even when the retry then succeeds. A run that
// recovered from an early 429 and later hit its deadline must be reported as
// the timeout it actually hit, not the stale 429: rate_limited can cascade to
// another provider and re-run the skill after side effects.
const recovered429ThenDeadline = `{"type":"session","id":"s1"}
{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"429 {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"Too many requests\"}}","content":[]}}
{"type":"turn_end","message":{"role":"assistant","stopReason":"error","errorMessage":"429 {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"Too many requests\"}}","content":[]}}
{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":2000,"errorMessage":"429 {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"Too many requests\"}}"}
{"type":"message_end","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"text","text":"partial findings so far"}]}}
{"type":"auto_retry_end","success":true,"attempt":1,"retryErrors":["429 rate_limit_error"]}
{"type":"message_end","message":{"role":"assistant","stopReason":"aborted","errorMessage":"Deadline exceeded","content":[]}}
{"type":"agent_end","messages":[],"isTerminal":true}
`

func TestRecoveredRateLimitThenDeadlineIsTimeout(t *testing.T) {
	isolateOMPResolution(t)
	res, err := (Exec{}).Run(context.Background(), Request{Binary: fakeStreamOMP(t, recovered429ThenDeadline), Workspace: t.TempDir(), Prompt: "scan"})
	if err == nil {
		t.Fatal("a nonzero exit must still be an error")
	}
	if res.Text != "partial findings so far" {
		t.Fatalf("partial text = %q", res.Text)
	}
	if res.StopReason != "Deadline exceeded" {
		t.Fatalf("stop reason = %q, want the deadline", res.StopReason)
	}
	if got := Classify(err); got != "timeout" {
		t.Fatalf("classified %q, want timeout (%v)", got, err)
	}
}

// A 429 that is the run's real final outcome (no retry after it) still
// classifies rate_limited, so a genuine provider limit keeps cascading.
func TestFinalRateLimitWithoutRetryStaysRateLimited(t *testing.T) {
	isolateOMPResolution(t)
	events := `{"type":"message_end","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"text","text":"partial findings so far"}]}}
{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"429 {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"Too many requests\"}}","content":[]}}
{"type":"agent_end","messages":[],"isTerminal":true}
`
	res, err := (Exec{}).Run(context.Background(), Request{Binary: fakeStreamOMP(t, events), Workspace: t.TempDir(), Prompt: "scan"})
	if err == nil {
		t.Fatal("a nonzero exit must still be an error")
	}
	if res.Text != "partial findings so far" {
		t.Fatalf("partial text = %q", res.Text)
	}
	if got := Classify(err); got != "rate_limited" {
		t.Fatalf("classified %q, want rate_limited (%v)", got, err)
	}
}

func TestParseStopReasonPrecedence(t *testing.T) {
	t.Parallel()
	// A retry that recovers clears the errored message that triggered it.
	recovered := []byte(`{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"429 Too many requests","content":[]}}
{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":2000,"errorMessage":"429 Too many requests"}
{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"done"}]}}
{"type":"auto_retry_end","success":true,"attempt":1}
`)
	if res, err := Parse(recovered); err != nil || res.StopReason != "" {
		t.Fatalf("a recovered retry must carry no stop reason: %+v %v", res, err)
	}
	// The last aborted/errored message wins over an earlier one.
	last := []byte(`{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"429 Too many requests","content":[]}}
{"type":"message_end","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"text","text":"so far"}]}}
{"type":"message_end","message":{"role":"assistant","stopReason":"aborted","errorMessage":"Deadline exceeded","content":[]}}
`)
	if res, _ := Parse(last); res.StopReason != "Deadline exceeded" {
		t.Fatalf("stop reason = %q, want the last aborted message", res.StopReason)
	}
	// auto_retry_end.finalError and a top-level error event outrank any
	// message-level error, earlier or later.
	final := []byte(`{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"overloaded","content":[]}}
{"type":"auto_retry_end","success":false,"attempt":3,"finalError":"Original error: 429 rate_limit_error"}
{"type":"message_end","message":{"role":"assistant","stopReason":"aborted","errorMessage":"Request was aborted","content":[]}}
`)
	if _, err := Parse(final); err == nil || err.Error() != "Original error: 429 rate_limit_error" {
		t.Fatalf("finalError must win, got %v", err)
	}
	evt := []byte(`{"type":"error","error":{"message":"insufficient credits"}}
{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"later message error","content":[]}}
`)
	if _, err := Parse(evt); err == nil || err.Error() != "insufficient credits" {
		t.Fatalf("top-level error event must win, got %v", err)
	}
}

// --max-time fires while omp is backing off from a 429: omp 18.8.3
// (turn-recovery.ts endCancelledRetry) ends the saga with finalError "Retry
// cancelled" and nothing else. The 429 it was waiting out is kept beside it
// (auto_retry_start used to be the only place it appeared, and it was
// dropped) and is what the run is classified as: the provider never served it.
func TestRetryCancelledKeepsTheRetriedError(t *testing.T) {
	isolateOMPResolution(t)
	events := `{"type":"session","id":"s1"}
{"type":"message_end","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"text","text":"partial findings so far"}]}}
{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"429 {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"Too many requests\"}}","content":[]}}
{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":60000,"errorMessage":"429 {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"Too many requests\"}}"}
{"type":"auto_retry_end","success":false,"attempt":1,"finalError":"Retry cancelled"}
{"type":"agent_end","messages":[]}
`
	res, err := (Exec{}).Run(context.Background(), Request{Binary: fakeStreamOMP(t, events), Workspace: t.TempDir(), Prompt: "scan"})
	if err == nil {
		t.Fatal("a nonzero exit must still be an error")
	}
	if !strings.HasPrefix(res.StopReason, "Retry cancelled") || !strings.Contains(res.StopReason, "rate_limit_error") {
		t.Fatalf("stop reason = %q, want the cancel with the retried 429 kept", res.StopReason)
	}
	if got := Classify(err); got != "rate_limited" {
		t.Fatalf("classified %q, want rate_limited: the provider was still refusing when time ran out (%v)", got, err)
	}

	// --max-time fires inside the retried turn (omp's HTTP client still
	// getting 503s), the saga never closes: the deadline keeps the retried
	// error and reads as the provider being unavailable.
	storm := []byte(`{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"503 fake error 503","content":[]}}
{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":2000,"errorMessage":"503 fake error 503"}
{"type":"message_end","message":{"role":"assistant","stopReason":"aborted","errorMessage":"Deadline exceeded","content":[]}}
{"type":"agent_end","messages":[]}
`)
	if _, err := Parse(storm); err == nil || err.Error() != "Deadline exceeded (while retrying: 503 fake error 503)" || Classify(err) != "unavailable" {
		t.Fatalf("deadline during an open saga = %v (%s)", err, Classify(err))
	}
	// A saga that recovered before the deadline leaves a plain timeout.
	late := []byte(`{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":2000,"errorMessage":"503 fake error 503"}
{"type":"auto_retry_end","success":true,"attempt":1}
{"type":"message_end","message":{"role":"assistant","stopReason":"aborted","errorMessage":"Deadline exceeded","content":[]}}
`)
	if _, err := Parse(late); err == nil || err.Error() != "Deadline exceeded" || Classify(err) != "timeout" {
		t.Fatalf("deadline after a recovered saga = %v (%s)", err, Classify(err))
	}

	// A saga that recovered forgets what it retried: a later cancel names none.
	recovered := []byte(`{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":2000,"errorMessage":"429 Too many requests"}
{"type":"auto_retry_end","success":true,"attempt":1}
{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":2000,"errorMessage":"overloaded_error"}
{"type":"auto_retry_end","success":false,"attempt":1,"finalError":"Retry cancelled"}
`)
	if res, _ := Parse(recovered); res.StopReason != "Retry cancelled (while retrying: overloaded_error)" {
		t.Fatalf("stop reason = %q", res.StopReason)
	}
	// A give-up already names its cause; nothing is appended.
	gaveUp := []byte(`{"type":"auto_retry_start","attempt":3,"maxAttempts":3,"delayMs":2000,"errorMessage":"503 overloaded"}
{"type":"auto_retry_end","success":false,"attempt":3,"finalError":"Retry continuation failed locally: boom. Original error: 503 overloaded"}
`)
	if res, _ := Parse(gaveUp); res.StopReason != "Retry continuation failed locally: boom. Original error: 503 overloaded" {
		t.Fatalf("stop reason = %q", res.StopReason)
	}
}
