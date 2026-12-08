package scaffold

import (
	"fmt"
	"path/filepath"
	"strings"
)

// The workflow's engine pin: `aeon secrets workflow`, `aeon source
// set` and `aeon update` write [actions] source_repo@source_ref between
// these markers in the workflow's top-level env, and the workflow builds that
// engine and no other. It never reads the engine source from aeon.toml at run
// time: a skill run can push aeon.toml, but not a workflow change (github.token
// never gets the workflows permission).
const (
	PinBegin = "# aeon:engine-source begin"
	PinEnd   = "# aeon:engine-source end"
	PinEnv   = "ENGINE_PIN"
	// PinSelf builds the engine from the workspace repo's own cmd/aeon
	// (no [actions] source_repo).
	PinSelf = "self"
)

// WorkflowPath is the instance workflow, at the repository root (GitHub only
// runs workflows from there, which is above a workspace in a subdirectory).
func WorkflowPath(workspace string) string {
	return filepath.Join(RepoRoot(workspace), ".github", "workflows", "aeon.yml")
}

// WorkflowPin is the engine pin raw carries. ok is false when raw has no pin
// markers (a workflow from before the pin, which reads aeon.toml instead).
func WorkflowPin(raw []byte) (pin string, ok bool) {
	in := false
	for _, l := range strings.Split(string(raw), "\n") {
		switch t := strings.TrimSpace(l); {
		case t == PinBegin:
			in, ok = true, true
		case t == PinEnd:
			in = false
		case in && strings.HasPrefix(t, PinEnv+":"):
			pin = strings.Trim(strings.TrimSpace(strings.TrimPrefix(t, PinEnv+":")), `"'`)
		}
	}
	return pin, ok
}

// SyncPin returns raw with the engine pin between the markers set to pin, and
// whether anything changed. A workflow without the markers is returned as is.
func SyncPin(raw []byte, pin string) ([]byte, bool, error) {
	lines := strings.Split(string(raw), "\n")
	begin, end := -1, -1
	for i, l := range lines {
		switch strings.TrimSpace(l) {
		case PinBegin:
			if begin >= 0 {
				return raw, false, fmt.Errorf("the workflow has more than one %q marker", PinBegin)
			}
			begin = i
		case PinEnd:
			end = i
		}
	}
	switch {
	case begin < 0 && end < 0:
		return raw, false, nil
	case begin < 0 || end <= begin:
		return raw, false, fmt.Errorf("the workflow has an unpaired %q marker", PinBegin)
	}
	pad := lines[begin][:len(lines[begin])-len(strings.TrimLeft(lines[begin], " "))]
	out := append(append(append([]string{}, lines[:begin+1]...), pad+PinEnv+`: "`+pin+`"`), lines[end:]...)
	res := []byte(strings.Join(out, "\n"))
	return res, string(res) != string(raw), nil
}
