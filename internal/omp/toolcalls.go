package omp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// ToolCall is one tool invocation the model made during a run, recovered from
// the omp JSONL stream. It is the structured evidence the informed review mode
// (spec section 10) and the run trace (section 11) show; a blind review never
// receives it.
type ToolCall struct {
	Name  string `json:"name"`
	Input string `json:"input,omitempty"`
}

// ToolCalls extracts the ordered list of tool calls from an omp JSONL stream,
// one per tool_execution_start event (toolName/args/toolCallId), deduped by
// toolCallId, so a run that used no tools returns an empty slice rather than an
// error. omp's assistant content carries toolCall blocks too, but those include
// calls that never ran (the ones an errored or aborted message left behind), so
// only the execution events are read. Input is the tool arguments compacted to
// one line and left untruncated; callers that render it should bound the length
// themselves.
func ToolCalls(raw []byte) []ToolCall {
	var out []ToolCall
	seen := map[string]bool{}
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal(line, &ev); err != nil {
			continue
		}
		if typ, _ := ev["type"].(string); typ != "tool_execution_start" {
			continue
		}
		name, _ := ev["toolName"].(string)
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		if id, _ := ev["toolCallId"].(string); id != "" {
			if seen[id] {
				continue
			}
			seen[id] = true
		}
		out = append(out, ToolCall{Name: name, Input: compactInput(ev["args"])})
	}
	return out
}

// ToolTrace renders the tool calls as a compact, one-line-per-call summary for
// the informed-review envelope. It returns "" when no tools were used so the
// caller can omit the section entirely. Each input is truncated to keep the
// review prompt bounded. Each line is annotated with finish/timing state
// (backgrounded, overlapping, or never completed) and a trailing note flags any
// anomaly, so a scorer can check a sequential / exactly-once / foreground
// contract instead of seeing only the bare call names.
func ToolTrace(raw []byte) string {
	ex := Executions(raw)
	if len(ex) == 0 {
		return ""
	}
	seen := map[string]int{}
	var b strings.Builder
	var notes []string
	for i, e := range ex {
		fmt.Fprintf(&b, "%d. %s", i+1, e.Name)
		if n := subtaskCount(e.Name, e.Input); n > 0 {
			fmt.Fprintf(&b, " [%d subtasks]", n)
		}
		if e.Input != "" {
			b.WriteString(" " + truncateInput(e.Input, 200))
		}
		switch {
		case e.Async:
			b.WriteString(" [backgrounded: result not awaited in this run]")
			notes = append(notes, fmt.Sprintf("call %d (%s) was backgrounded and never awaited", i+1, e.Name))
		case !e.Ended:
			b.WriteString(" [no completion recorded]")
			notes = append(notes, fmt.Sprintf("call %d (%s) never returned", i+1, e.Name))
		}
		if e.OverlapsPrior {
			b.WriteString(" [overlaps an earlier still-running call]")
			notes = append(notes, fmt.Sprintf("call %d (%s) overlapped an earlier still-running call", i+1, e.Name))
		}
		key := e.Name + "\x00" + e.Input
		if seen[key]++; seen[key] == 2 {
			notes = append(notes, fmt.Sprintf("%s was invoked with identical arguments more than once", e.Name))
		}
		b.WriteByte('\n')
	}
	if len(notes) > 0 {
		b.WriteString("note (tool timing): " + strings.Join(notes, "; ") + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// subtaskCount is the number of sub-agents one task call launched (the
// entries in its tasks array), or 0 for any other tool. The trace line names
// it before the input is truncated, since the cut would otherwise hide every
// sub-agent after the first.
func subtaskCount(name, input string) int {
	if name != "task" || input == "" {
		return 0
	}
	var args struct {
		Tasks []json.RawMessage `json:"tasks"`
	}
	if json.Unmarshal([]byte(input), &args) != nil {
		return 0
	}
	return len(args.Tasks)
}

func compactInput(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.Join(strings.Fields(s), " ")
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

func truncateInput(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
