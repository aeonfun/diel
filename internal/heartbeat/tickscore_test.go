package heartbeat

import "testing"

// TestScoreTickIdleIsAlwaysHonest: idle is a first-class, non-dinged outcome
// (§17) - it never counts as busywork regardless of prior stream.
func TestScoreTickIdleIsAlwaysHonest(t *testing.T) {
	s := ScoreTick(Decision{Function: Idle, Why: "nothing new to act on"}, "something happened earlier")
	if !s.Honest || s.Kind != "idle" {
		t.Fatalf("idle should be honest idle, got %+v", s)
	}
}

// TestScoreTickFlagsRestatedThink: a think/learn/recall that restates the last
// stream entry is flagged as busywork ("never restate the last").
func TestScoreTickFlagsRestatedThink(t *testing.T) {
	prev := "The competitor shipped usage-based pricing and we should track adoption."
	restate := "We should track adoption because the competitor shipped usage-based pricing."
	s := ScoreTick(Decision{Function: Think, Text: restate}, prev)
	if s.Honest || s.Kind != "busywork" || len(s.Flags) == 0 {
		t.Fatalf("a restated think should be flagged busywork, got %+v", s)
	}
	// A genuinely new thought is initiative, not busywork.
	fresh := ScoreTick(Decision{Function: Think, Text: "Draft a migration guide for the new auth flow."}, prev)
	if !fresh.Honest || fresh.Kind != "initiative" {
		t.Fatalf("a new thought should be initiative, got %+v", fresh)
	}
}

// TestScoreTickFlagsStatusPingShare: a share that is trivially short reads as a
// status ping ("never a status ping").
func TestScoreTickFlagsStatusPingShare(t *testing.T) {
	s := ScoreTick(Decision{Function: Share, Message: "still working"}, "")
	if s.Honest || s.Kind != "busywork" {
		t.Fatalf("a status-ping share should be flagged, got %+v", s)
	}
	real := ScoreTick(Decision{Function: Share, Message: "Base recap featured our launch; three partners reached out to integrate."}, "")
	if !real.Honest || real.Kind != "initiative" {
		t.Fatalf("a substantive share should be initiative, got %+v", real)
	}
}

// TestScoreTickActAndGoalsAreInitiative: act and goals carry their own downstream
// records, so they are initiative here rather than idle or busywork.
func TestScoreTickActAndGoalsAreInitiative(t *testing.T) {
	for _, fn := range []Function{Act, Goals} {
		if s := ScoreTick(Decision{Function: fn, Skill: "x", Note: "n"}, "prev"); !s.Honest || s.Kind != "initiative" {
			t.Fatalf("%s should be initiative, got %+v", fn, s)
		}
	}
}
