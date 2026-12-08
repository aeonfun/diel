package omp

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/aeonfun/aeon-next/internal/usage"
)

// Turns splits an omp JSONL stream into its model turns: each turn's usage and
// the tools it called, in stream order. A turn runs from turn_start to
// turn_end; usage is counted with the same per-turn dedupe as Parse
// (usageTally), so the turns sum to the run's own total (a task subagent's
// spend, which Parse adds from the tool's result, is not a turn). Tool names
// come from tool_execution_start events, deduped by call id as ToolCalls does. The model, provider, time to first token and
// generation time come from the assistant message's own fields (model,
// provider, ttft, timestamp to completedAt, both epoch ms), read once per
// message like the usage. A stream with no turn events returns nil.
func Turns(raw []byte) []usage.Turn {
	var out []usage.Turn
	var cur usage.Turn
	var tally usageTally
	open := false
	sawMeta := false
	seen := map[string]bool{}
	start := func() {
		cur = usage.Turn{N: len(out) + 1}
		tally = usageTally{}
		open = true
		sawMeta = false
	}
	meta := func(msg map[string]any) {
		if roleOf(msg) != "assistant" {
			return
		}
		sawMeta = true
		if m, _ := msg["model"].(string); m != "" {
			cur.Model = m
		}
		if p, _ := msg["provider"].(string); p != "" {
			cur.Provider = p
		}
		if ttft := floatNum(msg, "ttft"); ttft > 0 && cur.TTFTMs == 0 {
			cur.TTFTMs = int(ttft)
		}
		if at, done := floatNum(msg, "timestamp"), floatNum(msg, "completedAt"); at > 0 && done > at {
			cur.DurationMs += int(done - at)
		}
	}
	flush := func() {
		if !open {
			return
		}
		cur.In = tally.total.InputTokens
		cur.Out = tally.total.OutputTokens
		cur.CacheRead = tally.total.CacheRead
		cur.CacheCreate = tally.total.CacheCreate
		cur.CostUSD = tally.total.CostUSD
		out = append(out, cur)
		open = false
	}
	tool := func(id, name string) {
		if name = strings.TrimSpace(name); name == "" {
			return
		}
		if id != "" {
			if seen[id] {
				return
			}
			seen[id] = true
		}
		switch {
		case open:
			cur.Tools = append(cur.Tools, name)
		case len(out) > 0:
			// A tool that reports after its turn closed still belongs to it.
			out[len(out)-1].Tools = append(out[len(out)-1].Tools, name)
		default:
			start()
			cur.Tools = append(cur.Tools, name)
		}
	}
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
		case "turn_start":
			flush()
			start()
		case "message_end":
			msg, _ := ev["message"].(map[string]any)
			if msg == nil || (!open && roleOf(msg) != "assistant") {
				continue
			}
			if !open {
				start()
			}
			tally.messageEnd(msg["usage"])
			meta(msg)
		case "tool_execution_start":
			id, _ := ev["toolCallId"].(string)
			name, _ := ev["toolName"].(string)
			tool(id, name)
		case "turn_end":
			if !open {
				start()
			}
			var u any
			if msg, ok := ev["message"].(map[string]any); ok {
				u = msg["usage"]
				if !sawMeta {
					// The turn's message_end was missing: its turn_end copy is
					// the only one.
					meta(msg)
				}
			}
			tally.turnEnd(u)
			flush()
		}
	}
	flush()
	return out
}
