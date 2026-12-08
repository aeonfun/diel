package gate

import (
	"strings"
	"testing"
)

const goodBody = `# weekly-competitor-scan

Fetch each competitor's public changelog and pricing page, diff against the last
stored snapshot, and summarize what materially changed for our positioning.

Steps:
- read the tracked competitor list from memory
- fetch each source and normalize it
- diff against the prior snapshot and write a short brief
- store the new snapshot so next week diffs against it

Success: a brief that names only real changes, with a link to each source.`

// TestCrystallizeAcceptsNovelGeneralSkill: a genuinely new, reusable skill body
// passes both checks.
func TestCrystallizeAcceptsNovelGeneralSkill(t *testing.T) {
	reasons := Crystallize("weekly-competitor-scan", goodBody, "run-123", "", []ExistingSkill{
		{Name: "digest", Body: "# digest\nSummarize the day."},
	})
	if len(reasons) != 0 {
		t.Fatalf("expected acceptance, got %v", reasons)
	}
}

// TestCrystallizeRejectsDuplicateName: a name that already exists fails novelty.
func TestCrystallizeRejectsDuplicateName(t *testing.T) {
	reasons := Crystallize("digest", goodBody, "run-1", "", []ExistingSkill{{Name: "digest", Body: "x"}})
	if !hasReason(reasons, "novelty") {
		t.Fatalf("duplicate name should fail novelty: %v", reasons)
	}
}

// TestCrystallizeRejectsNearDuplicateBody: a body nearly identical to an existing
// skill fails novelty even under a different name.
func TestCrystallizeRejectsNearDuplicateBody(t *testing.T) {
	reasons := Crystallize("scan-2", goodBody+"\n", "run-1", "", []ExistingSkill{{Name: "scan-1", Body: goodBody}})
	if !hasReason(reasons, "near-duplicate") {
		t.Fatalf("near-identical body should fail novelty: %v", reasons)
	}
}

// TestCrystallizeRejectsOneOff: a short body, or one that embeds the originating
// run id, fails generalizability.
func TestCrystallizeRejectsOneOff(t *testing.T) {
	if r := Crystallize("stub", "do the thing", "run-1", "", nil); !hasReason(r, "too short") {
		t.Fatalf("short body should fail generalizability: %v", r)
	}
	oneOff := goodBody + "\n\nProduced by run-XYZ."
	if r := Crystallize("scan", oneOff, "run-XYZ", "", nil); !hasReason(r, "one-off") {
		t.Fatalf("body embedding the run id should fail generalizability: %v", r)
	}
}

// TestCrystallizeRejectsDownRatedRun: the single reward record (decision 2) gates
// crystallization - a run the operator rated "down" cannot seed a new skill even
// when it is novel and general.
func TestCrystallizeRejectsDownRatedRun(t *testing.T) {
	if r := Crystallize("weekly-competitor-scan", goodBody, "run-1", "down", nil); !hasReason(r, "rating") {
		t.Fatalf("a down-rated run should fail the rating gate: %v", r)
	}
	// An up rating (or no reaction) leaves the gate open.
	if r := Crystallize("weekly-competitor-scan", goodBody, "run-1", "up", nil); len(r) != 0 {
		t.Fatalf("an up-rated novel skill should pass: %v", r)
	}
}

func hasReason(reasons []string, sub string) bool {
	for _, r := range reasons {
		if strings.Contains(r, sub) {
			return true
		}
	}
	return false
}
