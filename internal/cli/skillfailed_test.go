package cli

import (
	"testing"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// A run that was skipped on purpose is recorded with skill_success=false but
// its skill body did not fail: skillFailed must not count it, so a tick that
// only skips does not turn the scheduled job red. A "provider limited:" run is
// not counted here either, but runner.Run returns its error, so the caller
// still exits 1 for it.
func TestSkillFailedIgnoresPolicySkips(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name string
		rec  *ledger.Record
		want bool
	}{
		{"no record", nil, false},
		{"undecided", &ledger.Record{}, false},
		{"succeeded", &ledger.Record{SkillSuccess: &yes}, false},
		{"failed", &ledger.Record{SkillSuccess: &no, Error: "omp exit 1: boom"}, true},
		{"failed with no message", &ledger.Record{SkillSuccess: &no}, true},
		{"a skill whose error merely mentions a skip", &ledger.Record{SkillSuccess: &no, Error: "the helper said: usage gate: blocked"}, true},
		{"usage gate", &ledger.Record{SkillSuccess: &no, Error: "usage gate: 91% used, target 80% reserve 10%"}, false},
		{"spend cap", &ledger.Record{SkillSuccess: &no, Error: "spend cap: today $5.0000 >= daily cap $5.00"}, false},
		{"score gate", &ledger.Record{SkillSuccess: &no, Error: "score gate: digest last score 2 < 3"}, false},
		{"maintenance disabled", &ledger.Record{SkillSuccess: &no, Error: "maintenance disabled"}, false},
		{"provider paused", &ledger.Record{SkillSuccess: &no, Error: "provider paused: anthropic is rate_limited until 2026-10-04 12:43 UTC"}, false},
		{"skill skip", &ledger.Record{SkillSuccess: &no, Error: "skill skip: wrote only its declared skip state (memory/vuln-skipped.json): required tool work not done"}, false},
		// Not a skill failure, but the run's own error still fails the tick.
		{"provider limited", &ledger.Record{SkillSuccess: &no, Error: "provider limited: 429 rate limit"}, false},
	}
	for _, c := range cases {
		if got := skillFailed(c.rec); got != c.want {
			t.Errorf("%s: skillFailed = %v, want %v", c.name, got, c.want)
		}
	}
}
