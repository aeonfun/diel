package langfuse

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/omp"
)

// gen is one model call recovered from an omp stream: an assistant message,
// with the messages that led to it since the previous one.
type gen struct {
	Start, End      time.Time
	CompletionStart time.Time
	Model           string
	Provider        string
	Usage           omp.Usage
	HasUsage        bool
	Input           []map[string]any
	Output          map[string]any
	StopReason      string
	Err             string
}

// call is one tool call: started by an assistant message, ended by its
// tool_execution_end and the tool result message that follows.
type call struct {
	ID         string
	Name       string
	Start, End time.Time
	Args       any
	Result     string
	IsError    bool
	Ended      bool
	Async      bool
	// Child is the spend of a task tool's sub-agents, which omp reports only
	// on the tool's end event.
	Child    omp.Usage
	HasChild bool
	// Agents is each sub-agent the call ran, from the end event's
	// details.results, with its own model and spend.
	Agents []subAgent
}

// subAgent is one item of a task call: a child loop with its own model. None
// of its messages reach the parent stream; omp reports its model, spend and
// reply on the parent call's end event.
type subAgent struct {
	ID         string
	Agent      string
	Index      int
	Provider   string
	Model      string
	Thinking   string
	Usage      omp.Usage
	HasUsage   bool
	Duration   time.Duration
	Requests   int
	ExitCode   int
	Assignment string
	Output     string
	Stderr     string
}

// parseStream reads an omp --mode json stream into its model calls and tool
// calls, in stream order. Times come from the messages' own epoch-ms fields
// (timestamp, completedAt, ttft); a stream that carries none leaves them
// zero for the caller to fill.
func parseStream(raw []byte) ([]gen, []*call) {
	return parseStreamFrom(bytes.NewReader(raw))
}

// maxStreamLine bounds one stream event parseStreamFrom will hold. A longer
// line is skipped like any other line that does not parse.
const maxStreamLine = 32 << 20

