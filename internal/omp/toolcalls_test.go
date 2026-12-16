package omp

import (
	"strings"
	"testing"
)

// TestToolCallsIgnoresToolCallBlocks: the toolCall blocks in omp's assistant
// messages are intent, not execution - an errored message keeps the calls it
// streamed but never ran - so only tool_execution_start events are calls.
func TestToolCallsIgnoresToolCallBlocks(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"session","id":"s1"}
{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"Connection reset","content":[{"type":"text","text":"looking"},{"type":"toolCall","id":"t1","name":"bash","arguments":{"command":"ls -la"}}]}}
{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"toolCall","id":"t2","name":"web_fetch","arguments":{"url":"https://x"}}]}]}
`)
	if calls := ToolCalls(raw); len(calls) != 0 {
		t.Fatalf("want no tool calls from content blocks, got %+v", calls)
	}
	if tr := ToolTrace(raw); tr != "" {
		t.Fatalf("trace = %q, want empty", tr)
	}
}

// TestToolCallsNoToolsIsEmpty: a run that used no tools returns an empty slice
// and an empty trace, not an error, so blind review has nothing to omit.
func TestToolCallsNoToolsIsEmpty(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`)
	if calls := ToolCalls(raw); len(calls) != 0 {
		t.Fatalf("want no tool calls, got %+v", calls)
	}
	if ToolTrace(raw) != "" {
		t.Fatal("trace should be empty when no tools used")
	}
}

// TestToolTraceNumbersLines: the rendered trace is one numbered line per call.
func TestToolTraceNumbersLines(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"tool_execution_start","toolCallId":"a","toolName":"read","args":{"path":"x"}}
{"type":"tool_execution_end","toolCallId":"a","toolName":"read","result":"x"}
{"type":"tool_execution_start","toolCallId":"b","toolName":"write","args":{"path":"y"}}
{"type":"tool_execution_end","toolCallId":"b","toolName":"write","result":"ok"}
`)
	tr := ToolTrace(raw)
	if !strings.HasPrefix(tr, "1. read") {
		t.Fatalf("trace = %q", tr)
	}
	if !strings.Contains(tr, "2. write") {
		t.Fatalf("second call missing: %q", tr)
	}
}

// TestToolTraceTagsSubtasks: a task call batching three reviewers says so on
// its line before the input is cut at 200 chars, which would otherwise hide
// every reviewer after the first.
func TestToolTraceTagsSubtasks(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 150)
	raw := []byte(`{"type":"tool_execution_start","toolCallId":"a","toolName":"task","args":{"context":"review","tasks":[{"id":"r1","assignment":"` + long + `"},{"id":"r2","assignment":"` + long + `"},{"id":"r3","assignment":"` + long + `"}]}}
{"type":"tool_execution_end","toolCallId":"a","toolName":"task","result":"ok"}
{"type":"tool_execution_start","toolCallId":"b","toolName":"read","args":{"path":"x"}}
{"type":"tool_execution_end","toolCallId":"b","toolName":"read","result":"x"}
`)
	tr := ToolTrace(raw)
	if !strings.HasPrefix(tr, "1. task [3 subtasks] ") {
		t.Fatalf("task line not tagged: %q", tr)
	}
	if strings.Contains(tr, `"r3"`) {
		t.Fatalf("expected the input to stay truncated: %q", tr)
	}
	if strings.Contains(tr, "2. read [") {
		t.Fatalf("non-task call tagged: %q", tr)
	}
}

// omp 18.1.21 emits tool calls as standalone tool_execution_start events
// (toolName/args/toolCallId), not tool_use content blocks; ToolCalls must
// recover them, deduped by toolCallId, or a run's recorded tool calls come back
// empty even when tools ran (#195).
func TestToolCallsExtractsToolExecutionEvents(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"echo AAA111"}}
{"type":"tool_execution_update","toolCallId":"c1","toolName":"bash","args":{"command":"echo AAA111"},"partialResult":"A"}
{"type":"tool_execution_end","toolCallId":"c1","toolName":"bash","result":"AAA111"}
{"type":"tool_execution_start","toolCallId":"c2","toolName":"read","args":{"path":"x"}}
`)
	calls := ToolCalls(raw)
	if len(calls) != 2 {
		t.Fatalf("want 2 tool calls, got %d: %+v", len(calls), calls)
	}
	if calls[0].Name != "bash" || calls[1].Name != "read" {
		t.Fatalf("names = %q,%q", calls[0].Name, calls[1].Name)
	}
	if !strings.Contains(calls[0].Input, "echo AAA111") {
		t.Fatalf("args not captured: %q", calls[0].Input)
	}
	if tr := ToolTrace(raw); !strings.HasPrefix(tr, "1. bash") {
		t.Fatalf("trace = %q", tr)
	}
}
