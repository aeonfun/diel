package omp

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

// fakeJSONLOMP prints events, then sleeps for linger (so a limit stop has a
// live process to kill), touches $MARKER and exits with code.
func fakeJSONLOMP(t *testing.T, events string, linger string, code int) (bin, marker string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake omp is a POSIX shell script")
	}
	isolateOMPResolution(t)
	dir := t.TempDir()
	bin = filepath.Join(dir, "omp")
	marker = filepath.Join(dir, "finished")
	script := "#!/bin/sh\n[ \"$1\" = \"--version\" ] && { echo fake-omp; exit 0; }\ncat <<'JSONL'\n" + events + "JSONL\n" +
		"sleep " + linger + "\ntouch '" + marker + "'\nexit " + strconv.Itoa(code) + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, marker
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// A sync task call, in the shapes omp 18.8.3 writes (task/index.ts): live
// tool_execution_update snapshots carry each child's running cost in
// partialResult.details.progress[].cost, and the end carries the children's
// summed usage in result.details.usage. None of the children's own messages
// reach the parent stream.
const taskRunEvents = `{"type":"session","version":3,"id":"s1"}
{"type":"turn_start"}
{"type":"message_end","message":{"role":"assistant","api":"anthropic-messages","provider":"anthropic","model":"claude-sonnet-5","stopReason":"toolUse","content":[{"type":"toolCall","id":"toolu_1","name":"task","arguments":{"tasks":[{"assignment":"hunt a"},{"assignment":"hunt b"}]}}],"usage":{"input":1000,"output":200,"cacheRead":0,"cacheWrite":500,"totalTokens":1700,"cost":{"input":0.003,"output":0.003,"cacheRead":0,"cacheWrite":0.004,"total":0.1}}}}
{"type":"tool_execution_start","toolCallId":"toolu_1","toolName":"task","args":{"tasks":[{"assignment":"hunt a"},{"assignment":"hunt b"}]}}
{"type":"tool_execution_update","toolCallId":"toolu_1","toolName":"task","args":{},"partialResult":{"content":[{"type":"text","text":"Running 2 agents..."}],"details":{"projectAgentsDir":null,"results":[],"totalDurationMs":900,"progress":[{"index":0,"id":"0-Hunter","agent":"task","status":"running","task":"hunt a","recentTools":[],"recentOutput":[],"toolCount":2,"requests":1,"tokens":4000,"cost":0.05,"durationMs":900},{"index":1,"id":"1-Hunter","agent":"task","status":"running","task":"hunt b","recentTools":[],"recentOutput":[],"toolCount":1,"requests":1,"tokens":3000,"cost":0.04,"durationMs":900}]}}}
{"type":"tool_execution_update","toolCallId":"toolu_1","toolName":"task","args":{},"partialResult":{"content":[{"type":"text","text":"Running 2 agents..."}],"details":{"projectAgentsDir":null,"results":[],"totalDurationMs":4100,"progress":[{"index":0,"id":"0-Hunter","agent":"task","status":"completed","task":"hunt a","recentTools":[],"recentOutput":[],"toolCount":6,"requests":3,"tokens":9000,"cost":0.12,"durationMs":4000},{"index":1,"id":"1-Hunter","agent":"task","status":"running","task":"hunt b","recentTools":[],"recentOutput":[],"toolCount":4,"requests":2,"tokens":7000,"cost":0.09,"durationMs":4100}]}}}
{"type":"tool_execution_end","toolCallId":"toolu_1","toolName":"task","result":{"content":[{"type":"text","text":"2 agents finished"}],"details":{"projectAgentsDir":null,"results":[{"index":0,"id":"0-Hunter","exitCode":0},{"index":1,"id":"1-Hunter","exitCode":0}],"totalDurationMs":6000,"usage":{"input":20000,"output":3000,"cacheRead":40000,"cacheWrite":1000,"totalTokens":64000,"cost":{"input":0.06,"output":0.045,"cacheRead":0.012,"cacheWrite":0.003,"total":0.25}}}}}
{"type":"turn_end","message":{"role":"assistant","api":"anthropic-messages","provider":"anthropic","model":"claude-sonnet-5","stopReason":"toolUse","content":[],"usage":{"input":1000,"output":200,"cacheRead":0,"cacheWrite":500,"totalTokens":1700,"cost":{"input":0.003,"output":0.003,"cacheRead":0,"cacheWrite":0.004,"total":0.1}}},"toolResults":[{"role":"toolResult","toolCallId":"toolu_1","toolName":"task","content":[{"type":"text","text":"2 agents finished"}],"details":{"usage":{"input":20000,"output":3000,"cost":{"total":0.25}}},"isError":false}]}
{"type":"turn_start"}
{"type":"message_end","message":{"role":"assistant","api":"anthropic-messages","provider":"anthropic","model":"claude-sonnet-5","stopReason":"stop","content":[{"type":"text","text":"two findings"}],"usage":{"input":1500,"output":100,"cacheRead":1000,"cacheWrite":0,"totalTokens":2600,"cost":{"input":0.0045,"output":0.0015,"cacheRead":0.0003,"cacheWrite":0,"total":0.05}}}}
{"type":"turn_end","message":{"role":"assistant","api":"anthropic-messages","provider":"anthropic","model":"claude-sonnet-5","stopReason":"stop","content":[{"type":"text","text":"two findings"}],"usage":{"input":1500,"output":100,"cacheRead":1000,"cacheWrite":0,"totalTokens":2600,"cost":{"input":0.0045,"output":0.0015,"cacheRead":0.0003,"cacheWrite":0,"total":0.05}}},"toolResults":[]}
{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"two findings"}]}]}
`

