package due

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// A reactive skill declares `when = "<field> <op> <value>"` instead of a cron
// schedule. It becomes due when some OTHER skill's health matches the
// condition. This is what lets self-healing fire itself: a repair skill with
// `when = "consecutive_fails >= 3"` runs the moment any skill is chronically
// failing, rather than waiting for a clock.
//
// Supported fields:
//   consecutive_fails   integer counter, resets to 0 on success
//   success_rate        lifetime successes/runs, 0..1
//   last_status         the last run status string (completed, lost, running)
//
// Supported operators: >=, <=, ==, =, >, <  (last_status accepts only = / ==).

type reactiveCond struct {
	field string
	op    string
	num   float64
	str   string
}

func parseReactive(expr string) (reactiveCond, error) {
	expr = strings.TrimSpace(expr)
	var op string
	// Longest operators first so ">=" is not read as ">".
	for _, cand := range []string{">=", "<=", "==", "=", ">", "<"} {
		if i := strings.Index(expr, cand); i >= 0 {
			op = cand
			left := strings.TrimSpace(expr[:i])
			right := strings.TrimSpace(expr[i+len(cand):])
			return buildCond(left, op, right)
		}
	}
	return reactiveCond{}, fmt.Errorf("no comparison operator in %q", expr)
}

func buildCond(field, op, value string) (reactiveCond, error) {
	c := reactiveCond{field: field, op: op}
	if field == "" || value == "" {
		return c, fmt.Errorf("empty field or value")
	}
	switch field {
	case "consecutive_fails", "success_rate":
		n, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return c, fmt.Errorf("%s needs a number, got %q", field, value)
		}
		c.num = n
	case "last_status":
		if op != "=" && op != "==" {
			return c, fmt.Errorf("last_status supports only = or ==")
		}
		c.str = value
	default:
		return c, fmt.Errorf("unknown field %q (want consecutive_fails, success_rate, last_status)", field)
	}
	return c, nil
}

func (c reactiveCond) eval(e ledger.CronEntry) bool {
	switch c.field {
	case "consecutive_fails":
		return cmpNum(float64(e.ConsecutiveFails), c.op, c.num)
	case "success_rate":
		if e.TotalRuns == 0 {
			return false
		}
		return cmpNum(float64(e.TotalSuccess)/float64(e.TotalRuns), c.op, c.num)
	case "last_status":
		return e.LastStatus == c.str
	}
	return false
}

func cmpNum(a float64, op string, b float64) bool {
	switch op {
	case ">=":
		return a >= b
	case "<=":
		return a <= b
	case ">":
		return a > b
	case "<":
		return a < b
	case "=", "==":
		return a == b
	}
	return false
}

// entryMarker is the most recent moment the target's health changed. A reactive
// skill re-fires only when a new marker appears after its own last dispatch, so
// a condition that stays true does not re-trigger every tick.
func entryMarker(e ledger.CronEntry) time.Time {
	var t time.Time
	if e.LastFailed != nil && e.LastFailed.After(t) {
		t = *e.LastFailed
	}
	if e.LastSuccess != nil && e.LastSuccess.After(t) {
		t = *e.LastSuccess
	}
	return t
}

// reactiveDue reports whether a `when`-driven skill should run now.
func reactiveDue(s *skill.Skill, cronState map[string]ledger.CronEntry) (bool, error) {
	cond, err := parseReactive(s.When)
	if err != nil {
		return false, err
	}
	self := cronState[s.Name]
	for name, e := range cronState {
		if name == s.Name {
			continue
		}
		if !cond.eval(e) {
			continue
		}
		marker := entryMarker(e)
		if marker.IsZero() {
			continue
		}
		if self.LastDispatch == nil || marker.After(*self.LastDispatch) {
			return true, nil
		}
	}
	return false, nil
}
