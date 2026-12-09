package runner

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/configtrust"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/scope"
)

// configFile is the workspace config an operator edits by hand.
const configFile = "aeon.toml"

// configBase is aeon.toml's bytes as the run starts, or nil when it cannot
// be read: what a held edit is made against (holdConfigEdit).
func configBase(workspace string) []byte {
	b, err := os.ReadFile(filepath.Join(workspace, configFile))
	if err != nil {
		return nil
	}
	return b
}

// readOnlyTools are omp tools that cannot write a file: a call to one that
// names aeon.toml is the run looking at its config, not changing it.
var readOnlyTools = map[string]bool{
	"read": true, "grep": true, "glob": true, "find": true, "ls": true, "lsp": true,
	"web_search": true, "web_fetch": true, "fetch": true,
}

// runWroteConfig reports whether the run's own tool calls could have written
// aeon.toml: a write-capable call (write, edit, bash, python, a task...) whose
// arguments name aeon.toml, or a shell-like call (anything but write/edit)
// that names a .toml at all (sed -i ... *.toml). That is the run's write
// log: omp records every tool call with its arguments in the JSONL stream.
func runWroteConfig(traces [][]byte) bool {
	for _, trace := range traces {
		for _, call := range omp.ToolCalls(trace) {
			name := strings.ToLower(call.Name)
			if readOnlyTools[name] {
				continue
			}
			in := strings.ToLower(call.Input)
			if strings.Contains(in, configFile) {
				return true
			}
			if name != "write" && name != "edit" && strings.Contains(in, "toml") {
				return true
			}
		}
	}
	return false
}

// configHold is what holdConfigEdit did with an aeon.toml changed during a
// local run.
type configHold struct {
	// Note is for the run's log and record (ConfigEdit).
	Note string
	// Blamed is true when the run's own tool call named aeon.toml: the change
	// stays a scope violation. False: the violation is dropped, the run is not
	// failed for it.
	Blamed bool
	// Path is the held copy.
	Path string
}

// holdConfigEdit handles aeon.toml modified while a local run was in flight.
// No such change is ever applied: the file is reverted to how the run found
// it (the ordinary scope revert, since the change stays disallowed) and the
// changed version is saved aside as a held edit (configtrust.HoldEdit) the
// operator applies with one command (configtrust.HeldCommand). That is the
// whole file, so nothing - [telemetry] hosts, [omp] binary, a skill's cron -
// slips past a security-only view, and it holds whether or not the run has a
// tool log to read.
//
// The run's write log (runWroteConfig over the omp traces) decides only who
// is blamed:
//
//   - a tool call of the run names aeon.toml (or a .toml from a shell): the
//     run wrote it; the scope violation stands and fails the run.
//   - no tool call does, or the run has no tool log at all (a bash-runtime
//     skill): the run is not blamed, and the record says "operator edit
//     held" with how it was told.
//
// An aeon.toml that no longer loads is blamed on the run too (held all the
// same). A deleted or replaced aeon.toml (nothing to hold) and any edit on Actions
// (no operator there to apply it) stay plain violations as before. ok is
// false when there was nothing to hold.
func holdConfigEdit(workspace, runID string, base []byte, changes []scope.Change, traces [][]byte, now time.Time) (h configHold, ok bool) {
	if onActions() || base == nil {
		return h, false
	}
	found := false
	for _, c := range changes {
		if filepath.ToSlash(c.Path) == configFile && c.Kind == "modified" && !c.Allowed {
			found = true
			break
		}
	}
	if !found {
		return h, false
	}
	p := filepath.Join(workspace, configFile)
	if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() {
		return h, false
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return h, false
	}
	_, loadErr := configtrust.Load(workspace)
	h.Blamed = runWroteConfig(traces) || loadErr != nil
	why := "no tool call of this run wrote it"
	switch {
	case loadErr != nil:
		// As before: an aeon.toml that no longer loads is never taken for an
		// operator's edit. It is still held, so nothing typed is lost.
		why = "the changed file does not load"
	case h.Blamed:
		why = "a tool call of this run wrote it"
	case !hasToolStream(traces):
		why = "this run has no tool log, so it is not blamed"
	}
	path, err := configtrust.HoldEdit(workspace, runID, configtrust.SumBytes(base), data, h.Blamed, why, now)
	if err != nil {
		h.Note = fmt.Sprintf("aeon.toml changed during the run (%s); restored as the run started, but the changed version could not be held (%v): it is kept under .aeon/%s/reverted", why, err, runID)
		return h, true
	}
	h.Path = path
	if h.Blamed {
		h.Note = fmt.Sprintf("aeon.toml changed by this run (%s): scope violation, restored as the run started; the changed version is held at %s (apply only if you want it: `%s`)", why, path, configtrust.HeldCommand)
	} else {
		h.Note = fmt.Sprintf("operator edit held: aeon.toml changed during the run (%s); restored as the run started and your version held at %s; apply it with `%s`", why, path, configtrust.HeldCommand)
	}
	return h, true
}

// dropViolation removes kind:path from viol.
func dropViolation(viol []string, kindPath string) []string {
	return slices.DeleteFunc(viol, func(v string) bool { return v == kindPath })
}

// hasToolStream reports whether any trace is an omp JSONL stream at all.
func hasToolStream(traces [][]byte) bool {
	for _, t := range traces {
		if len(bytes.TrimSpace(t)) > 0 {
			return true
		}
	}
	return false
}
