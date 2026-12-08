package omp

import (
	"bytes"
	"encoding/json"
	"strings"
)

// Execution is one tool invocation recovered from the omp JSONL stream, paired
// start->end by toolCallId so a reviewer can judge not just WHAT ran but whether
// it actually finished in the run. omp emits a tool_execution_start and a
// matching tool_execution_end (same toolCallId, end carries the result) for each
// call.
type Execution struct {
	Name string
	// Input is the tool arguments compacted to one line, left untruncated;
	// callers that render it bound the length themselves.
	Input string
	// Ended is true once a matching tool_execution_end was seen.
	Ended bool
	// Async is true when the end result marked the job backgrounded/deferred
	// (details.async.state "running", text "Backgrounded as job ...; result
	// will be delivered automatically"). omp hands control back immediately and
	// Aeon Next's run finalizes synchronously, so a backgrounded job is not
	// awaited work.
	Async bool
	// OverlapsPrior is true when this call started while an earlier call was
	// still open (start/end events interleave), i.e. it did not run strictly
	// after the previous call returned.
	OverlapsPrior bool
	// Err is true when the end event marked the call failed (isError). A failed
	// call did not do its work, so it is not evidence the work happened.
	Err bool
	// HasResult is true when the completed call returned non-empty result text.
	// Audit task stages need the sub-agents' captured output, not just a
	// start/end pair around an empty reply.
	HasResult bool
	// ChildResults describes a task tool's per-agent completion evidence. OMP
	// records one details.results entry per child, with a zero exitCode only when
	// that child completed successfully. ChildResultsKnown distinguishes a real
	// empty result set from an older or malformed trace that omitted the field.
	ChildResultsKnown  bool
	ChildResults       int
	FailedChildResults int
}

// Executions pairs tool_execution_start/end events by toolCallId in stream order
// and returns the ordered calls.
func Executions(raw []byte) []Execution {
	var out []Execution
	pos := map[string]int{} // toolCallId -> index in out, for the open call
	open := 0
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal(line, &ev); err != nil {
			continue
		}
		switch typ, _ := ev["type"].(string); typ {
		case "tool_execution_start":
			name, _ := ev["toolName"].(string)
			if name = strings.TrimSpace(name); name == "" {
				continue
			}
			out = append(out, Execution{
				Name:          name,
				Input:         compactInput(ev["args"]),
				OverlapsPrior: open > 0,
			})
			if id, _ := ev["toolCallId"].(string); id != "" {
				pos[id] = len(out) - 1
			}
			open++
		case "tool_execution_end":
			id, _ := ev["toolCallId"].(string)
			if id == "" {
				continue
			}
			i, ok := pos[id]
			if !ok || out[i].Ended {
				continue
			}
			res := compactInput(ev["result"])
			out[i].Ended = true
			out[i].HasResult = strings.TrimSpace(leadingText(ev["result"], res)) != ""
			out[i].ChildResults, out[i].FailedChildResults, out[i].ChildResultsKnown = childResults(ev["result"])
			out[i].Async = asyncRunning(ev["result"]) || isBackgrounded(leadingText(ev["result"], res))
			out[i].Err, _ = ev["isError"].(bool)
			delete(pos, id)
			if open > 0 {
				open--
			}
		}
	}
	return out
}

func childResults(v any) (total, failed int, known bool) {
	obj, ok := v.(map[string]any)
	if !ok {
		return 0, 0, false
	}
	details, ok := obj["details"].(map[string]any)
	if !ok {
		return 0, 0, false
	}
	results, ok := details["results"].([]any)
	if !ok {
		return 0, 0, false
	}
	for _, raw := range results {
		result, ok := raw.(map[string]any)
		if !ok {
			failed++
			continue
		}
		exitCode, ok := result["exitCode"].(float64)
		if !ok || exitCode != 0 {
			failed++
		}
	}
	return len(results), failed, true
}

// leadingText is the text a tool result opens with: the string itself, or the
// first text block of an MCP-style {content:[{text}]} result. fallback is the
// compacted result, used when no text block is found.
func leadingText(v any, fallback string) string {
	obj, ok := v.(map[string]any)
	if !ok {
		return fallback
	}
	blocks, _ := obj["content"].([]any)
	for _, b := range blocks {
		if blk, ok := b.(map[string]any); ok {
			if text, ok := blk["text"].(string); ok {
				return text
			}
		}
	}
	return fallback
}

// asyncRunning reports omp's structured mark of a deferred call: a result whose
// details.async.state is "running" (bash and task both set it when they hand a
// job to the background). It is the authoritative signal; the text opening
// isBackgrounded matches is a fallback for a result without details, because
// omp puts the command's output preview and any notices before
// "Backgrounded as job".
func asyncRunning(v any) bool {
	obj, _ := v.(map[string]any)
	details, _ := obj["details"].(map[string]any)
	async, _ := details["async"].(map[string]any)
	state, _ := async["state"].(string)
	return state == "running"
}

// backgroundAck is how omp opens its acknowledgement of a deferred call:
// "Backgrounded as job bg_1; result will be delivered automatically."
const backgroundAck = "backgrounded as job"

// isBackgrounded reports whether a tool result is omp's acknowledgement that it
// deferred the call to a background job rather than running it to completion.
// Only the acknowledgement's own opening counts: a finished call whose reply
// merely mentions a background process (a finding about a race, say) is not
// deferred work.
func isBackgrounded(result string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(result)), backgroundAck)
}

// BackgroundedUnjoined reports the name of the first tool call the run
// backgrounded and never awaited, and whether any exists. A synchronous run that
// finalizes with a deferred job did not complete that job's work, so the deferred
// call is a deterministic, contract-independent defect (issues #244, #237).
func BackgroundedUnjoined(raw []byte) (string, bool) {
	for _, e := range Executions(raw) {
		if e.Async {
			return e.Name, true
		}
	}
	return "", false
}
