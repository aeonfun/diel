package omp

import (
	"strings"
	"testing"
)

// Sequential foreground calls pair start->end cleanly: each ends, none is async,
// none overlaps.
func TestExecutionsPairsSequentialCalls(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"echo one"}}
{"type":"tool_execution_end","toolCallId":"c1","toolName":"bash","result":"one"}
{"type":"tool_execution_start","toolCallId":"c2","toolName":"read","args":{"path":"x"}}
{"type":"tool_execution_end","toolCallId":"c2","toolName":"read","result":"contents"}
`)
	ex := Executions(raw)
	if len(ex) != 2 {
		t.Fatalf("want 2 executions, got %d: %+v", len(ex), ex)
	}
	for i, e := range ex {
		if !e.Ended || !e.HasResult || e.Async || e.OverlapsPrior {
			t.Fatalf("call %d not clean sequential: %+v", i, e)
		}
	}
	if _, ok := BackgroundedUnjoined(raw); ok {
		t.Fatal("clean run flagged as backgrounded")
	}
}

func TestExecutionsCapturesPerChildTaskFailures(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"tool_execution_start","toolCallId":"c1","toolName":"task","args":{"tasks":[{"prompt":"a"},{"prompt":"b"}]}}
{"type":"tool_execution_end","toolCallId":"c1","toolName":"task","result":{"content":[{"type":"text","text":"2 agents finished"}],"details":{"results":[{"index":0,"exitCode":0},{"index":1,"exitCode":1}]}}}
`)
	ex := Executions(raw)
	if len(ex) != 1 || !ex[0].ChildResultsKnown || ex[0].ChildResults != 2 || ex[0].FailedChildResults != 1 {
		t.Fatalf("task child results = %+v", ex)
	}
}

// A backgrounded job is acknowledged by an end event whose result says the work
// was deferred; it must be marked Async and surface via BackgroundedUnjoined.
func TestExecutionsDetectsBackgroundedJob(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"sleep 300"}}
{"type":"tool_execution_end","toolCallId":"c1","toolName":"bash","result":"Backgrounded as job bg_1; result will be delivered automatically."}
`)
	ex := Executions(raw)
	if len(ex) != 1 || !ex[0].Async || !ex[0].Ended {
		t.Fatalf("want one async ended call, got %+v", ex)
	}
	name, ok := BackgroundedUnjoined(raw)
	if !ok || name != "bash" {
		t.Fatalf("BackgroundedUnjoined = %q,%v, want bash,true", name, ok)
	}
}

// A completed call whose reply talks about background work is not deferred: a
// 2-hunter task reporting a race in a background worker must still count.
func TestExecutionsIgnoresBackgroundMentionInResult(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"tool_execution_start","toolCallId":"c1","toolName":"task","args":{"tasks":[{"prompt":"a"},{"prompt":"b"}]}}
{"type":"tool_execution_end","toolCallId":"c1","toolName":"task","result":"hunter 2: the cache refresh is running in the background and its result will be delivered automatically to the caller, racing the lock"}
{"type":"tool_execution_start","toolCallId":"c2","toolName":"task","args":{"tasks":[{"prompt":"a"}]}}
{"type":"tool_execution_end","toolCallId":"c2","toolName":"task","result":{"content":[{"type":"text","text":"finding: a job runs in the background (Backgrounded as job x) without a lock"}]}}
`)
	for i, e := range Executions(raw) {
		if e.Async {
			t.Fatalf("call %d: a reply that mentions background work was classed as deferred: %+v", i, e)
		}
	}
	if _, ok := BackgroundedUnjoined(raw); ok {
		t.Fatal("completed calls flagged as backgrounded")
	}
}

// The acknowledgement is recognised in a text-block result as well as a string.
func TestExecutionsDetectsBackgroundedTextBlock(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"tool_execution_start","toolCallId":"c1","toolName":"task","args":{}}
{"type":"tool_execution_end","toolCallId":"c1","toolName":"task","result":{"content":[{"type":"text","text":"Backgrounded as job bg_2; result will be delivered automatically."}]}}
`)
	if _, ok := BackgroundedUnjoined(raw); !ok {
		t.Fatal("text-block acknowledgement not detected")
	}
}

// Interleaved start/end events mean the second call began before the first
// returned: it overlaps and is not strictly sequential.
func TestExecutionsDetectsOverlap(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"a"}}
{"type":"tool_execution_start","toolCallId":"c2","toolName":"bash","args":{"command":"b"}}
{"type":"tool_execution_end","toolCallId":"c1","toolName":"bash","result":"a"}
{"type":"tool_execution_end","toolCallId":"c2","toolName":"bash","result":"b"}
`)
	ex := Executions(raw)
	if len(ex) != 2 {
		t.Fatalf("want 2, got %d", len(ex))
	}
	if ex[0].OverlapsPrior {
		t.Fatal("first call should not overlap")
	}
	if !ex[1].OverlapsPrior {
		t.Fatal("second call started before the first ended; want OverlapsPrior")
	}
}

