package omp

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// omp checks --max-time between turns: a run out of time returns after a
// toolUse turn with no error and exits 0. The last text it has is narration
// from an earlier turn, which used to be recorded as the run's answer (#473).
const textThenDeadline = `{"type":"session","version":3,"id":"s1"}
{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-5-5","stopReason":"toolUse","content":[{"type":"text","text":"i'll scan the repo now"},{"type":"toolCall","id":"toolu_1","name":"bash","arguments":{"command":"ls"}}],"usage":{"input":2,"output":20}}}
{"type":"tool_execution_start","toolCallId":"toolu_1","toolName":"bash","args":{"command":"ls"}}
{"type":"tool_execution_end","toolCallId":"toolu_1","toolName":"bash","result":{"content":[{"type":"text","text":"a.go\n"}]}}
{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-5-5","stopReason":"toolUse","content":[{"type":"toolCall","id":"toolu_2","name":"bash","arguments":{"command":"cat a.go"}}],"usage":{"input":2,"output":20}}}
{"type":"turn_end","message":{"role":"assistant","stopReason":"toolUse","content":[]},"toolResults":[]}
{"type":"agent_end","messages":[]}
`

// A silent abort ends the same way: the last assistant message is aborted
// with no errorMessage, and omp exits 0.
const textThenSilentAbort = `{"type":"session","version":3,"id":"s1"}
{"type":"message_end","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"text","text":"i'll scan the repo now"}]}}
{"type":"message_end","message":{"role":"assistant","stopReason":"aborted","content":[]}}
{"type":"agent_end","messages":[]}
`

const textThenCleanStop = `{"type":"session","version":3,"id":"s1"}
{"type":"message_end","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"text","text":"i'll scan the repo now"}]}}
{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"no findings"}]}}
{"type":"agent_end","messages":[]}
`

func TestTextThenMaxTimeIsATimeoutNotAnAnswer(t *testing.T) {
	bin, _ := fakeJSONLOMP(t, textThenDeadline, "1", 0)
	res, err := Exec{}.Run(context.Background(), Request{Binary: bin, Workspace: t.TempDir(), Prompt: "scan", MaxTime: time.Second})
	if err == nil {
		t.Fatal("a run that stopped at --max-time after a toolUse turn must not be a success")
	}
	if got := Classify(err); got != ClassTimeout {
		t.Fatalf("classified %q (%v), want timeout", got, err)
	}
	if !strings.Contains(err.Error(), "omp stopped at --max-time 1s before a final answer") {
		t.Fatalf("error = %q", err)
	}
	var re *RunError
	if !errors.As(err, &re) || !re.Partial {
		t.Fatalf("want a partial RunError, got %#v", err)
	}
	if res.Text != "i'll scan the repo now" || res.FinalStop != "toolUse" {
		t.Fatalf("text = %q, final stop = %q; the narration must be kept for the operator", res.Text, res.FinalStop)
	}
}

func TestTextThenSilentAbortIsNotAnAnswer(t *testing.T) {
	bin, _ := fakeJSONLOMP(t, textThenSilentAbort, "0", 0)
	res, err := Exec{}.Run(context.Background(), Request{Binary: bin, Workspace: t.TempDir(), Prompt: "scan", MaxTime: time.Hour})
	if err == nil {
		t.Fatal("a silently aborted run must not be a success")
	}
	if got := Classify(err); got == ClassTimeout {
		t.Fatalf("a run well inside its budget classified as timeout: %v", err)
	}
	if !strings.Contains(err.Error(), `last turn ended "aborted"`) {
		t.Fatalf("error = %q", err)
	}
	if res.Text != "i'll scan the repo now" {
		t.Fatalf("text = %q", res.Text)
	}

	// The chat path reads the same outcome.
	bin, _ = fakeJSONLOMP(t, textThenSilentAbort, "0", 0)
	sres, err := (Exec{}).Stream(context.Background(), StreamRequest{Binary: bin, Workspace: t.TempDir(), NoPTY: true, Prompt: "x"}, nil)
	if err == nil || sres.Text != "i'll scan the repo now" {
		t.Fatalf("stream: text = %q, err = %v", sres.Text, err)
	}
}

func TestCleanFinalStopIsAnAnswer(t *testing.T) {
	bin, _ := fakeJSONLOMP(t, textThenCleanStop, "0", 0)
	res, err := Exec{}.Run(context.Background(), Request{Binary: bin, Workspace: t.TempDir(), Prompt: "scan", MaxTime: time.Hour})
	if err != nil {
		t.Fatalf("a run ending on stop is a success: %v", err)
	}
	if res.Text != "no findings" || res.FinalStop != "stop" {
		t.Fatalf("text = %q, final stop = %q", res.Text, res.FinalStop)
	}
	// A stream that names no stop reason is taken as before.
	res, err = Parse([]byte(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`))
	if err != nil || res.Text != "done" || res.FinalStop != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

// agent_end carries the session's own message list; its last assistant
// message decides the final stop reason.
func TestParseFinalStopFromAgentEnd(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"so far"}]}}
{"type":"agent_end","messages":[{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"so far"}]},{"role":"user","content":"more"},{"role":"assistant","stopReason":"toolUse","content":[]}]}
`)
	res, err := Parse(raw)
	if err != nil || res.Text != "so far" || res.FinalStop != "toolUse" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

// omp ignores --max-time while a turn is wedged (a stalled provider socket, a
// stuck tool or MCP child). The engine kills it once the grace past --max-time
// is spent instead of waiting forever (#472).
func TestWedgedOMPIsKilledPastMaxTime(t *testing.T) {
	old := killGrace
	killGrace = 500 * time.Millisecond
	t.Cleanup(func() { killGrace = old })
	events := `{"type":"session","version":3,"id":"s1"}
{"type":"message_end","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"text","text":"i'll scan the repo now"}]}}
`
	bin, marker := fakeJSONLOMP(t, events, "30", 0)
	start := time.Now()
	res, err := Exec{}.Run(context.Background(), Request{Binary: bin, Workspace: t.TempDir(), Prompt: "scan", MaxTime: time.Second})
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Fatalf("a wedged omp ran %s past a 1s --max-time", elapsed)
	}
	if err == nil {
		t.Fatal("a killed run must be an error")
	}
	if got := Classify(err); got != ClassTimeout {
		t.Fatalf("classified %q (%v), want timeout", got, err)
	}
	if !strings.Contains(err.Error(), "was killed") || !strings.Contains(err.Error(), "context deadline exceeded") {
		t.Fatalf("error = %q", err)
	}
	if res.Text != "i'll scan the repo now" {
		t.Fatalf("text = %q", res.Text)
	}
	if _, serr := os.Stat(marker); serr == nil {
		t.Fatal("the fake omp ran to completion; it should have been killed")
	}
}
