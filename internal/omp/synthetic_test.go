package omp

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A turn that ends on a provider error with tool calls already streamed: omp
// 18.8.3 (agent-loop.ts createAbortedToolResult) pairs each with a synthetic
// tool_execution_start/end that never ran (details.__synthetic). Two real
// calls came first, so with max_tool_calls = 2 the synthetic ones would cross
// the bound.
const erroredTurnWithToolCalls = `{"type":"session","version":3,"id":"s1"}
{"type":"turn_start"}
{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-5","stopReason":"toolUse","content":[{"type":"text","text":"reading both files"},{"type":"toolCall","id":"toolu_1","name":"read","arguments":{"path":"a"}},{"type":"toolCall","id":"toolu_2","name":"read","arguments":{"path":"b"}}],"usage":{"input":100,"output":20,"cost":{"total":0.01}}}}
{"type":"tool_execution_start","toolCallId":"toolu_1","toolName":"read","args":{"path":"a"}}
{"type":"tool_execution_start","toolCallId":"toolu_2","toolName":"read","args":{"path":"b"}}
{"type":"tool_execution_end","toolCallId":"toolu_1","toolName":"read","result":{"content":[{"type":"text","text":"A"}]},"isError":false}
{"type":"tool_execution_end","toolCallId":"toolu_2","toolName":"read","result":{"content":[{"type":"text","text":"B"}]},"isError":false}
{"type":"turn_end","message":{"role":"assistant","stopReason":"toolUse","content":[],"usage":{"input":100,"output":20,"cost":{"total":0.01}}},"toolResults":[]}
{"type":"turn_start"}
{"type":"message_start","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-5","content":[]}}
{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-5","stopReason":"error","errorMessage":"429 {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"Number of request tokens has exceeded your per-minute rate limit\"}}","content":[{"type":"toolCall","id":"toolu_3","name":"bash","arguments":{"command":"make"}},{"type":"toolCall","id":"toolu_4","name":"bash","arguments":{"command":"make test"}}],"usage":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"totalTokens":0,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0}}}}
{"type":"tool_execution_start","toolCallId":"toolu_3","toolName":"bash","args":{"command":"make"}}
{"type":"tool_execution_end","toolCallId":"toolu_3","toolName":"bash","result":{"content":[{"type":"text","text":"Tool call was not executed because the provider stream ended with an error before the tool could run: 429"}],"details":{"__synthetic":true,"source":"assistant_stop_error","executed":false,"upstreamError":"429"}},"isError":true}
{"type":"message_start","message":{"role":"toolResult","toolCallId":"toolu_3","toolName":"bash","content":[],"isError":true}}
{"type":"message_end","message":{"role":"toolResult","toolCallId":"toolu_3","toolName":"bash","content":[],"isError":true}}
{"type":"tool_execution_start","toolCallId":"toolu_4","toolName":"bash","args":{"command":"make test"}}
{"type":"tool_execution_end","toolCallId":"toolu_4","toolName":"bash","result":{"content":[{"type":"text","text":"Tool call was not executed because the provider stream ended with an error before the tool could run: 429"}],"details":{"__synthetic":true,"source":"assistant_stop_error","executed":false,"upstreamError":"429"}},"isError":true}
{"type":"message_start","message":{"role":"toolResult","toolCallId":"toolu_4","toolName":"bash","content":[],"isError":true}}
{"type":"message_end","message":{"role":"toolResult","toolCallId":"toolu_4","toolName":"bash","content":[],"isError":true}}
{"type":"turn_end","message":{"role":"assistant","stopReason":"error","errorMessage":"429","content":[]},"toolResults":[]}
{"type":"agent_end","messages":[]}
`

// Synthetic results of calls that never ran are not tool calls: the run fails
// on the 429 it hit (rate_limited, which cascades and pauses the provider), not
// on a max_tool_calls stop that never cascades.
func TestSyntheticToolResultsDoNotCrossMaxToolCalls(t *testing.T) {
	bin, _ := fakeJSONLOMP(t, erroredTurnWithToolCalls, "0", 1)
	res, err := Exec{}.Run(context.Background(), Request{Binary: bin, Workspace: t.TempDir(), Prompt: "scan", Limits: Limits{MaxToolCalls: 2}})
	var le *LimitError
	if errors.As(err, &le) {
		t.Fatalf("synthetic tool results tripped %s", le.Bound)
	}
	if got := Classify(err); got != "rate_limited" {
		t.Fatalf("classified %q, want rate_limited (%v)", got, err)
	}
	if res.Metered.ToolCalls != 2 {
		t.Fatalf("metered tool calls = %d, want the 2 that ran", res.Metered.ToolCalls)
	}
}

// --max-time fires between turns: omp 18.8.3 (agent.ts, the abort path with no
// turn open) opens a turn just to carry the zero-usage abort message. With
// max_turns = 2 that synthetic third turn crossed the bound, so a timeout was
// recorded as a max_turns stop.
const abortBetweenTurns = `{"type":"session","version":3,"id":"s1"}
{"type":"turn_start"}
{"type":"message_start","message":{"role":"user","content":[{"type":"text","text":"scan"}]}}
{"type":"message_end","message":{"role":"user","content":[{"type":"text","text":"scan"}]}}
{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-5","stopReason":"toolUse","content":[{"type":"toolCall","id":"toolu_1","name":"read","arguments":{"path":"a"}}],"usage":{"input":100,"output":20,"cost":{"total":0.01}}}}
{"type":"tool_execution_start","toolCallId":"toolu_1","toolName":"read","args":{"path":"a"}}
{"type":"tool_execution_end","toolCallId":"toolu_1","toolName":"read","result":{"content":[{"type":"text","text":"A"}]},"isError":false}
{"type":"turn_end","message":{"role":"assistant","stopReason":"toolUse","content":[]},"toolResults":[]}
{"type":"turn_start"}
{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-5","stopReason":"toolUse","content":[{"type":"text","text":"partial findings so far"}],"usage":{"input":150,"output":30,"cost":{"total":0.02}}}}
{"type":"turn_end","message":{"role":"assistant","stopReason":"toolUse","content":[]},"toolResults":[]}
{"type":"turn_start"}
{"type":"message_start","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-5","content":[{"type":"text","text":""}]}}
{"type":"message_end","message":{"role":"assistant","api":"anthropic-messages","provider":"anthropic","model":"claude-sonnet-5","content":[{"type":"text","text":""}],"usage":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"totalTokens":0,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0}},"stopReason":"aborted","errorMessage":"Deadline exceeded"}}
{"type":"turn_end","message":{"role":"assistant","stopReason":"aborted","errorMessage":"Deadline exceeded","content":[]},"toolResults":[]}
{"type":"agent_end","messages":[]}
`

