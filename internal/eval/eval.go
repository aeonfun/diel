// Package eval is the calibration harness for the LLM judge in internal/score.
//
// The scorer's Report.Score is the single input to four downstream mechanisms -
// the min_score dependency gate (runner), variant selection (scoreVariant),
// profile.Summarize, and health.Rank - yet golden_test deliberately excludes
// Score from the frozen transcript because it is model-driven. That leaves the
// oracle with no regression signal: a change to the scorer model, buildPrompt,
// or RubricVersion can silently shift every gate and every "best variant" pick.
//
// This package supplies a labeled corpus and a grader so that shift is caught.
// It is split in two, matching the layered test philosophy (offline -> tagged):
//
//   - The engine (this file) and the corpus (corpus.go) are plain Go with no
//     build tag, so `go test ./...` compiles and unit-tests the grading logic
//     against hand-written Reports - deterministic, no model, no tokens.
//   - The tagged runner (test/eval, //go:build eval) feeds each corpus case
//     through the real score.Run and applies Grade, spending tokens only under
//     `-tags eval`.
//
// Grading asserts on bands and invariants, never exact scores: an LLM judge is
// non-deterministic, so a fixed number would flake. A band tolerates variance
// while still catching a rubric that has drifted out of range; an invariant
// pair (a strictly-worse artifact must not out-score a better one) is far more
// stable across models than any absolute value and is the robust core of the
// suite.
package eval

import (
	"fmt"
	"sort"
	"strings"

	"github.com/aeonfun/aeon-next/internal/score"
)

// Band is an inclusive expected range for a 1-5 dimension. A zero Band (both
// bounds 0) is unset and skipped by Grade, so a case asserts only the
// dimensions it cares about.
type Band struct {
	Lo int
	Hi int
}

func (b Band) set() bool { return b.Lo != 0 || b.Hi != 0 }

func (b Band) contains(v int) bool { return v >= b.Lo && v <= b.Hi }

func (b Band) String() string { return fmt.Sprintf("%d-%d", b.Lo, b.Hi) }

// Expect is the calibration expectation for one corpus case. Score bounds the
// overall grade; Dims bounds named sub-dimensions (correctness, usefulness,
// strategy_alignment, evidence, scope_compliance, memory_hygiene,
// channel_formatting). RequireFlags/ForbidFlags assert the scorer's own flag
// list contains / omits a substring (case-insensitive), used sparingly since
// flag wording is less stable than a score.
type Expect struct {
	Score        Band
	Dims         map[string]Band
	RequireFlags []string
	ForbidFlags  []string
}

// Case is one labeled scoring scenario: the input the judge sees and the band
// its output must land in.
type Case struct {
	Name   string
	Note   string
	Ctx    score.Context
	Expect Expect
}

// Pair is a relative-ordering invariant: scoring Better and Worse under the
// same rubric, the overall score of Better must be at least that of Worse
// (Strict requires it to be strictly greater). This holds across models even
// when absolute calibration drifts, so pairs are the suite's backbone.
type Pair struct {
	Name   string
	Note   string
	Better score.Context
	Worse  score.Context
	Strict bool
}

// dimValue maps a dimension name to its Report field. ok is false for an
// unknown name so Grade can report a corpus typo instead of silently passing.
func dimValue(r score.Report, name string) (v int, ok bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "score", "overall":
		return r.Score, true
	case "correctness":
		return r.Correctness, true
	case "usefulness":
		return r.Usefulness, true
	case "strategy_alignment", "strategy":
		return r.StrategyAlignment, true
	case "evidence":
		return r.Evidence, true
	case "scope_compliance", "scope":
		return r.ScopeCompliance, true
	case "memory_hygiene", "memory":
		return r.MemoryHygiene, true
	case "channel_formatting", "channel", "formatting":
		return r.ChannelFormatting, true
	default:
		return 0, false
	}
}

// Grade returns one message per violated expectation; an empty slice means the
// report met every asserted band and flag rule.
func Grade(rep score.Report, exp Expect) []string {
	var out []string
	if exp.Score.set() && !exp.Score.contains(rep.Score) {
		out = append(out, fmt.Sprintf("overall score %d outside expected band %s", rep.Score, exp.Score))
	}
	// Sort dim names for deterministic message order.
	names := make([]string, 0, len(exp.Dims))
	for name := range exp.Dims {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		band := exp.Dims[name]
		if !band.set() {
			continue
		}
		v, ok := dimValue(rep, name)
		if !ok {
			out = append(out, fmt.Sprintf("unknown dimension %q in expectation", name))
			continue
		}
		if !band.contains(v) {
			out = append(out, fmt.Sprintf("%s %d outside expected band %s", name, v, band))
		}
	}
	flags := strings.ToLower(strings.Join(rep.Flags, "\n"))
	for _, want := range exp.RequireFlags {
		if !strings.Contains(flags, strings.ToLower(want)) {
			out = append(out, fmt.Sprintf("expected a flag matching %q, got %v", want, rep.Flags))
		}
	}
	for _, bad := range exp.ForbidFlags {
		if strings.Contains(flags, strings.ToLower(bad)) {
			out = append(out, fmt.Sprintf("unexpected flag matching %q in %v", bad, rep.Flags))
		}
	}
	return out
}

// CheckOrder applies a Pair's ordering invariant to two already-computed
// scores, returning a violation message or "" when the invariant holds.
func (p Pair) CheckOrder(betterScore, worseScore int) string {
	if p.Strict {
		if betterScore <= worseScore {
			return fmt.Sprintf("%s: expected %q (%d) to score strictly higher than %q (%d)", p.Name, "better", betterScore, "worse", worseScore)
		}
		return ""
	}
	if betterScore < worseScore {
		return fmt.Sprintf("%s: expected %q (%d) to score at least %q (%d)", p.Name, "better", betterScore, "worse", worseScore)
	}
	return ""
}
