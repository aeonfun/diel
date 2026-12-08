package heartbeat

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// Function is the single thing the self-directed loop does on one tick (§17).
// Exactly one is chosen per wake. idle is first-class: an honest idle that
// spends nothing is a correct outcome, not a failure.
type Function string

const (
	Act    Function = "act"    // dispatch one worker skill via delegate
	Share  Function = "share"  // push genuinely-new info to a person, outbound only
	Think  Function = "think"  // advance the stream one step
	Learn  Function = "learn"  // store a reusable lesson
	Recall Function = "recall" // surface a relevant memory
	Goals  Function = "goals"  // form or tend an intention
	Idle   Function = "idle"   // nothing is worth doing right now
)

var validFunction = map[Function]bool{
	Act: true, Share: true, Think: true, Learn: true,
	Recall: true, Goals: true, Idle: true,
}

// Decision is the loop's choice for one tick, parsed from a heartbeat run's
// output. Only the fields the chosen Function needs are meaningful; Parse
// rejects a Decision whose required field for that Function is missing.
type Decision struct {
	Function Function `json:"function"`
	Why      string   `json:"why"`

	// NextWakeMinutes is the loop's requested gap until its next tick. Zero means
	// "no preference": the caller applies a default and the WakeFloor clamp.
	NextWakeMinutes int `json:"next_wake_minutes,omitempty"`

	// Skill is the worker to delegate. Var is the backwards-compatible free-form
	// input; Handoff is the optional versioned JSON contract. Act needs Skill.
	Skill   string          `json:"skill,omitempty"`
	Var     string          `json:"var,omitempty"`
	Handoff *ledger.Handoff `json:"handoff,omitempty"`

	// Note forms a new intention; IntentionID tends an existing one. Goals needs
	// at least one.
	Note        string `json:"note,omitempty"`
	IntentionID string `json:"intention_id,omitempty"`

	// Message is the outbound content. Share needs it.
	Message string `json:"message,omitempty"`

	// Text is the stream entry. Think, Learn, and Recall need it.
	Text string `json:"text,omitempty"`
}

// Backstop is the deterministic fallback for a tick whose output carries no
// usable decision (E6): idle, spend nothing, record why. It is always a valid
// Decision.
func Backstop(reason string) Decision {
	return Decision{Function: Idle, Why: "backstop: " + reason}
}

// Parse reads the loop's Decision from a heartbeat run's output. It tolerates
// prose around the JSON and an optional ```json fence, and it scans past any
// leading objects that are not decisions (a chatty model may narrate first),
// returning the first balanced {...} that parses to a Decision with a known
// Function and its required field set.
//
// It never fails in a way the loop must handle specially: on no object, bad
// JSON, an unknown function, or a missing required field it returns
// (Backstop(...), err). The Decision is always safe to act on; err explains
// what was wrong so the caller can log it.
func Parse(raw string) (Decision, error) {
	var lastErr error
	for off := 0; off < len(raw); {
		rel := strings.IndexByte(raw[off:], '{')
		if rel < 0 {
			break
		}
		start := off + rel
		obj, ok := balancedObject(raw[start:])
		if !ok {
			break // an unbalanced trailing '{' cannot yield an object either
		}
		off = start + 1

		var d Decision
		if err := json.Unmarshal([]byte(obj), &d); err != nil {
			lastErr = fmt.Errorf("decision json: %w", err)
			continue
		}
		d.Function = Function(strings.ToLower(strings.TrimSpace(string(d.Function))))
		if !validFunction[d.Function] {
			lastErr = fmt.Errorf("unknown function %q", string(d.Function))
			continue
		}
		if d.Function == Act {
			if err := bindHandoff(obj, &d); err != nil {
				lastErr = err
				continue
			}
		}
		if err := d.validate(); err != nil {
			lastErr = err
			continue
		}
		if d.NextWakeMinutes < 0 {
			d.NextWakeMinutes = 0
		}
		return d, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no JSON object in output")
	}
	return Backstop(lastErr.Error()), fmt.Errorf("heartbeat: parse decision: %w", lastErr)
}

// bindHandoff re-decodes an act decision's handoff through ledger.ParseHandoff,
// the same strict path as `aeon delegate --handoff`, so an unknown or
// misspelled envelope key is rejected instead of silently dropped. An absent or
// null handoff stays nil.
func bindHandoff(obj string, d *Decision) error {
	var env struct {
		Handoff json.RawMessage `json:"handoff"`
	}
	if err := json.Unmarshal([]byte(obj), &env); err != nil {
		return fmt.Errorf("decision json: %w", err)
	}
	if len(env.Handoff) == 0 || string(env.Handoff) == "null" {
		d.Handoff = nil
		return nil
	}
	h, err := ledger.ParseHandoff(env.Handoff)
	if err != nil {
		return fmt.Errorf("act decision: %w", err)
	}
	d.Handoff = h
	return nil
}

func (d Decision) validate() error {
	switch d.Function {
	case Act:
		if strings.TrimSpace(d.Skill) == "" {
			return errors.New("act decision needs a skill")
		}
		if err := d.Handoff.Validate(); err != nil {
			return fmt.Errorf("act decision: %w", err)
		}
	case Share:
		if strings.TrimSpace(d.Message) == "" {
			return errors.New("share decision needs a message")
		}
	case Goals:
		if strings.TrimSpace(d.Note) == "" && strings.TrimSpace(d.IntentionID) == "" {
			return errors.New("goals decision needs note or intention_id")
		}
	case Think, Learn, Recall:
		if strings.TrimSpace(d.Text) == "" {
			return fmt.Errorf("%s decision needs text", d.Function)
		}
	}
	return nil
}

// balancedObject returns the first balanced {...} run at the start of s (s must
// begin at or before the opening brace's line; callers pass s starting at '{').
// It honors quoted strings and escapes so a brace inside a string value does not
// close the object early.
func balancedObject(s string) (string, bool) {
	start := strings.IndexByte(s, '{')
	if start < 0 {
		return "", false
	}
	depth := 0
	inStr := false
	esc := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inStr {
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[start : i+1], true
			}
		}
	}
	return "", false
}
