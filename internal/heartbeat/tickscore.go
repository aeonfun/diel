package heartbeat

import (
	"strings"
)

// TickScore is the idle-honesty judgment for one heartbeat tick (§17, lines 77
// and 944-948): idle is a first-class, scored outcome, and "choosing idle
// honestly beats manufacturing busywork." It is computed deterministically and,
// by design, never dings an honest idle - only initiative that reads as busywork
// (a think/learn/recall that restates the last stream entry, or a share that
// reads as a status ping) is flagged. The operator reaction (decision 2) is the
// human ground-truth layered on top of this signal.
type TickScore struct {
	// Honest is false only when a non-idle tick looks like manufactured busywork.
	// An idle tick is always honest here; it spent nothing downstream.
	Honest bool `json:"honest"`
	// Kind is a short label: "idle", "initiative", or "busywork".
	Kind string `json:"kind"`
	// Flags explain a busywork verdict; empty otherwise.
	Flags []string `json:"flags,omitempty"`
}

// busyworkSimilarity is the token-overlap above which a new stream/share entry is
// treated as a restatement of the previous one rather than genuinely new.
const busyworkSimilarity = 0.8

// minShareRunes is the floor below which a share reads as a trivial status ping
// rather than genuinely-new information.
const minShareRunes = 24

// ScoreTick judges one tick's decision against the previous stream entry. prev is
// the text of the last think/learn/recall/share entry (empty on the first tick).
func ScoreTick(d Decision, prev string) TickScore {
	switch d.Function {
	case Idle:
		// Honest idle is a correct outcome, not a failure. Never dinged.
		return TickScore{Honest: true, Kind: "idle"}

	case Think, Learn, Recall:
		if restatesPrev(d.Text, prev) {
			return TickScore{Honest: false, Kind: "busywork", Flags: []string{string(d.Function) + " restates the previous stream entry"}}
		}
		return TickScore{Honest: true, Kind: "initiative"}

	case Share:
		msg := strings.TrimSpace(d.Message)
		if len([]rune(msg)) < minShareRunes {
			return TickScore{Honest: false, Kind: "busywork", Flags: []string{"share reads as a status ping (too short to be new info)"}}
		}
		if restatesPrev(msg, prev) {
			return TickScore{Honest: false, Kind: "busywork", Flags: []string{"share restates the previous entry"}}
		}
		return TickScore{Honest: true, Kind: "initiative"}

	default: // Act, Goals
		return TickScore{Honest: true, Kind: "initiative"}
	}
}

// restatesPrev reports whether cur is a near-duplicate of prev by token overlap.
func restatesPrev(cur, prev string) bool {
	cur, prev = strings.TrimSpace(cur), strings.TrimSpace(prev)
	if cur == "" || prev == "" {
		return false
	}
	return tokenOverlap(cur, prev) >= busyworkSimilarity
}

func tokenOverlap(a, b string) float64 {
	sa, sb := tokens(a), tokens(b)
	if len(sa) == 0 || len(sb) == 0 {
		return 0
	}
	inter := 0
	for t := range sa {
		if sb[t] {
			inter++
		}
	}
	union := len(sa) + len(sb) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func tokens(s string) map[string]bool {
	set := map[string]bool{}
	for _, f := range strings.Fields(strings.ToLower(s)) {
		f = strings.Trim(f, ".,:;!?()[]{}\"'`#*-")
		if f != "" {
			set[f] = true
		}
	}
	return set
}
