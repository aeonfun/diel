package runner

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/postrun"
	"github.com/aeonfun/aeon-next/internal/scope"
)

// batchEntryField names, per tool, the argument array whose entries are the
// sub-agents one call launches. omp's `task` tool takes {context, tasks: [...]}
// and a single call starts every agent in that array.
var batchEntryField = map[string]string{"task": "tasks"}

// toolWork reports, per tool, how much work a completed run demonstrates, in
// the unit a requirement is written in:
//
//   - a batching tool is measured by its largest successful batch: how many
//     sub-agents one call launched together. Separate calls do not add up.
//     A scanner contract is what makes that the right unit: it
//     launches every hunter in one batch, then each verifier as its
//     own call, so summing entries across calls let three verifier calls
//     stand in for a hunter batch that never ran.
//   - any other tool is measured by its number of successful calls.
//
// Only calls that finished successfully in this run count. A call omp marked
// isError did not do its work, and one it backgrounded was never awaited by the
// run being judged. omp reports every call as tool_execution_* events; the
// toolCall blocks in its assistant messages are never read, since they also
// hold calls an errored or aborted message left unrun.
func toolWork(raw []byte) map[string]int {
	work := map[string]int{}
	record := func(name string, units int) {
		if _, batched := batchEntryField[name]; batched {
			if units > work[name] {
				work[name] = units
			}
			return
		}
		work[name] += units
	}
	for _, e := range omp.Executions(raw) {
		if !e.Ended || e.Err || e.Async {
			continue
		}
		record(e.Name, callUnits(e.Name, e.Input))
	}
	return work
}

// completedToolCalls counts, per tool, the calls every variant completed
// successfully, by the same rules as toolWork but one per call however many
// sub-agents it launched. A post-run state check holds the state on disk up
// against it, and with several variants it cannot tell whose state that is,
// so each tool gets the fewest calls any variant made: one variant's work
// never vouches for another's.
func completedToolCalls(traces [][]byte) map[string]int {
	out := map[string]int{}
	for i, raw := range traces {
		calls := map[string]int{}
		for _, e := range omp.Executions(raw) {
			if e.Ended && !e.Err && !e.Async {
				calls[e.Name]++
			}
		}
		if i == 0 {
			out = calls
			continue
		}
		for name, n := range out {
			out[name] = min(n, calls[name])
		}
	}
	return out
}

// completedTaskStages returns the ordered, labelled task calls from the single
// producer trace. Audit skills use the context field as a machine-checkable
// stage label (hunter versus verifier). Multi-variant skills cannot attribute
// one shared state file to one trace, so they deliberately provide no stage
// evidence and a contract that needs it fails closed.
func completedTaskStages(traces [][]byte) []postrun.TaskCall {
	if len(traces) != 1 {
		return nil
	}
	var out []postrun.TaskCall
	for _, e := range omp.Executions(traces[0]) {
		if e.Name != "task" || !e.Ended || e.Err || e.Async || !e.HasResult {
			continue
		}
		var args struct {
			Context string            `json:"context"`
			Tasks   []json.RawMessage `json:"tasks"`
		}
		if json.Unmarshal([]byte(e.Input), &args) != nil {
			continue
		}
		// A successful top-level task call is insufficient: OMP can finish the
		// batch while an individual child failed. Require one child result for
		// every requested task, and fail closed on older traces that omit the
		// per-child result set. Batch counts only the children that succeeded,
		// so a refused child neither counts as work nor voids its siblings.
		if !e.ChildResultsKnown || e.ChildResults != len(args.Tasks) {
			continue
		}
		out = append(out, postrun.TaskCall{
			Context: strings.TrimSpace(args.Context),
			Batch:   len(args.Tasks) - e.FailedChildResults,
			Failed:  e.FailedChildResults,
		})
	}
	return out
}

// callUnits is the work one call to name represents. For a batching tool it
// is the number of entries in its batch array, and zero when the arguments
// carry no readable, non-empty batch: such a call launched no sub-agents.
func callUnits(name, input string) int {
	field, batched := batchEntryField[name]
	if !batched {
		return 1
	}
	var args map[string]any
	if json.Unmarshal([]byte(input), &args) != nil {
		return 0
	}
	entries, _ := args[field].([]any)
	return len(entries)
}