// A task child's usage counts toward the run: its tokens and cost are added
// once, from the end, and the live progress figures it replaces are not added
// on top. Before, the run recorded only the parent's two turns.
func TestParseAddsTaskChildUsage(t *testing.T) {
	t.Parallel()
	res, err := Parse([]byte(taskRunEvents))
	if err != nil {
		t.Fatal(err)
	}
	u := res.Usage
	if u.InputTokens != 1000+1500+20000 || u.OutputTokens != 200+100+3000 {
		t.Errorf("tokens = %d in / %d out, want the parent's plus the children's", u.InputTokens, u.OutputTokens)
	}
	if u.CacheCreate != 500+1000 || u.CacheRead != 1000+40000 {
		t.Errorf("cache = %d write / %d read, want cacheWrite counted", u.CacheCreate, u.CacheRead)
	}
	if !near(u.CostUSD, 0.1+0.05+0.25) {
		t.Errorf("cost = %v, want 0.40 (parent 0.15 + children 0.25, progress not added)", u.CostUSD)
	}
}

// The live meter and the parsed result agree on the same stream, children
// included, so the cost a run is stopped at is the cost the ledger records.
func TestExecMeterAgreesWithParseOnChildCost(t *testing.T) {
	bin, _ := fakeJSONLOMP(t, taskRunEvents, "0", 0)
	res, err := Exec{}.Run(context.Background(), Request{Binary: bin, Workspace: t.TempDir(), Prompt: "scan"})
	if err != nil {
		t.Fatal(err)
	}
	if !near(res.Metered.CostUSD, res.Usage.CostUSD) || !near(res.Metered.CostUSD, 0.4) {
		t.Fatalf("metered %v, parsed %v, want both 0.40", res.Metered.CostUSD, res.Usage.CostUSD)
	}
	if res.Metered.ToolCalls != 1 || res.Metered.Turns != 2 {
		t.Errorf("metered = %+v, want the parent's 1 call and 2 turns (children's are not added)", res.Metered)
	}
}

