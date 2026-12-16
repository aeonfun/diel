package outbound

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"
)

// IsRecordPath reports whether a workspace-relative path is a dispatcher
// record, which a sync merges with MergeRecord rather than key by key.
func IsRecordPath(rel string) bool {
	dir, file := path.Split(rel)
	return dir == Dir+"/" && strings.HasSuffix(file, ".json")
}

// mergeRank orders record states for a merge. A send outcome is a fact the
// owner recorded, so it outranks any decision; a decline outranks an
// approval, so two sides that disagree never send; a decision outranks no
// decision.
var mergeRank = map[string]int{
	StateSent: 6, StateFailed: 5, StateSending: 4, StateDeclined: 3, StateApproved: 2,
}

// MergeRecord settles a sync conflict on one record: the operator decided on
// two machines, or one decided while the owner sent. The higher ranked side
// wins whole (upstream on a tie), so two identical approvals become one
// approval and one send, and an approve against a reject resolves to the
// reject. note is non-empty when the sides disagreed on the decision itself,
// which the operator should hear about.
func MergeRecord(upstream, local []byte) (merged []byte, note string, err error) {
	var u, l Record
	if err := json.Unmarshal(upstream, &u); err != nil {
		return nil, "", fmt.Errorf("upstream: %w", err)
	}
	if err := json.Unmarshal(local, &l); err != nil {
		return nil, "", fmt.Errorf("local: %w", err)
	}
	win, out := &u, upstream
	if mergeRank[l.State] > mergeRank[u.State] {
		win, out = &l, local
	}
	if ud, ld := decisionOf(&u), decisionOf(&l); ud != "" && ld != "" && ud != ld {
		note = fmt.Sprintf("%s: approved on one machine and declined on the other; kept %s", u.ID, win.State)
		if win.State == StateSent || win.State == StateSending || win.State == StateFailed {
			note += " (the owner had already sent it, so the decline came too late)"
		}
	}
	return out, note, nil
}

// decisionOf is the decision a record carries, "" when none.
func decisionOf(r *Record) string {
	if r.Decision == nil {
		return ""
	}
	return r.Decision.Decision
}