// A start with no matching end (the run finalized mid-call) is not ended; it is
// not treated as backgrounded, so it does not trigger the structural cap on its
// own - only the informed trace notes it.
func TestExecutionsUnfinishedCallIsNotBackgrounded(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"a"}}
`)
	ex := Executions(raw)
	if len(ex) != 1 || ex[0].Ended {
		t.Fatalf("want one unfinished call, got %+v", ex)
	}
	if _, ok := BackgroundedUnjoined(raw); ok {
		t.Fatal("an unfinished (not backgrounded) call must not report as backgrounded")
	}
}

// The informed trace annotates finish/timing state and appends a note listing
// each anomaly, so a scorer can enforce a sequential / exactly-once / foreground
// contract.
func TestToolTraceAnnotatesTimingAnomalies(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"tool_execution_start","toolCallId":"c1","toolName":"probe","args":{"n":1}}
{"type":"tool_execution_start","toolCallId":"c2","toolName":"probe","args":{"n":1}}
{"type":"tool_execution_end","toolCallId":"c2","toolName":"probe","result":"Backgrounded as job bg_1; result will be delivered automatically."}
{"type":"tool_execution_end","toolCallId":"c1","toolName":"probe","result":"ok"}
`)
	tr := ToolTrace(raw)
	if !strings.HasPrefix(tr, "1. probe") {
		t.Fatalf("trace lost its base numbering: %q", tr)
	}
	if !strings.Contains(tr, "backgrounded") {
		t.Fatalf("trace missing backgrounded annotation: %q", tr)
	}
	if !strings.Contains(tr, "overlaps an earlier still-running call") {
		t.Fatalf("trace missing overlap annotation: %q", tr)
	}
	if !strings.Contains(tr, "identical arguments more than once") {
		t.Fatalf("trace missing duplicate-call note: %q", tr)
	}
	if !strings.Contains(tr, "note (tool timing):") {
		t.Fatalf("trace missing timing note summary: %q", tr)
	}
}

// omp's bash puts the command's output preview and any notices before
// "Backgrounded as job", so a result that does not open with it is still
// deferred when details.async.state says the job is running (tools/bash.ts
// buildBackgroundStartResult). The same holds for an async task.
func TestExecutionsDetectsBackgroundFromAsyncState(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"npm run dev"}}
{"type":"tool_execution_end","toolCallId":"c1","toolName":"bash","result":{"content":[{"type":"text","text":"> app@1.0.0 dev\n> next dev\n\nNote: timeout disabled for this job.\n\nBackgrounded as job bg_3; result will be delivered automatically."}],"details":{"async":{"state":"running","jobId":"bg_3","type":"bash"},"timeoutDisabled":true}}}
{"type":"tool_execution_start","toolCallId":"c2","toolName":"task","args":{"tasks":[{"prompt":"a"}]}}
{"type":"tool_execution_end","toolCallId":"c2","toolName":"task","result":{"content":[{"type":"text","text":"Started 1 agent"}],"details":{"projectAgentsDir":null,"results":[],"totalDurationMs":12,"async":{"state":"running","jobId":"0-Hunter","type":"task"}}}}
{"type":"tool_execution_start","toolCallId":"c3","toolName":"bash","args":{"command":"make"}}
{"type":"tool_execution_end","toolCallId":"c3","toolName":"bash","result":{"content":[{"type":"text","text":"done"}],"details":{"async":{"state":"completed","jobId":"bg_4","type":"bash"}}}}
`)
	ex := Executions(raw)
	if len(ex) != 3 || !ex[0].Async || !ex[1].Async || ex[2].Async {
		t.Fatalf("want bash and task deferred, the completed job not: %+v", ex)
	}
	if name, ok := BackgroundedUnjoined(raw); !ok || name != "bash" {
		t.Fatalf("BackgroundedUnjoined = %q,%v, want bash,true", name, ok)
	}
}
