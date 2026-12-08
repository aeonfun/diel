// Package rise ranks candidate work items before any is run, so the scheduler
// spends its budget on the highest-leverage work rather than whatever fired next.
// It is the pre-selection counterpart to internal/score, which grades a run after
// the fact: rise decides what is worth doing, score judges how well it was done.
//
// The model is borrowed from browser-use/agency's RISE: four equally-weighted
// components, each 0-25, summing to a 0-100 total. Impact is the half that decides
// whether an item is worth a human's attention, so it is surfaced on its own as a
// 0-10 "impact points" figure and is the primary sort key.
package rise

import (
	"sort"
	"strings"
	"time"
)

// Max is the ceiling for each component; the total ceiling is 4*Max = 100.
const Max = 25

// Score is one RISE assessment. Reach is audience/blast radius, Impact is effect
// magnitude, StrategicFit is alignment with STRATEGY.md, Ease is inverse
// difficulty (higher = easier). Each is clamped to [0, Max] by Clamp.
type Score struct {
	Reach        int `json:"reach"`
	Impact       int `json:"impact"`
	StrategicFit int `json:"strategic_fit"`
	Ease         int `json:"ease"`
}

// Clamp returns the score with every component forced into [0, Max], so an
// out-of-range value from a model or a legacy file cannot skew ranking.
func (s Score) Clamp() Score {
	return Score{
		Reach:        clamp(s.Reach),
		Impact:       clamp(s.Impact),
		StrategicFit: clamp(s.StrategicFit),
		Ease:         clamp(s.Ease),
	}
}

func clamp(v int) int {
	if v < 0 {
		return 0
	}
	if v > Max {
		return Max
	}
	return v
}

// Total is the 0-100 RISE sum over clamped components.
func (s Score) Total() int {
	c := s.Clamp()
	return c.Reach + c.Impact + c.StrategicFit + c.Ease
}

// ImpactPoints projects Impact (0-25) onto the 0-10 scale agency puts on the
// card, via round(impact / 2.5). It is the single number a human reads to decide
// whether an item is worth a click, and the primary ranking key.
func (s Score) ImpactPoints() int {
	// round(impact/2.5) == round(impact*2/5); integer-round by adding half the
	// divisor before the truncating divide, avoiding float rounding surprises.
	return (clamp(s.Impact)*2 + 2) / 5
}

// Candidate is one unit of proposed work awaiting a run: an id, a short human
// title, its RISE score, and when it was created (the recency tiebreaker). Skill
// is the skill that would execute it; Var is the request passed to that skill.
type Candidate struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Skill     string    `json:"skill,omitempty"`
	Var       string    `json:"var,omitempty"`
	Score     Score     `json:"score"`
	CreatedAt time.Time `json:"created_at"`
}

// Rank orders candidates highest-value first with agency's tiebreak cascade:
// impact points descending, then full RISE total descending, then recency (newer
// CreatedAt first, id as the final stable tiebreak). It sorts a copy; the input
// slice is not mutated.
func Rank(in []Candidate) []Candidate {
	out := make([]Candidate, len(in))
	copy(out, in)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if ap, bp := a.Score.ImpactPoints(), b.Score.ImpactPoints(); ap != bp {
			return ap > bp
		}
		if at, bt := a.Score.Total(), b.Score.Total(); at != bt {
			return at > bt
		}
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.After(b.CreatedAt)
		}
		return strings.Compare(a.ID, b.ID) > 0
	})
	return out
}

// Top returns the n highest-ranked candidates (all of them when n <= 0 or n
// exceeds the count), so a caller can take the best few without re-sorting.
func Top(in []Candidate, n int) []Candidate {
	ranked := Rank(in)
	if n <= 0 || n >= len(ranked) {
		return ranked
	}
	return ranked[:n]
}