// max_run_cost_usd trips on a child's live progress cost while the task call
// is still running, not only after it returns: a runaway child was invisible
// to the meter until then.
func TestExecStopsRunOnChildProgressCost(t *testing.T) {
	events := `{"type":"turn_start"}
{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-5","stopReason":"toolUse","content":[],"usage":{"input":1000,"output":200,"cost":{"total":0.1}}}}
{"type":"tool_execution_start","toolCallId":"toolu_1","toolName":"task","args":{"tasks":[{"assignment":"a"}]}}
{"type":"tool_execution_update","toolCallId":"toolu_1","toolName":"task","args":{},"partialResult":{"content":[{"type":"text","text":"Running agent 0-Hunter..."}],"details":{"projectAgentsDir":null,"results":[],"totalDurationMs":100,"progress":[{"index":0,"id":"0-Hunter","agent":"task","status":"running","task":"a","recentTools":[],"recentOutput":[],"toolCount":40,"requests":20,"tokens":400000,"cost":0.3,"durationMs":100}]}}}
{"type":"tool_execution_update","toolCallId":"toolu_1","toolName":"task","args":{},"partialResult":{"content":[{"type":"text","text":"Running agent 0-Hunter..."}],"details":{"projectAgentsDir":null,"results":[],"totalDurationMs":200,"progress":[{"index":0,"id":"0-Hunter","agent":"task","status":"running","task":"a","recentTools":[],"recentOutput":[],"toolCount":80,"requests":40,"tokens":800000,"cost":0.45,"durationMs":200}]}}}
`
	bin, marker := fakeJSONLOMP(t, events, "5", 0)
	start := time.Now()
	res, err := Exec{}.Run(context.Background(), Request{Binary: bin, Workspace: t.TempDir(), Prompt: "scan", Limits: Limits{MaxCostUSD: 0.5}})
	var le *LimitError
	if !errors.As(err, &le) || le.Bound != "max_run_cost_usd" {
		t.Fatalf("err = %v, want a max_run_cost_usd stop", err)
	}
	if !near(le.Used, 0.55) {
		t.Errorf("used = %v, want 0.55 (parent 0.10 + child 0.45, the earlier 0.30 snapshot replaced)", le.Used)
	}
	if _, statErr := os.Stat(marker); statErr == nil || time.Since(start) > 4*time.Second {
		t.Fatal("the run was not stopped while the child was still running")
	}
	if !near(res.Metered.CostUSD, 0.55) {
		t.Errorf("metered cost = %v, want 0.55", res.Metered.CostUSD)
	}
}

// A child that fails ends with no usage; what its last progress showed is
// kept rather than dropped.
func TestParseKeepsProgressCostOfAFailedChild(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"tool_execution_start","toolCallId":"c1","toolName":"task","args":{}}
{"type":"tool_execution_update","toolCallId":"c1","toolName":"task","args":{},"partialResult":{"content":[],"details":{"results":[],"progress":[{"index":0,"id":"0-A","status":"running","cost":0.07}]}}}
{"type":"tool_execution_end","toolCallId":"c1","toolName":"task","result":{"content":[{"type":"text","text":"Task execution failed: boom"}],"isError":true,"details":{"projectAgentsDir":null,"results":[],"totalDurationMs":50,"progress":[{"index":0,"id":"0-A","status":"failed","cost":0.08}]}},"isError":true}
{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"done"}],"usage":{"input":10,"output":2,"cost":{"total":0.01}}}}
`)
	res, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !near(res.Usage.CostUSD, 0.09) {
		t.Fatalf("cost = %v, want 0.09 (parent 0.01 + the failed child's final progress 0.08)", res.Usage.CostUSD)
	}
}

// A tool whose details happen to hold a usage field but is not a subagent
// (no results or progress) is not read as child spend.
func TestParseIgnoresUsageOfNonSubagentTools(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"tool_execution_start","toolCallId":"c1","toolName":"generate_image","args":{}}
{"type":"tool_execution_end","toolCallId":"c1","toolName":"generate_image","result":{"content":[{"type":"text","text":"saved"}],"details":{"usage":{"input":100,"output":100,"cost":{"total":9}}}}}
{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"done"}],"usage":{"input":10,"output":2,"cost":{"total":0.01}}}}
`)
	res, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !near(res.Usage.CostUSD, 0.01) || res.Usage.InputTokens != 10 {
		t.Fatalf("usage = %+v, want the parent's only", res.Usage)
	}
}
