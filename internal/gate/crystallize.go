package gate

import (
	"strings"
)

// ExistingSkill is a skill already present when a new one is proposed, used by
// the novelty check.
type ExistingSkill struct {
	Name string
	Body string
}

// minGeneralBody is the floor below which a proposed skill body reads as a
// captured one-off rather than reusable instructions.
const minGeneralBody = 200

// noveltyThreshold is the token-overlap (Jaccard) above which a proposed body is
// treated as a near-duplicate of an existing skill.
const noveltyThreshold = 0.85

// Crystallize gates turning a successful run into a new skill (decision 5). It
// runs the two required checks and returns one reason per failure; an empty slice
// means the proposal may proceed to the normal verify -> PR flow. It never
// auto-merges - that stays the operator's call.
//
//   - novelty: the new skill must not duplicate an existing one, by name or by a
//     near-identical body. Crystallizing a copy of what already exists adds noise.
//   - generalizability: the body must read as reusable instructions, not a frozen
//     artifact of the one run it came from - long enough to be real guidance and
//     free of that run's own id or captured result dump.
//   - rating: the single reward signal (decision 2) gates crystallization. A run
//     the operator rated "down" is not a basis for a new skill; a "down" reaction
//     blocks the proposal. An absent or "up" reaction leaves the gate open.
func Crystallize(newName, newBody, runID, rank string, existing []ExistingSkill) []string {
	var reasons []string
	name := strings.ToLower(strings.TrimSpace(newName))
	body := strings.TrimSpace(newBody)

	if strings.EqualFold(strings.TrimSpace(rank), "down") {
		reasons = append(reasons, "rating: the source run was rated down by the operator, not a basis for a new skill")
	}
	if name == "" {
		reasons = append(reasons, "novelty: proposed skill has no name")
	}
	newTokens := tokenSet(body)
	for _, ex := range existing {
		if strings.EqualFold(strings.TrimSpace(ex.Name), name) {
			reasons = append(reasons, "novelty: a skill named "+name+" already exists")
			break
		}
	}
	for _, ex := range existing {
		if jaccard(newTokens, tokenSet(ex.Body)) >= noveltyThreshold {
			reasons = append(reasons, "novelty: body is a near-duplicate of skill "+ex.Name)
			break
		}
	}

	if len(body) < minGeneralBody {
		reasons = append(reasons, "generalizability: body is too short to be reusable instructions")
	}
	if runID != "" && strings.Contains(body, runID) {
		reasons = append(reasons, "generalizability: body embeds the originating run id, so it is a one-off, not a general skill")
	}
	return reasons
}

func tokenSet(s string) map[string]bool {
	set := map[string]bool{}
	for _, f := range strings.Fields(strings.ToLower(s)) {
		f = strings.Trim(f, ".,:;!?()[]{}\"'`#*-")
		if f != "" {
			set[f] = true
		}
	}
	return set
}

func jaccard(a, b map[string]bool) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 1
	}
	inter := 0
	for k := range a {
		if b[k] {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}
