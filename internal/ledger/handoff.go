package ledger

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
)

const maxHandoffPayloadBytes = 64 << 10

var handoffTypePattern = regexp.MustCompile(`^[a-z][a-z0-9]*(?:[._-][a-z0-9]+)*$`)

// Handoff is the versioned, machine-bindable input carried by a delegation
// edge. Type identifies the producer contract (for example "epoch.spec"),
// Version lets consumers reject an incompatible shape, and Payload contains
// the contract-specific object. ParentRunID on the child record already names
// the producer, so the handoff does not duplicate run lineage.
type Handoff struct {
	Type    string          `json:"type"`
	Version int             `json:"version"`
	Payload json.RawMessage `json:"payload"`
}

// Validate keeps the generic envelope small and deterministic without trying
// to own every workflow's payload schema. A consumer binds Payload according to
// Type and Version.
func (h *Handoff) Validate() error {
	if h == nil {
		return nil
	}
	if len(h.Type) > 128 || !handoffTypePattern.MatchString(h.Type) {
		return fmt.Errorf("handoff type %q must be a lowercase dotted identifier", h.Type)
	}
	if h.Version < 1 {
		return errors.New("handoff version must be at least 1")
	}
	if len(h.Payload) == 0 {
		return errors.New("handoff payload is required")
	}
	if len(h.Payload) > maxHandoffPayloadBytes {
		return fmt.Errorf("handoff payload exceeds %d bytes", maxHandoffPayloadBytes)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(h.Payload, &obj); err != nil || obj == nil {
		return errors.New("handoff payload must be a JSON object")
	}
	return nil
}

// ParseHandoff decodes the CLI/wire representation strictly so misspelled
// envelope fields fail before a child run is dispatched. Payload remains open
// to the contract identified by Type and Version.
func ParseHandoff(raw []byte) (*Handoff, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var h Handoff
	if err := dec.Decode(&h); err != nil {
		return nil, fmt.Errorf("handoff json: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return nil, errors.New("handoff json: multiple values")
		}
		return nil, fmt.Errorf("handoff json: %w", err)
	}
	if err := h.Validate(); err != nil {
		return nil, err
	}
	return &h, nil
}

// Ref is the compact contract identifier used in traces and prompts.
func (h *Handoff) Ref() string {
	if h == nil {
		return ""
	}
	return fmt.Sprintf("%s@v%d", h.Type, h.Version)
}

// FollowUp records a child run a skill asked the engine to start after its own
// run finished (runner followup.go).
type FollowUp struct {
	Skill string `json:"skill"`
	Var   string `json:"var,omitempty"`
	Error string `json:"error,omitempty"`
	// Child is the run the engine started for this request, set in memory by
	// runner.Run once the child has finished. The parent record is saved and
	// published before the child starts, so it is never stored; the child's
	// own record links back through ParentRunID.
	Child *Record `json:"-"`
}
