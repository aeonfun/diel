package due

import (
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/skill"
)

func TestParseReactive(t *testing.T) {
	ok := []string{
		"consecutive_fails >= 3",
		"consecutive_fails>3",
		"success_rate < 0.5",
		"last_status = lost",
		"last_status == completed",
	}
	for _, e := range ok {
		if _, err := parseReactive(e); err != nil {
			t.Errorf("parseReactive(%q) unexpected error: %v", e, err)
		}
	}
	bad := []string{
		"consecutive_fails 3",       // no operator
		"unknown_field >= 3",        // bad field
		"consecutive_fails >= high", // non-numeric
		"last_status > lost",        // wrong operator for status
		"",
	}
	for _, e := range bad {
		if _, err := parseReactive(e); err == nil {
			t.Errorf("parseReactive(%q) expected error", e)
		}
	}
}

// TestReactiveEvalFields exercises every eval field the existing tests leave at
// the consecutive_fails path: the success_rate ratio (including its TotalRuns==0
// guard) and the last_status string match. It drives the real parse+eval chain.
func TestReactiveEvalFields(t *testing.T) {
	cases := []struct {
		when  string
		entry ledger.CronEntry
		want  bool
	}{
		{"consecutive_fails >= 3", ledger.CronEntry{ConsecutiveFails: 3}, true},
		{"consecutive_fails >= 3", ledger.CronEntry{ConsecutiveFails: 2}, false},
		// success_rate = TotalSuccess/TotalRuns.
		{"success_rate < 0.5", ledger.CronEntry{TotalRuns: 10, TotalSuccess: 4}, true},
		{"success_rate < 0.5", ledger.CronEntry{TotalRuns: 10, TotalSuccess: 6}, false},
		{"success_rate >= 0.9", ledger.CronEntry{TotalRuns: 10, TotalSuccess: 9}, true},
		// A skill with no runs has an undefined rate and must never fire.
		{"success_rate < 0.5", ledger.CronEntry{TotalRuns: 0, TotalSuccess: 0}, false},
		{"last_status = lost", ledger.CronEntry{LastStatus: "lost"}, true},
		{"last_status = lost", ledger.CronEntry{LastStatus: "completed"}, false},
	}
	for _, c := range cases {
		cond, err := parseReactive(c.when)
		if err != nil {
			t.Fatalf("parseReactive(%q): %v", c.when, err)
		}
		if got := cond.eval(c.entry); got != c.want {
			t.Errorf("%q eval(%+v) = %v, want %v", c.when, c.entry, got, c.want)
		}
	}
}

func TestCmpNumOps(t *testing.T) {
	cases := []struct {
		a    float64
		op   string
		b    float64
		want bool
	}{
		{3, ">=", 3, true}, {2, ">=", 3, false},
		{3, "<=", 3, true}, {4, "<=", 3, false},
		{4, ">", 3, true}, {3, ">", 3, false},
		{2, "<", 3, true}, {3, "<", 3, false},
		{3, "=", 3, true}, {3, "==", 3, true}, {3, "==", 4, false},
		{3, "!=", 3, false}, // unknown op yields false
	}
	for _, c := range cases {
		if got := cmpNum(c.a, c.op, c.b); got != c.want {
			t.Errorf("cmpNum(%v, %q, %v) = %v, want %v", c.a, c.op, c.b, got, c.want)
		}
	}
}

func TestReactiveFiresWhenTargetFails(t *testing.T) {
	cfg := &config.File{Scheduler: config.Scheduler{Timezone: "UTC", CatchUpHours: 12, CircuitFails: 3, CircuitPauseHours: 6}}
	skills := []*skill.Skill{
		{Name: "digest", Enabled: true, Schedule: "0 14 * * *", OnMissed: "catch_up"},
		{Name: "skill-repair", Enabled: true, When: "consecutive_fails >= 3"},
	}
	now := time.Date(2026, 8, 31, 15, 0, 0, 0, time.UTC)
	failed := time.Date(2026, 8, 31, 14, 30, 0, 0, time.UTC)
	state := map[string]ledger.CronEntry{
		"digest": {ConsecutiveFails: 3, LastFailed: &failed, LastStatus: ledger.StatusCompleted},
	}
	got, err := Skills(cfg, skills, state, now)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(got, "skill-repair") {
		t.Fatalf("expected skill-repair to fire, got %v", got)
	}
}

