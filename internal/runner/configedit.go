package runner

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aeonfun/aeon-next/internal/configtrust"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/scope"
)

// configFile is the workspace config an operator edits by hand.
const configFile = "aeon.toml"

// configFingerprint is the security fingerprint of the workspace's aeon.toml
// as the run starts (configtrust.Fingerprint), or nil when it cannot be read.
func configFingerprint(workspace string) map[string]string {
	f, err := configtrust.Load(workspace)
	if err != nil {
		return nil
	}
	return configtrust.Fingerprint(f)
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

// keepConfigEdit handles aeon.toml modified while a local run was in flight.
// The bug it fixes is the operator's hand edit during a run being reverted
// and blamed on the run (a scope violation that failed it). A skill writing
// aeon.toml outside its declared scope is still a violation, so the edit is
// told apart by the run's write log (runWroteConfig over the omp traces):
//
//   - a tool call of the run names aeon.toml (or a .toml from a shell): the
//     run wrote it; nothing is kept, the violation stands and is reverted.
//   - no tool call does: the operator (or another process) made the edit. It
//     is kept and not counted against the run.
//   - no trace to read (a bash-runtime skill, no omp stream): the two cannot
//     be told apart. The edit is kept, as the operator's would be, and the
//     run record says so (ConfigEdit), so it is never silent.
//
// Whatever is kept never widens what a later run gets on its own: an edit
// that changes a security setting (configtrust: grants, secrets, outbound,
// sandbox, a skill's runtime, scope or permissions...) records the same hold
// a pulled change does, so no run starts until the operator reviews it and
// runs `aeon daemon trust-config`. An aeon.toml that no longer parses, a
// deleted or replaced one, and any edit on Actions (no operator there) stay
// violations as before. It returns a note for the run's log and record, or ""
// when aeon.toml was not kept.
func keepConfigEdit(workspace string, changes []scope.Change, before map[string]string, traces [][]byte) string {
	if onActions() || before == nil {
		return ""
	}
	i := -1
	for n, c := range changes {
		if filepath.ToSlash(c.Path) == configFile && c.Kind == "modified" && !c.Allowed {
			i = n
			break
		}
	}
	if i < 0 {
		return ""
	}
	if fi, err := os.Lstat(filepath.Join(workspace, configFile)); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	if runWroteConfig(traces) {
		return ""
	}
	f, err := configtrust.Load(workspace)
	if err != nil {
		return ""
	}
	changes[i].Allowed = true
	who := "no tool call of this run wrote it, so it is the operator's edit"
	if !hasToolStream(traces) {
		who = "this run has no tool log to tell an operator edit from the skill's own write"
	}
	changed := configtrust.Changed(before, configtrust.Fingerprint(f))
	if len(changed) == 0 {
		return "aeon.toml changed during the run (" + who + "; no security setting); kept, not counted against the run"
	}
	if err := configtrust.AfterPull(workspace, before); err != nil {
		return fmt.Sprintf("aeon.toml changed during the run (%s), including security settings (%s); kept, but no run starts until you review it and run `aeon daemon trust-config`", who, strings.Join(changed, ", "))
	}
	return ""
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
