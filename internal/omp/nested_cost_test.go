package omp

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
)

// A nested engine run a skill starts from bash reports its spend outside the
// stream (Request.ExtraCost). It counts toward max_run_cost_usd the moment the
// bash call that ran it ends, and only what it grew by during this attempt:
// spend an earlier cascade attempt already carried over is not counted twice.
func TestExecCountsExtraCostTowardTheCostLimit(t *testing.T) {
	events := `{"type":"turn_start"}
{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-5","stopReason":"toolUse","content":[],"usage":{"input":1000,"output":200,"cost":{"total":0.1}}}}
{"type":"tool_execution_start","toolCallId":"toolu_1","toolName":"bash","args":{"command":"aeon run vuln-scanner"}}
{"type":"tool_execution_end","toolCallId":"toolu_1","toolName":"bash","result":{"content":[{"type":"text","text":"{}"}]}}
`
	bin, _ := fakeJSONLOMP(t, events, "0", 0)
	var calls atomic.Int32
	extra := func() float64 {
		// 2.0 was spent before this attempt; the nested run adds 0.6 by
		// the time its bash call ends.
		if calls.Add(1) <= 2 {
			return 2.0
		}
		return 2.6
	}
	res, err := Exec{}.Run(context.Background(), Request{Binary: bin, Workspace: t.TempDir(), Prompt: "scan", Limits: Limits{MaxCostUSD: 0.5}, ExtraCost: extra})
	var le *LimitError
	if !errors.As(err, &le) || le.Bound != "max_run_cost_usd" {
		t.Fatalf("err = %v, want a max_run_cost_usd stop once the nested run reported", err)
	}
	if !near(le.Used, 0.7) || !near(res.Metered.CostUSD, 0.7) {
		t.Fatalf("used = %v, metered = %v, want 0.7 (0.1 own + 0.6 nested, the earlier 2.0 not recounted)", le.Used, res.Metered.CostUSD)
	}
}

func TestMeterWithoutExtraCostIsUnchanged(t *testing.T) {
	t.Parallel()
	m := newMeter(Limits{MaxCostUSD: 0.5}, func() {})
	_, _ = m.Write([]byte(`{"type":"message_end","message":{"role":"assistant","stopReason":"toolUse","usage":{"input":1,"output":1,"cost":{"total":0.1}}}}
{"type":"tool_execution_start","toolCallId":"a","toolName":"bash","args":{}}
{"type":"tool_execution_end","toolCallId":"a","toolName":"bash","result":{"content":[{"type":"text","text":"ok"}]}}
`))
	if used, err := m.finish(); err != nil || !near(used.CostUSD, 0.1) {
		t.Fatalf("finish = %+v, %v", used, err)
	}
}
