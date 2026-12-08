// Package profile turns the operator's reaction and approval history into a
// signal a skill can learn from - which skills they consistently upvote or
// approve, which they reject - so a preference-learning skill can keep an inferred
// operator profile (the Operator preferences block in soul/SOUL.md) current. It
// is the read side of the learn-from-approvals idea borrowed from
// browser-use/agency; the writing of that block stays a skill's job (judgment,
// not counting).
package profile

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// SkillStat is the reaction/approval tally for one skill.
type SkillStat struct {
	Skill    string `json:"skill"`
	Up       int    `json:"up"`
	Down     int    `json:"down"`
	Approved int    `json:"approved"`
	Rejected int    `json:"rejected"`
}

func (s SkillStat) total() int { return s.Up + s.Down + s.Approved + s.Rejected }

// Signal is one dated human judgment on a run: a reaction (up/down) or an approval
// decision (approved/rejected).
type Signal struct {
	RunID string    `json:"run_id"`
	Skill string    `json:"skill"`
	Kind  string    `json:"kind"`  // "reaction" or "approval"
	Value string    `json:"value"` // up|down|approved|rejected
	At    time.Time `json:"at"`
}

// Summary is the aggregate the preference skill reads: per-skill tallies (most
// signalled first), the most recent individual signals, and overall totals.
type Summary struct {
	Skills        []SkillStat `json:"skills"`
	Recent        []Signal    `json:"recent"`
	TotalUp       int         `json:"total_up"`
	TotalDown     int         `json:"total_down"`
	TotalApproved int         `json:"total_approved"`
	TotalRejected int         `json:"total_rejected"`
}

// Summarize folds every run's reaction and approval into a Summary. recent is
// capped at limit (all when limit <= 0), newest first. Only decided approvals
// (approved/rejected) count; a still-pending approval is not a judgment yet.
func Summarize(recs []*ledger.Record, limit int) Summary {
	byskill := map[string]*SkillStat{}
	var sum Summary
	var signals []Signal
	stat := func(skill string) *SkillStat {
		if byskill[skill] == nil {
			byskill[skill] = &SkillStat{Skill: skill}
		}
		return byskill[skill]
	}
	for _, r := range recs {
		if r == nil {
			continue
		}
		if r.Reaction != nil && (r.Reaction.Rank == "up" || r.Reaction.Rank == "down") {
			st := stat(r.Skill)
			if r.Reaction.Rank == "up" {
				st.Up++
				sum.TotalUp++
			} else {
				st.Down++
				sum.TotalDown++
			}
			signals = append(signals, Signal{RunID: r.ID, Skill: r.Skill, Kind: "reaction", Value: r.Reaction.Rank, At: r.Reaction.At})
		}
		if r.Approval != nil {
			switch r.Approval.State {
			case ledger.ApprovalApproved:
				stat(r.Skill).Approved++
				sum.TotalApproved++
				signals = append(signals, Signal{RunID: r.ID, Skill: r.Skill, Kind: "approval", Value: "approved", At: r.Approval.At})
			case ledger.ApprovalRejected:
				stat(r.Skill).Rejected++
				sum.TotalRejected++
				signals = append(signals, Signal{RunID: r.ID, Skill: r.Skill, Kind: "approval", Value: "rejected", At: r.Approval.At})
			}
		}
	}
	for _, st := range byskill {
		sum.Skills = append(sum.Skills, *st)
	}
	sort.Slice(sum.Skills, func(i, j int) bool {
		if a, b := sum.Skills[i].total(), sum.Skills[j].total(); a != b {
			return a > b
		}
		return sum.Skills[i].Skill < sum.Skills[j].Skill
	})
	sort.Slice(signals, func(i, j int) bool { return signals[i].At.After(signals[j].At) })
	if limit > 0 && len(signals) > limit {
		signals = signals[:limit]
	}
	sum.Recent = signals
	return sum
}

// Text renders the summary for a skill prompt and the CLI: a per-skill table then
// the recent signals. It is deliberately compact and factual - the counting, not
// the interpretation, which the skill does.
func (s Summary) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "operator signals: up=%d down=%d approved=%d rejected=%d\n",
		s.TotalUp, s.TotalDown, s.TotalApproved, s.TotalRejected)
	if len(s.Skills) == 0 {
		b.WriteString("no reactions or approvals recorded yet\n")
		return b.String()
	}
	b.WriteString("\nby skill (most signalled first):\n")
	for _, st := range s.Skills {
		fmt.Fprintf(&b, "  %-20s up=%d down=%d approved=%d rejected=%d\n", st.Skill, st.Up, st.Down, st.Approved, st.Rejected)
	}
	if len(s.Recent) > 0 {
		b.WriteString("\nrecent (newest first):\n")
		for _, sig := range s.Recent {
			fmt.Fprintf(&b, "  %s  %-20s %s=%s\n", sig.At.Format("2006-01-02"), sig.Skill, sig.Kind, sig.Value)
		}
	}
	return b.String()
}