func TestAbortBetweenTurnsIsATimeoutNotMaxTurns(t *testing.T) {
	bin, _ := fakeJSONLOMP(t, abortBetweenTurns, "0", 1)
	res, err := Exec{}.Run(context.Background(), Request{Binary: bin, Workspace: t.TempDir(), Prompt: "scan", Limits: Limits{MaxTurns: 2}})
	var le *LimitError
	if errors.As(err, &le) {
		t.Fatalf("the synthetic abort turn tripped %s", le.Bound)
	}
	if got := Classify(err); got != "timeout" {
		t.Fatalf("classified %q, want timeout (%v)", got, err)
	}
	if res.Metered.Turns != 2 {
		t.Fatalf("metered turns = %d, want the 2 real ones", res.Metered.Turns)
	}
}

// A real crossing still stops the run when nothing follows it: a held start
// trips after heldGrace, and a real call's end (not synthetic) trips at once.
func TestMeterHeldCrossingStillTrips(t *testing.T) {
	t.Parallel()
	stopped := make(chan struct{}, 1)
	m := newMeter(Limits{MaxTurns: 1}, func() { stopped <- struct{}{} })
	_, _ = m.Write([]byte("{\"type\":\"turn_start\"}\n{\"type\":\"turn_start\"}\n"))
	select {
	case <-stopped:
	case <-time.After(5 * heldGrace):
		t.Fatal("a held turn crossing never tripped")
	}
	if used, err := m.finish(); err == nil || err.Bound != "max_turns" || used.Turns != 2 {
		t.Fatalf("finish = %+v, %v", used, err)
	}

	m = newMeter(Limits{MaxToolCalls: 1}, func() {})
	_, _ = m.Write([]byte(`{"type":"tool_execution_start","toolCallId":"a","toolName":"bash","args":{}}
{"type":"tool_execution_start","toolCallId":"b","toolName":"bash","args":{}}
{"type":"tool_execution_end","toolCallId":"b","toolName":"bash","result":{"content":[{"type":"text","text":"ok"}]}}
`))
	m.mu.Lock()
	err := m.err
	m.mu.Unlock()
	if err == nil || err.Bound != "max_tool_calls" {
		t.Fatalf("a real call's end must trip at once, err = %v", err)
	}

	// A crossing still held when the stream closes is settled as real.
	m = newMeter(Limits{MaxToolCalls: 1}, func() {})
	_, _ = m.Write([]byte("{\"type\":\"tool_execution_start\",\"toolCallId\":\"a\"}\n{\"type\":\"tool_execution_start\",\"toolCallId\":\"b\"}\n"))
	if _, err := m.finish(); err == nil || err.Bound != "max_tool_calls" {
		t.Fatalf("finish err = %v, want max_tool_calls", err)
	}
}

// --max-time fires during a tool call: omp 18.8.3 cancels the tool, closes
// the turn and exits 0 with no abort message and no answer (seen live with a
// checkpointing skill stopped at --timeout 2m). That is a timeout, not the
// opaque "no assistant text" error, but only when the run actually used its
// budget.
const abortDuringTool = `{"type":"session","version":3,"id":"s1"}
{"type":"turn_start"}
{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-5-5","stopReason":"toolUse","content":[{"type":"toolCall","id":"toolu_1","name":"bash","arguments":{"command":"sleep 900"}}],"usage":{"input":2,"output":111,"cost":{"total":0.0002}}}}
{"type":"tool_execution_start","toolCallId":"toolu_1","toolName":"bash","args":{"command":"sleep 900"}}
{"type":"tool_execution_end","toolCallId":"toolu_1","toolName":"bash","result":{"content":[{"type":"text","text":"[Command cancelled]\n"}]},"isError":true}
{"type":"turn_end","message":{"role":"assistant","stopReason":"toolUse","content":[]},"toolResults":[]}
{"type":"agent_end","messages":[]}
`

func TestAbortDuringToolAtMaxTimeIsATimeout(t *testing.T) {
	bin, _ := fakeJSONLOMP(t, abortDuringTool, "1", 0)
	_, err := Exec{}.Run(context.Background(), Request{Binary: bin, Workspace: t.TempDir(), Prompt: "scan", MaxTime: time.Second})
	if got := Classify(err); got != ClassTimeout || !errors.Is(err, ErrNoAssistantText) {
		t.Fatalf("classified %q (%v), want timeout", got, err)
	}
	bin, _ = fakeJSONLOMP(t, abortDuringTool, "0", 0)
	_, err = Exec{}.Run(context.Background(), Request{Binary: bin, Workspace: t.TempDir(), Prompt: "scan", MaxTime: time.Hour})
	if got := Classify(err); got == ClassTimeout {
		t.Fatalf("a run well inside its budget classified as timeout: %v", err)
	}
}
