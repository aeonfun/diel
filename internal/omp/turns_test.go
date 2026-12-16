package omp

import (
	"math"
	"testing"
)

// TestTurnsSplitsPerTurnUsageAndTools: each turn carries its own deduped usage
// (message_end and turn_end repeat it) and the tools it called, and the turns
// sum to the total Parse reports.
func TestTurnsSplitsPerTurnUsageAndTools(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"session","id":"s1"}
{"type":"message_end","message":{"role":"user","content":"go"}}
{"type":"turn_start"}
{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"echo AAA111"}}
{"type":"tool_execution_end","toolCallId":"c1","toolName":"bash","result":"AAA111"}
{"type":"tool_execution_start","toolCallId":"c2","toolName":"read","args":{"path":"x"}}
{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"echo AAA111"}}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"toolCall","id":"c1","name":"bash"}],"usage":{"input_tokens":2834,"output_tokens":61,"cost":{"total":0.016}}}}
{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"one"}],"usage":{"input_tokens":2834,"output_tokens":61,"cost":{"total":0.016}}},"toolResults":[]}
{"type":"turn_start"}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"DONE"}],"usage":{"input_tokens":440,"output_tokens":5,"cache_read_input_tokens":2560,"cost":{"total":0.00363}}}}
{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"DONE"}],"usage":{"input_tokens":440,"output_tokens":5,"cache_read_input_tokens":2560,"cost":{"total":0.00363}}}}
{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"DONE"}]}]}
`)
	turns := Turns(raw)
	if len(turns) != 2 {
		t.Fatalf("turns = %+v, want 2", turns)
	}
	first, second := turns[0], turns[1]
	if first.N != 1 || first.In != 2834 || first.Out != 61 || math.Abs(first.CostUSD-0.016) > 1e-9 {
		t.Fatalf("turn 1 = %+v", first)
	}
	if len(first.Tools) != 2 || first.Tools[0] != "bash" || first.Tools[1] != "read" {
		t.Fatalf("turn 1 tools = %v, want [bash read] (the repeated bash call id counted once)", first.Tools)
	}
	if second.N != 2 || second.In != 440 || second.CacheRead != 2560 || len(second.Tools) != 0 {
		t.Fatalf("turn 2 = %+v", second)
	}
	res, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if first.In+second.In != res.Usage.InputTokens || first.Out+second.Out != res.Usage.OutputTokens {
		t.Fatalf("turns do not sum to the parsed total %+v", res.Usage)
	}
}

// TestTurnsEmptyStream: a stream with no turn events has no turns.
func TestTurnsEmptyStream(t *testing.T) {
	t.Parallel()
	if got := Turns([]byte(`{"type":"session","id":"s1"}`)); got != nil {
		t.Fatalf("turns = %+v, want nil", got)
	}
}

// TestTurnsCarryMessageMeta: a turn takes its model, provider, time to first
// token and generation time from the assistant message omp wrote, once, even
// though turn_end repeats the message.
func TestTurnsCarryMessageMeta(t *testing.T) {
	t.Parallel()
	msg := `{"role":"assistant","content":[{"type":"text","text":"DONE"}],"provider":"anthropic","model":"claude-haiku-4-5","timestamp":1789504853000,"completedAt":1789504857001,"ttft":1654.4,"usage":{"input":10,"output":447,"cacheRead":15404,"cacheWrite":10787,"cost":{"total":0.0253594}}}`
	raw := []byte(`{"type":"turn_start"}
{"type":"message_end","message":` + msg + `}
{"type":"turn_end","message":` + msg + `}
`)
	turns := Turns(raw)
	if len(turns) != 1 {
		t.Fatalf("turns = %+v", turns)
	}
	got := turns[0]
	if got.Model != "claude-haiku-4-5" || got.Provider != "anthropic" || got.TTFTMs != 1654 || got.DurationMs != 4001 {
		t.Fatalf("meta = %+v, want model, provider, ttft 1654ms and 4001ms generation (counted once)", got)
	}
	if got.CacheCreate != 10787 || got.CacheRead != 15404 {
		t.Fatalf("cache = %+v", got)
	}
}
