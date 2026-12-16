package omp

import (
	"errors"
	"strings"
	"testing"
)

// TestRunErrorMessage pins #221: a nonzero omp exit with empty stderr must
// surface the provider error Parse recovered from stdout, not the bare
// process exit error - omp routinely exits 1 with nothing on stderr after a
// terminal provider rejection (e.g. a 403 key-limit error), and the generic
// "exit status 1" hides the real cause and stops omp.Classify from ever
// routing it to a cascade.
func TestRunErrorMessage(t *testing.T) {
	t.Parallel()
	cmdErr := errors.New("exit status 1")

	// Empty stderr, a real parsed provider error: perr wins.
	perr := errors.New("403 Key limit exceeded (total limit)")
	if got, ctx := runErrorMessage("", cmdErr, perr); got != perr.Error() || ctx != "" {
		t.Fatalf("want parsed provider error, got %q / %q", got, ctx)
	}

	// Nonempty stderr no longer hides a parsed cause: it is kept as context.
	if got, ctx := runErrorMessage("  real stderr output  ", cmdErr, perr); got != perr.Error() || ctx != "real stderr output" {
		t.Fatalf("want parsed cause with trimmed stderr context, got %q / %q", got, ctx)
	}

	// Without a parsed cause, stderr is the account.
	if got, ctx := runErrorMessage("  real stderr output  ", cmdErr, ErrNoAssistantText); got != "real stderr output" || ctx != "" {
		t.Fatalf("want trimmed stderr, got %q / %q", got, ctx)
	}

	// No stderr, no perr (e.g. omp produced no stdout at all): fall back to
	// the process exit error rather than a nil-pointer dereference.
	if got, _ := runErrorMessage("", cmdErr, nil); got != cmdErr.Error() {
		t.Fatalf("want cmd error as last resort, got %q", got)
	}

	// A generic no-text/empty-output sentinel carries no provider cause, so a
	// real timeout in cmdErr must win over it - otherwise a killed run is
	// misreported as a parse error and Classify never routes it to `timeout`.
	timeout := errors.New("context deadline exceeded")
	for _, sentinel := range []error{ErrNoAssistantText, ErrEmptyOutput} {
		if got, _ := runErrorMessage("", timeout, sentinel); got != timeout.Error() {
			t.Fatalf("sentinel %v must not mask the timeout, got %q", sentinel, got)
		}
	}
	got, _ := runErrorMessage("", timeout, ErrNoAssistantText)
	if Classify(errors.New(got)) != "timeout" {
		t.Fatal("a timeout behind a no-text sentinel must classify as timeout")
	}
}

// A 429 that omp reported in the stream while also printing a warning on
// stderr must still classify as rate_limited: the warning (here one naming a
// 401 from an MCP server) is kept in the message for the operator but is not
// what the run failed on. Before, any nonempty stderr became the whole error and
// the run classified as a dead-stop `error` (or here `auth`).
func TestRunErrorClassifiesCauseNotStderrWarnings(t *testing.T) {
	t.Parallel()
	stderr := `Warning: MCP server "docs" failed to connect: HTTP 401 unauthorized; its tools are unavailable for this run.
Warning: Session persistence degraded: disk full`
	err := runError(nil, Result{ExitCode: 1}, stderr, errors.New("exit status 1"),
		errors.New(`429 {"type":"error","error":{"type":"rate_limit_error","message":"Number of request tokens has exceeded your per-minute rate limit"}}`))
	if got := Classify(err); got != "rate_limited" {
		t.Fatalf("Classify = %q, want rate_limited (err %v)", got, err)
	}
	msg := err.Error()
	if !strings.HasPrefix(msg, "omp exit 1: 429 ") || !strings.Contains(msg, `MCP server "docs"`) {
		t.Fatalf("message must lead with the cause and keep stderr: %q", msg)
	}
	var re *RunError
	if !errors.As(err, &re) || re.Partial {
		t.Fatalf("want a non-partial *RunError, got %#v", err)
	}

	// With text produced the exit is still reported, marked partial.
	err = runError(nil, Result{ExitCode: 1, Text: "half"}, "", errors.New("exit status 1"), errors.New("Deadline exceeded"))
	if !strings.HasPrefix(err.Error(), "omp exit 1 (partial result kept): Deadline exceeded") {
		t.Fatalf("partial message = %q", err.Error())
	}

	// Secrets are masked in the stderr kept beside the cause too.
	err = runError([]string{"sk-live-abcdef123456"}, Result{ExitCode: 1}, "token sk-live-abcdef123456 leaked", nil, errors.New("503 overloaded"))
	if strings.Contains(err.Error(), "sk-live-abcdef123456") {
		t.Fatalf("secret not redacted: %q", err.Error())
	}
}
