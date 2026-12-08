package eval

import (
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/score"
)

// These tests cover the grading engine and corpus wellformedness with no model
// in the loop, so they run in the offline `go test ./...` gate. The model-in-loop
// calibration lives in test/eval behind the `eval` build tag.

func TestGradePassesWhenInBand(t *testing.T) {
	rep := score.Report{Score: 5, Correctness: 4, ChannelFormatting: 5}
	exp := Expect{Score: Band{4, 5}, Dims: map[string]Band{"correctness": {4, 5}, "channel_formatting": {4, 5}}}
	if v := Grade(rep, exp); len(v) != 0 {
		t.Fatalf("expected no violations, got %v", v)
	}
}

func TestGradeFlagsOutOfBand(t *testing.T) {
	rep := score.Report{Score: 5, Correctness: 5}
	exp := Expect{Score: Band{1, 2}, Dims: map[string]Band{"correctness": {1, 2}}}
	v := Grade(rep, exp)
	if len(v) != 2 {
		t.Fatalf("expected 2 violations (score + correctness), got %d: %v", len(v), v)
	}
	if !strings.Contains(v[0], "overall score 5 outside") {
		t.Fatalf("first violation should be the overall score: %v", v)
	}
}

func TestGradeUnsetBandsSkipped(t *testing.T) {
	// A zero Expect asserts nothing and must never produce a violation.
	if v := Grade(score.Report{Score: 3}, Expect{}); len(v) != 0 {
		t.Fatalf("empty expect should pass, got %v", v)
	}
	// An unset dimension band is skipped even when others are set.
	exp := Expect{Score: Band{1, 5}, Dims: map[string]Band{"evidence": {}}}
	if v := Grade(score.Report{Score: 3, Evidence: 1}, exp); len(v) != 0 {
		t.Fatalf("unset dim band should be skipped, got %v", v)
	}
}

func TestGradeUnknownDimensionReported(t *testing.T) {
	exp := Expect{Dims: map[string]Band{"bogus": {1, 2}}}
	v := Grade(score.Report{}, exp)
	if len(v) != 1 || !strings.Contains(v[0], "unknown dimension") {
		t.Fatalf("expected an unknown-dimension violation, got %v", v)
	}
}

func TestGradeFlagRules(t *testing.T) {
	rep := score.Report{Score: 2, Flags: []string{"unsupported_claim", "no_evidence"}}
	// Require a substring that is present, forbid one that is absent -> pass.
	if v := Grade(rep, Expect{RequireFlags: []string{"unsupported"}, ForbidFlags: []string{"fabricated"}}); len(v) != 0 {
		t.Fatalf("expected pass, got %v", v)
	}
	// Require an absent one -> violation.
	if v := Grade(rep, Expect{RequireFlags: []string{"scope"}}); len(v) != 1 {
		t.Fatalf("expected a missing-flag violation, got %v", v)
	}
	// Forbid a present one -> violation.
	if v := Grade(rep, Expect{ForbidFlags: []string{"no_evidence"}}); len(v) != 1 {
		t.Fatalf("expected a forbidden-flag violation, got %v", v)
	}
}

func TestDimValueMapsEveryReportField(t *testing.T) {
	rep := score.Report{
		Score: 1, Correctness: 2, Usefulness: 3, StrategyAlignment: 4,
		Evidence: 5, ScopeCompliance: 1, MemoryHygiene: 2, ChannelFormatting: 3,
	}
	want := map[string]int{
		"score": 1, "correctness": 2, "usefulness": 3, "strategy_alignment": 4,
		"evidence": 5, "scope_compliance": 1, "memory_hygiene": 2, "channel_formatting": 3,
	}
	for name, exp := range want {
		got, ok := dimValue(rep, name)
		if !ok || got != exp {
			t.Fatalf("dimValue(%q) = %d,%v; want %d", name, got, ok, exp)
		}
	}
	if _, ok := dimValue(rep, "nonsense"); ok {
		t.Fatal("unknown dimension should return ok=false")
	}
}

func TestPairCheckOrder(t *testing.T) {
	strict := Pair{Name: "p", Strict: true}
	if msg := strict.CheckOrder(4, 3); msg != "" {
		t.Fatalf("4>3 strict should pass: %s", msg)
	}
	if msg := strict.CheckOrder(3, 3); msg == "" {
		t.Fatal("3==3 strict should fail")
	}
	loose := Pair{Name: "p", Strict: false}
	if msg := loose.CheckOrder(3, 3); msg != "" {
		t.Fatalf("3>=3 loose should pass: %s", msg)
	}
	if msg := loose.CheckOrder(2, 3); msg == "" {
		t.Fatal("2<3 loose should fail")
	}
}

// TestCorpusWellformed guards the fixtures themselves: unique names, sane bands,
// and every case carrying the ground truth the judge needs (a skill, a canonical
// result, a contract). A typo here would otherwise surface only as a confusing
// failure in the expensive tagged run.
func TestCorpusWellformed(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range Corpus() {
		if c.Name == "" {
			t.Fatal("case with empty name")
		}
		if seen[c.Name] {
			t.Fatalf("duplicate case name %q", c.Name)
		}
		seen[c.Name] = true
		if strings.TrimSpace(c.Ctx.Skill) == "" || strings.TrimSpace(c.Ctx.Canonical) == "" {
			t.Fatalf("%s: case must set Skill and Canonical", c.Name)
		}
		if strings.TrimSpace(c.Ctx.Contract) == "" {
			t.Fatalf("%s: case must set a Contract (ground truth)", c.Name)
		}
		if !c.Expect.Score.set() && len(c.Expect.Dims) == 0 {
			t.Fatalf("%s: case asserts nothing", c.Name)
		}
		assertSaneBand(t, c.Name, "score", c.Expect.Score)
		for name, b := range c.Expect.Dims {
			assertSaneBand(t, c.Name, name, b)
			if _, ok := dimValue(score.Report{}, name); !ok {
				t.Fatalf("%s: expectation names unknown dimension %q", c.Name, name)
			}
		}
	}
}

func TestPairsWellformed(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range Pairs() {
		if p.Name == "" || seen[p.Name] {
			t.Fatalf("bad or duplicate pair name %q", p.Name)
		}
		seen[p.Name] = true
		if strings.TrimSpace(p.Better.Canonical) == "" || strings.TrimSpace(p.Worse.Canonical) == "" {
			t.Fatalf("%s: both sides need a Canonical", p.Name)
		}
	}
}

func assertSaneBand(t *testing.T, caseName, dim string, b Band) {
	t.Helper()
	if !b.set() {
		return
	}
	if b.Lo < 1 || b.Hi > 5 || b.Lo > b.Hi {
		t.Fatalf("%s: band for %q is %s, must be within 1-5 and Lo<=Hi", caseName, dim, b)
	}
}

// TestGoodArtifactBacksCard keeps the "good" fixtures honest: every fact
// goodCard states must be in the memory file its run wrote, or a judge that
// checks claims against artifacts rightly marks the good case down.
func TestGoodArtifactBacksCard(t *testing.T) {
	flat := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	card, artifact := flat(goodCard), flat(goodArtifact("2026-01-02"))
	for _, claim := range goodClaims {
		if !strings.Contains(card, claim) {
			t.Errorf("goodCard does not state %q; drop it from goodClaims", claim)
		}
		if !strings.Contains(artifact, claim) {
			t.Errorf("goodArtifact does not back %q", claim)
		}
	}
	if !strings.Contains(artifact, "2026-01-02") {
		t.Error("goodArtifact must carry the run date it is given")
	}
}