// tracedName is the name a declared tool is recorded under in omp's trace.
// omp mounts a dotted MCP entry (server.tool) as mcp__server_tool, and
// ompTools is the one place that mapping lives, so a requirement written the
// way skill.toml declares the tool is compared against the name it runs as.
func tracedName(declared string) string {
	if m := ompTools([]string{declared}); len(m) == 1 {
		return m[0]
	}
	return declared
}

type requiredToolDeficit struct {
	Name       string
	Have, Want int
}

// missingRequiredToolWork reports the declared tools whose completed work
// falls short of the manifest's minimum, in a stable order.
func missingRequiredToolWork(required map[string]int, work map[string]int) []requiredToolDeficit {
	if len(required) == 0 {
		return nil
	}
	names := make([]string, 0, len(required))
	for name := range required {
		names = append(names, name)
	}
	slices.Sort(names)
	var missing []requiredToolDeficit
	for _, name := range names {
		if have := work[tracedName(name)]; have < required[name] {
			missing = append(missing, requiredToolDeficit{Name: name, Have: have, Want: required[name]})
		}
	}
	return missing
}

// requiredToolError names every shortfall, each in its own unit.
func requiredToolError(missing []requiredToolDeficit) error {
	parts := make([]string, 0, len(missing))
	for _, d := range missing {
		if _, batched := batchEntryField[tracedName(d.Name)]; batched {
			parts = append(parts, fmt.Sprintf("%s needs one batch of at least %d sub-agents (largest completed: %d)", d.Name, d.Want, d.Have))
		} else {
			parts = append(parts, fmt.Sprintf("%s needs at least %d successful calls (completed: %d)", d.Name, d.Want, d.Have))
		}
	}
	return fmt.Errorf("required tool work not done: %s", strings.Join(parts, "; "))
}

// unavailableRequiredTools reports declared-required tools that did not
// survive the runtime tool strip, in a stable order. Checked before the run: a
// required tool the child will not be given cannot be called, so the run
// would fail after spending its whole budget.
func unavailableRequiredTools(required map[string]int, approved []string) []string {
	if len(required) == 0 {
		return nil
	}
	have := make(map[string]bool, len(approved))
	for _, t := range approved {
		have[t] = true
	}
	var out []string
	for name := range required {
		if !have[name] {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// underAny reports whether rel is one of the slash-separated paths or inside
// one of them.
func underAny(rel string, paths []string) bool {
	for _, p := range paths {
		if rel == p || strings.HasPrefix(rel, p+"/") {
			return true
		}
	}
	return false
}

// wroteDeclaredSkip returns the violation_keep paths a run wrote, joined for an
// error message, or "" when it wrote none of them.
func wroteDeclaredSkip(changes []scope.Change, keep []string) string {
	var out []string
	for _, c := range changes {
		if path := filepath.ToSlash(c.Path); c.Allowed && underAny(path, keep) {
			out = append(out, path)
		}
	}
	slices.Sort(out)
	return strings.Join(slices.Compact(out), ", ")
}

// refusalKept returns the refusal_keep paths a refused run wrote within its
// scope, for its fail-closed record commit. settle re-checks them against the
// scope check's snapshot and restores any that changed since (a process the
// run left running); those are not committed. nil when the run wrote none.
func refusalKept(keep []string, changes []scope.Change, settle func([]string) ([]string, error)) []string {
	if len(keep) == 0 {
		return nil
	}
	var wrote []string
	for _, c := range changes {
		if path := filepath.ToSlash(c.Path); c.Allowed && underAny(path, keep) {
			wrote = append(wrote, path)
		}
	}
	if len(wrote) == 0 {
		return nil
	}
	slices.Sort(wrote)
	wrote = slices.Compact(wrote)
	late, err := settle(wrote)
	if err != nil {
		return nil
	}
	moved := map[string]bool{}
	for _, v := range late {
		moved[strings.TrimPrefix(v, "changed-after-scope:")] = true
	}
	var out []string
	for _, p := range wrote {
		if !moved[p] {
			out = append(out, filepath.FromSlash(p))
		}
	}
	return out
}
