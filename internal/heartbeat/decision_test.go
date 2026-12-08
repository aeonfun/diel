package heartbeat

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseDecisionHappyPaths(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want Decision
	}{
		{
			name: "bare idle object",
			raw:  `{"function":"idle","why":"nothing new since last tick","next_wake_minutes":60}`,
			want: Decision{Function: Idle, Why: "nothing new since last tick", NextWakeMinutes: 60},
		},
		{
			name: "fenced act with skill and var",
			raw: "here is my call:\n```json\n" +
				`{"function":"act","skill":"digest","var":"since=2026-09-01","why":"3 PRs piled up","next_wake_minutes":30}` +
				"\n```\n",
			want: Decision{Function: Act, Skill: "digest", Var: "since=2026-09-01", Why: "3 PRs piled up", NextWakeMinutes: 30},
		},
		{
			name: "prose on both sides",
			raw:  "I looked at the stream. Decision:\n\n{\"function\":\"goals\",\"note\":\"track the reliability stack landing\",\"why\":\"keeps recurring\"}\n\nThat's it.",
			want: Decision{Function: Goals, Note: "track the reliability stack landing", Why: "keeps recurring"},
		},
		{
			name: "chatty model narrates a non-decision object first",
			raw: `{"reasoning":"weighing act vs idle","considered":["digest","idle"]}` + "\n" +
				`{"function":"idle","why":"quiet, nothing worth spending on"}`,
			want: Decision{Function: Idle, Why: "quiet, nothing worth spending on"},
		},
		{
			name: "braces inside a string value do not end the object",
			raw:  `{"function":"share","message":"deploy uses {curly} in the template","why":"operator asked"}`,
			want: Decision{Function: Share, Message: "deploy uses {curly} in the template", Why: "operator asked"},
		},
		{
			name: "function is normalized for case and whitespace",
			raw:  `{"function":"  Act  ","skill":"changelog","why":"weekly"}`,
			want: Decision{Function: Act, Skill: "changelog", Why: "weekly"},
		},
		{
			name: "negative next wake is clamped to zero",
			raw:  `{"function":"idle","why":"x","next_wake_minutes":-5}`,
			want: Decision{Function: Idle, Why: "x", NextWakeMinutes: 0},
		},
		{
			name: "think with text",
			raw:  `{"function":"think","text":"the CAS work needs a base once #92 lands","why":"advance stream"}`,
			want: Decision{Function: Think, Text: "the CAS work needs a base once #92 lands", Why: "advance stream"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Parse(tc.raw)
			if err != nil {
				t.Fatalf("Parse returned error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("Parse = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestParseDecisionBackstops(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		errWord string // substring the error should mention
	}{
		{"empty output", "", "no JSON object"},
		{"no object at all", "I think I'll just idle this tick, nothing to do.", "no JSON object"},
		{"unbalanced brace", `{"function":"idle","why":"x"`, "no JSON object"},
		{"not json inside braces", `{function: idle, why: x}`, "decision json"},
		{"unknown function", `{"function":"ponder","why":"hmm"}`, "unknown function"},
		{"act without skill", `{"function":"act","why":"do the thing"}`, "act decision needs a skill"},
		{"share without message", `{"function":"share","why":"tell them"}`, "share decision needs a message"},
		{"goals without note or id", `{"function":"goals","why":"some goal"}`, "goals decision needs note or intention_id"},
		{"learn without text", `{"function":"learn","why":"lesson"}`, "learn decision needs text"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Parse(tc.raw)
			if err == nil {
				t.Fatalf("Parse(%q) = %+v, want error", tc.raw, got)
			}
			if got.Function != Idle {
				t.Fatalf("backstop must be idle, got %q", got.Function)
			}
			if !strings.HasPrefix(got.Why, "backstop: ") {
				t.Fatalf("backstop Why should be prefixed, got %q", got.Why)
			}
			if !strings.Contains(err.Error(), tc.errWord) {
				t.Fatalf("error %q should mention %q", err.Error(), tc.errWord)
			}
		})
	}
}

func TestDecisionRejectsInvalidTypedHandoff(t *testing.T) {
	var d Decision
	if err := json.Unmarshal([]byte(`{"function":"act","skill":"feature","handoff":{"type":"epoch.spec","version":0,"payload":{}},"why":"build it"}`), &d); err != nil {
		t.Fatal(err)
	}
	if err := d.validate(); err == nil || !strings.Contains(err.Error(), "handoff version") {
		t.Fatalf("validate error = %v, want handoff version error", err)
	}
}

func TestParseDecisionHandoffIsStrict(t *testing.T) {
	// A monolith handoff goes through the same strict decode as the CLI
	// --handoff flag: an unknown envelope key rejects the act decision (Parse
	// backstops) rather than being dropped.
	raw := `{"function":"act","skill":"feature","handoff":{"type":"epoch.spec","version":1,"payload":{},"verison":2},"why":"build it"}`
	if got, err := Parse(raw); err == nil || got.Function != Idle {
		t.Fatalf("Parse = %+v, %v; want idle backstop", got, err)
	}
	var d Decision
	if err := bindHandoff(raw, &d); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("bindHandoff error = %v, want unknown field", err)
	}
	ok := `{"function":"act","skill":"feature","handoff":{"type":"epoch.spec","version":1,"payload":{"a":1}},"why":"build it"}`
	got, err := Parse(ok)
	if err != nil || got.Handoff.Ref() != "epoch.spec@v1" {
		t.Fatalf("Parse = %+v, %v; want bound handoff", got, err)
	}
}

func TestParseDecisionRecoversAfterInvalidLeadingObject(t *testing.T) {
	// An invalid decision object (act with no skill) followed by a valid one:
	// Parse must skip the first and return the second, not backstop.
	raw := `{"function":"act","why":"missing skill"}` + "\n" +
		`{"function":"recall","text":"we hit this exact ELOOP in the delegate test","why":"relevant now"}`
	got, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse returned error: %v", err)
	}
	want := Decision{Function: Recall, Text: "we hit this exact ELOOP in the delegate test", Why: "relevant now"}
	if got != want {
		t.Fatalf("Parse = %+v, want %+v", got, want)
	}
}

func TestBackstopIsAlwaysValidIdle(t *testing.T) {
	d := Backstop("provider timeout")
	if d.Function != Idle {
		t.Fatalf("Backstop function = %q, want idle", d.Function)
	}
	if err := d.validate(); err != nil {
		t.Fatalf("Backstop decision must validate, got %v", err)
	}
	if !strings.Contains(d.Why, "provider timeout") {
		t.Fatalf("Backstop should carry the reason, got %q", d.Why)
	}
}
