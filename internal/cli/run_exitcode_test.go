package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// A hand run's exit code: a cyber refusal or any other policy skip exits 0 (the
// record carries the reason), so a dispatched security skill the filter refused
// goes green; a runtime skip and a real failure exit 1; an interrupt wins.
func TestRunExitCode(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	no := false
	skip := func(errText string) *ledger.Record {
		return &ledger.Record{Status: ledger.StatusCompleted, SkillSuccess: &no, Error: errText}
	}
	cases := []struct {
		name    string
		rec     *ledger.Record
		ctxErr  error
		err     error
		want    int
		wantMsg string
	}{
		{"cyber refusal", skip("provider refused: omp exit 1: Refusal (cyber): violative"), nil, errors.New("omp exit 1: Refusal (cyber): violative"), 0, "provider refused: omp exit 1: Refusal (cyber): violative"},
		{"provider limited", skip("provider limited: 429"), nil, errors.New("429"), 0, "provider limited: 429"},
		{"no credential fails a hand run", skip("provider auth: No API key found for openrouter"), nil, errors.New("No API key found for openrouter"), 1, "provider auth: No API key found for openrouter"},
		{"usage gate", skip("usage gate: over budget"), nil, nil, 0, "usage gate: over budget"},
		{"runtime skip still fails a hand run", skip("runtime: pinned to local"), nil, nil, 1, "runtime: pinned to local"},
		{"real failure", skip("omp exit 1: boom"), nil, errors.New("omp exit 1: boom"), 1, ""},
		{"interrupt wins", skip("provider refused: x"), errors.New("context canceled"), nil, exitInterrupted, ""},
		{"clean success", &ledger.Record{Status: ledger.StatusCompleted}, nil, nil, 0, ""},
	}
	for _, c := range cases {
		code, msg := runExitCode(c.rec, c.ctxErr, c.err)
		if code != c.want || msg != c.wantMsg {
			t.Errorf("%s: (%d, %q), want (%d, %q)", c.name, code, msg, c.want, c.wantMsg)
		}
	}
}

// On Actions a dispatched runtime = "local" skill is recorded as a skip and the
// job stays green, with a warning annotation naming why it did not run.
func TestRunExitCodeRuntimeSkipOnActions(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	no := false
	rec := &ledger.Record{Skill: "brew-health", Status: ledger.StatusCompleted, SkillSuccess: &no, Error: "runtime: skill is local-only"}
	code, msg := runExitCode(rec, nil, nil)
	if code != 0 || !strings.HasPrefix(msg, "::warning title=brew-health not run here::runtime: skill is local-only") {
		t.Fatalf("(%d, %q), want 0 and a warning annotation", code, msg)
	}
	fail := &ledger.Record{Skill: "x", Status: ledger.StatusCompleted, SkillSuccess: &no, Error: "omp exit 1: boom"}
	if code, _ := runExitCode(fail, nil, errors.New("omp exit 1: boom")); code != 1 {
		t.Fatalf("a real failure on Actions must stay red, got %d", code)
	}
}