// parseStreamFrom is parseStream reading r a line at a time, so the stream is
// never held whole.
func parseStreamFrom(r io.Reader) ([]gen, []*call) {
	br := bufio.NewReaderSize(r, 256<<10)
	var gens []gen
	var calls []*call
	byID := map[string]*call{}
	var pending []map[string]any
	getCall := func(id, name string) *call {
		if c, ok := byID[id]; ok && id != "" {
			return c
		}
		c := &call{ID: id, Name: name}
		calls = append(calls, c)
		if id != "" {
			byID[id] = c
		}
		return c
	}
	for {
		line, more := readStreamLine(br)
		if !more {
			break
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var ev map[string]any
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		switch typ, _ := ev["type"].(string); typ {
		case "message_end":
			msg, _ := ev["message"].(map[string]any)
			if msg == nil {
				continue
			}
			switch role, _ := msg["role"].(string); role {
			case "user":
				pending = append(pending, map[string]any{"role": "user", "content": blocksText(msg["content"])})
			case "toolResult":
				id, _ := msg["toolCallId"].(string)
				name, _ := msg["toolName"].(string)
				text := blocksText(msg["content"])
				pending = append(pending, map[string]any{"role": "tool", "tool_call_id": id, "name": name, "content": text})
				c := getCall(id, name)
				if at := msTime(msg, "timestamp"); !at.IsZero() {
					c.End = at
				}
				if !c.Ended {
					c.Result = text
					c.IsError, _ = msg["isError"].(bool)
				}
			case "assistant":
				g := assistantGen(msg)
				g.Input = pending
				pending = nil
				for _, tc := range toolCalls(msg["content"]) {
					c := getCall(tc.id, tc.name)
					if c.Args == nil {
						c.Args = tc.args
					}
					if c.Start.IsZero() {
						c.Start = g.End
					}
				}
				gens = append(gens, g)
			}
		case "tool_execution_start":
			id, _ := ev["toolCallId"].(string)
			name, _ := ev["toolName"].(string)
			c := getCall(id, name)
			if c.Name == "" {
				c.Name = name
			}
			// The executed arguments, without the intent note omp adds to the
			// model's own tool call.
			if args, ok := ev["args"]; ok && args != nil {
				c.Args = args
			}
		case "tool_execution_end":
			id, _ := ev["toolCallId"].(string)
			name, _ := ev["toolName"].(string)
			c := getCall(id, name)
			c.Ended = true
			c.IsError, _ = ev["isError"].(bool)
			res, _ := ev["result"].(map[string]any)
			if res != nil {
				c.Result = blocksText(res["content"])
				details, _ := res["details"].(map[string]any)
				if u, ok := omp.UsageOf(details["usage"]); ok && !u.Unknown {
					c.Child, c.HasChild = u, true
				}
				if async, _ := details["async"].(map[string]any); async != nil {
					c.Async = async["state"] == "running"
				}
				c.Agents = subAgents(details["results"])
			}
		}
	}
	return gens, calls
}

// readStreamLine returns the next line of br without its newline; more is
// false at the end of the stream. A line over maxStreamLine comes back empty.
func readStreamLine(br *bufio.Reader) (line []byte, more bool) {
	var buf []byte
	too := false
	for {
		chunk, err := br.ReadSlice('\n')
		if !too {
			if len(buf)+len(chunk) > maxStreamLine {
				too, buf = true, nil
			} else {
				buf = append(buf, chunk...)
			}
		}
		switch err {
		case nil:
			return buf, true
		case bufio.ErrBufferFull:
			continue
		default:
			return buf, len(buf) > 0 || len(chunk) > 0
		}
	}
}

// subAgents reads a task call's details.results: one entry per sub-agent.
func subAgents(v any) []subAgent {
	items, _ := v.([]any)
	var out []subAgent
	for _, it := range items {
		m, _ := it.(map[string]any)
		if m == nil {
			continue
		}
		a := subAgent{Index: int(num(m["index"])), Requests: int(num(m["requests"])), ExitCode: int(num(m["exitCode"]))}
		a.ID, _ = m["id"].(string)
		a.Agent, _ = m["agent"].(string)
		a.Thinking, _ = m["resolvedThinkingLevel"].(string)
		a.Assignment, _ = m["assignment"].(string)
		a.Output, _ = m["output"].(string)
		a.Stderr, _ = m["stderr"].(string)
		// "anthropic/claude-sonnet-5-5"; resolvedModel adds ":<thinking>".
		model, _ := m["resolvedModelIdentity"].(string)
		if model == "" {
			model, _ = m["resolvedModel"].(string)
			model, _, _ = strings.Cut(model, ":")
		}
		if p, name, ok := strings.Cut(model, "/"); ok {
			a.Provider, a.Model = p, name
		} else {
			a.Model = model
		}
		if d := num(m["durationMs"]); d > 0 {
			a.Duration = time.Duration(d * float64(time.Millisecond))
		}
		if u, ok := omp.UsageOf(m["usage"]); ok && !u.Unknown {
			a.Usage, a.HasUsage = u, true
		}
		out = append(out, a)
	}
	return out
}

func assistantGen(msg map[string]any) gen {
	g := gen{}
	g.Model, _ = msg["model"].(string)
	g.Provider, _ = msg["provider"].(string)
	g.StopReason, _ = msg["stopReason"].(string)
	if em, _ := msg["errorMessage"].(string); strings.TrimSpace(em) != "" {
		g.Err = strings.TrimSpace(em)
	} else if g.StopReason == "error" || g.StopReason == "aborted" {
		g.Err = g.StopReason
	}
	g.Start = msTime(msg, "timestamp")
	g.End = msTime(msg, "completedAt")
	if g.End.IsZero() && !g.Start.IsZero() {
		if d := num(msg["duration"]); d > 0 {
			g.End = g.Start.Add(time.Duration(d * float64(time.Millisecond)))
		}
	}
	if ttft := num(msg["ttft"]); ttft > 0 && !g.Start.IsZero() {
		g.CompletionStart = g.Start.Add(time.Duration(ttft * float64(time.Millisecond)))
	}
	if u, ok := omp.UsageOf(msg["usage"]); ok {
		g.Usage, g.HasUsage = u, true
	}
	out := map[string]any{"role": "assistant"}
	var text, thinking []string
	var tcs []map[string]any
	blocks, _ := msg["content"].([]any)
	for _, b := range blocks {
		blk, _ := b.(map[string]any)
		switch t, _ := blk["type"].(string); t {
		case "text":
			if s, _ := blk["text"].(string); s != "" {
				text = append(text, s)
			}
		case "thinking":
			if s, _ := blk["thinking"].(string); s != "" {
				thinking = append(thinking, s)
			}
		case "toolCall":
			tcs = append(tcs, map[string]any{"id": blk["id"], "name": blk["name"], "arguments": blk["arguments"]})
		}
	}
	out["content"] = strings.Join(text, "\n\n")
	if len(thinking) > 0 {
		out["thinking"] = strings.Join(thinking, "\n\n")
	}
	if len(tcs) > 0 {
		out["tool_calls"] = tcs
	}
	g.Output = out
	return g
}

type toolCallBlock struct {
	id, name string
	args     any
}

func toolCalls(content any) []toolCallBlock {
	var out []toolCallBlock
	blocks, _ := content.([]any)
	for _, b := range blocks {
		blk, _ := b.(map[string]any)
		if t, _ := blk["type"].(string); t != "toolCall" {
			continue
		}
		id, _ := blk["id"].(string)
		name, _ := blk["name"].(string)
		out = append(out, toolCallBlock{id: id, name: name, args: blk["arguments"]})
	}
	return out
}

// blocksText joins the text of a message's content: a string, or blocks of
// which only text counts (an image is noted, not inlined).
func blocksText(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	blocks, _ := content.([]any)
	var parts []string
	for _, b := range blocks {
		blk, _ := b.(map[string]any)
		switch t, _ := blk["type"].(string); t {
		case "text":
			if s, _ := blk["text"].(string); s != "" {
				parts = append(parts, s)
			}
		case "image":
			parts = append(parts, "[image]")
		}
	}
	return strings.Join(parts, "\n")
}

func msTime(m map[string]any, key string) time.Time {
	ms := num(m[key])
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(int64(ms)).UTC()
}

func num(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case json.Number:
		f, _ := n.Float64()
		return f
	}
	return 0
}