func TestReactiveDoesNotRefireSameEpisode(t *testing.T) {
	cfg := &config.File{Scheduler: config.Scheduler{Timezone: "UTC", CatchUpHours: 12, CircuitFails: 3, CircuitPauseHours: 6}}
	skills := []*skill.Skill{
		{Name: "digest", Enabled: true, Schedule: "0 14 * * *"},
		{Name: "skill-repair", Enabled: true, When: "consecutive_fails >= 3"},
	}
	now := time.Date(2026, 8, 31, 15, 0, 0, 0, time.UTC)
	failed := time.Date(2026, 8, 31, 14, 30, 0, 0, time.UTC)
	dispatched := time.Date(2026, 8, 31, 14, 45, 0, 0, time.UTC) // repair already ran after the failure
	state := map[string]ledger.CronEntry{
		"digest":       {ConsecutiveFails: 3, LastFailed: &failed},
		"skill-repair": {LastDispatch: &dispatched},
	}
	got, err := Skills(cfg, skills, state, now)
	if err != nil {
		t.Fatal(err)
	}
	if contains(got, "skill-repair") {
		t.Fatalf("repair should not refire for an old failure episode, got %v", got)
	}

	// A new failure after the last dispatch re-triggers.
	newFail := time.Date(2026, 8, 31, 14, 50, 0, 0, time.UTC)
	state["digest"] = ledger.CronEntry{ConsecutiveFails: 4, LastFailed: &newFail}
	got, err = Skills(cfg, skills, state, now)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(got, "skill-repair") {
		t.Fatalf("repair should refire for a new failure, got %v", got)
	}
}

func TestReactiveIgnoresHealthyFleet(t *testing.T) {
	cfg := &config.File{Scheduler: config.Scheduler{Timezone: "UTC", CatchUpHours: 12}}
	skills := []*skill.Skill{
		{Name: "digest", Enabled: true, Schedule: "0 14 * * *"},
		{Name: "skill-repair", Enabled: true, When: "consecutive_fails >= 3"},
	}
	now := time.Date(2026, 8, 31, 15, 0, 0, 0, time.UTC)
	ok := time.Date(2026, 8, 31, 14, 30, 0, 0, time.UTC)
	state := map[string]ledger.CronEntry{
		"digest": {ConsecutiveFails: 0, LastSuccess: &ok},
	}
	got, err := Skills(cfg, skills, state, now)
	if err != nil {
		t.Fatal(err)
	}
	if contains(got, "skill-repair") {
		t.Fatalf("repair should stay quiet on a healthy fleet, got %v", got)
	}
}

// TestReactiveBadConditionSkipsSkill: a malformed `when` must not wedge the
// tick. The skill is dropped from the due set (it can never fire), every other
// skill still runs, and ScheduleError reports the misconfiguration for doctor.
func TestReactiveBadConditionSkipsSkill(t *testing.T) {
	cfg := &config.File{Scheduler: config.Scheduler{Timezone: "UTC", CatchUpHours: 12}}
	skills := []*skill.Skill{
		{Name: "skill-repair", Enabled: true, When: "garbage"},
		{Name: "digest", Enabled: true, Schedule: "*/5 * * * *"},
	}
	now := time.Date(2026, 8, 31, 15, 0, 0, 0, time.UTC)
	got, err := Skills(cfg, skills, map[string]ledger.CronEntry{}, now)
	if err != nil {
		t.Fatalf("a bad when must not error the tick: %v", err)
	}
	if contains(got, "skill-repair") {
		t.Fatalf("skill with a malformed when should be skipped, got %v", got)
	}
	if !contains(got, "digest") {
		t.Fatalf("other skills must still run, got %v", got)
	}
	if ScheduleError(skills[0]) == nil {
		t.Fatal("ScheduleError should flag the malformed when")
	}
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}
