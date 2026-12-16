package omp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"
	"time"
)

// Limits bounds one run while it executes. A zero field leaves that bound off.
// The runner stops the run the moment a bound is crossed rather than flagging it
// afterwards: the tool call or turn that would exceed the limit is killed with
// the rest of omp's process group.
type Limits struct {
	MaxToolCalls int
	MaxTurns     int
	MaxCostUSD   float64
}

// Metered is what a run consumed, counted from its event stream as it arrived.
type Metered struct {
	ToolCalls int
	Turns     int
	CostUSD   float64
}

// Remaining returns the bounds left after m was consumed, so a cascade attempt
// shares the run's budget instead of starting a fresh one. ok is false when a
// bound is already spent: there is nothing left to hand the next attempt.
func (l Limits) Remaining(m Metered) (Limits, bool) {
	out := l
	if l.MaxToolCalls > 0 {
		if out.MaxToolCalls = l.MaxToolCalls - m.ToolCalls; out.MaxToolCalls <= 0 {
			return out, false
		}
	}
	if l.MaxTurns > 0 {
		if out.MaxTurns = l.MaxTurns - m.Turns; out.MaxTurns <= 0 {
			return out, false
		}
	}
	if l.MaxCostUSD > 0 {
		if out.MaxCostUSD = l.MaxCostUSD - m.CostUSD; out.MaxCostUSD <= 0 {
			return out, false
		}
	}
	return out, true
}

// LimitError is returned when a run was stopped for crossing one of its Limits.
// It is terminal: retrying on another provider would restart the same work.
type LimitError struct {
	Bound string // the diel.toml key: max_tool_calls, max_turns, max_run_cost_usd
	Limit float64
	Used  float64
}

func (e *LimitError) Error() string {
	return fmt.Sprintf("run stopped by %s: reached %s, limit %s", e.Bound, fmtBound(e.Used), fmtBound(e.Limit))
}

func fmtBound(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// meter counts a run's tool calls, turns and cost from omp's JSONL stdout as it
// is written, and calls stop once a bound is crossed. Exec.Run tees stdout into
// it; the counts it ends with are the run's Metered.
//
// Some starts omp emits did no work. When a turn ends on a provider error or an
// abort (--max-time included), omp 18.8 pairs each tool call the model had
// streamed with a synthetic start/end that never ran (details.__synthetic), and
// an abort between turns opens a turn_start just to carry a zero-usage error
// message. Counting those would turn a timeout into a max_turns or
// max_tool_calls stop and cost a cascade attempt budget it never used. So a
// start that would cross its bound is held until the next event shows whether
// it was real. omp writes what voids a synthetic start right after it; a real
// one trips at the next event or after heldGrace, whichever is first.
type meter struct {
	mu     sync.Mutex
	limits Limits
	stop   func()
	used   Metered
	usage  usageTally
	child  childTally
	err    *LimitError
	line   []byte
	held   *heldTrip
	// turnAssistant is set once the open turn's first assistant message ended,
	// so only that message can show the turn did nothing.
	turnAssistant bool
	// extra is spend outside the stream this attempt (Request.ExtraCost),
	// nil when there is none.
	extra func() float64
}

// heldTrip is a bound crossing waiting for the event after its start.
type heldTrip struct {
	bound       string
	limit, used float64
	toolCallID  string // max_tool_calls: the call that crossed it
	timer       *time.Timer
}

// heldGrace bounds how long a crossing start is held. omp writes a synthetic
// start and the event that voids it back to back, so this only delays the stop
// of a real call or turn that emits nothing else for a while.
var heldGrace = 250 * time.Millisecond

func newMeter(l Limits, stop func()) *meter {
	return &meter{limits: l, stop: stop}
}

// costUSD is the run's spend so far, for the live progress view. It locks
// because the held-trip timer can settle cost from another goroutine.
func (m *meter) costUSD() float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.used.CostUSD
}

func (m *meter) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.line = append(m.line, p...)
	for {
		i := bytes.IndexByte(m.line, '\n')
		if i < 0 {
			break
		}
		m.observe(m.line[:i])
		m.line = m.line[i+1:]
	}
	return len(p), nil
}

// finish settles a still-held crossing once the stream is closed and returns
// what the run consumed. A held start nothing voided was real.
func (m *meter) finish() (Metered, *LimitError) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.held != nil {
		m.fire(m.held)
	}
	return m.used, m.err
}

// meterEvent is the part of an event the meter reads. Result and PartialResult
// stay raw: they are decoded only for the events that can carry child usage.
type meterEvent struct {
	ToolCallID string `json:"toolCallId"`
	Message    struct {
		Role       string         `json:"role"`
		StopReason string         `json:"stopReason"`
		Usage      map[string]any `json:"usage"`
	} `json:"message"`
	Result        json.RawMessage `json:"result"`
	PartialResult json.RawMessage `json:"partialResult"`
}

func (m *meter) observe(line []byte) {
	typ := eventType(line)
	var ev meterEvent
	switch typ {
	case "turn_start", "message_start", "message_update":
		// No field needed; message_update is most of the stream and is skipped.
	case "tool_execution_update":
		// Only a subagent's progress snapshot carries cost.
		if !bytes.Contains(line, []byte(`"progress"`)) {
			break
		}
		fallthrough
	default:
		if json.Unmarshal(bytes.TrimSpace(line), &ev) != nil {
			return
		}
	}
	if h := m.held; h != nil {
		switch {
		case voids(h, typ, &ev):
			m.held = nil
			h.timer.Stop()
		case h.toolCallID == "" && waitsThroughTurnStart(typ, ev.Message.Role):
		default:
			m.fire(h)
		}
	}
	switch typ {
	case "turn_start":
		m.used.Turns++
		m.turnAssistant = false
		m.check("max_turns", float64(m.limits.MaxTurns), float64(m.used.Turns), "")
	case "tool_execution_start":
		m.used.ToolCalls++
		m.check("max_tool_calls", float64(m.limits.MaxToolCalls), float64(m.used.ToolCalls), ev.ToolCallID)
	case "tool_execution_update":
		if details := resultDetails(ev.PartialResult); details != nil {
			m.child.update(ev.ToolCallID, details)
			m.checkCost()
		}
	case "tool_execution_end":
		details := resultDetails(ev.Result)
		if isSynthetic(details) && m.used.ToolCalls > 0 {
			m.used.ToolCalls--
		}
		// A nested engine run reports its spend when it exits, which is
		// when the tool call that started it ends.
		if m.child.end(ev.ToolCallID, details) || m.extra != nil {
			m.checkCost()
		}
	case "message_end", "turn_end":
		var usage any
		if ev.Message.Usage != nil {
			usage = ev.Message.Usage
		}
		if typ == "message_end" {
			if ev.Message.Role == "assistant" && !m.turnAssistant {
				m.turnAssistant = true
				if emptyStop(&ev) && m.used.Turns > 0 {
					m.used.Turns--
				}
			}
			m.usage.messageEnd(usage)
		} else {
			m.usage.turnEnd(usage)
		}
		m.checkCost()
	}
}

// voids reports whether ev shows the held start did no work: the synthetic end
// of the held tool call, or a zero-usage error/abort as the held turn's first
// assistant message. The counters are put back by the event's own accounting.
func voids(h *heldTrip, typ string, ev *meterEvent) bool {
	if h.toolCallID != "" {
		return typ == "tool_execution_end" && ev.ToolCallID == h.toolCallID && isSynthetic(resultDetails(ev.Result))
	}
	return typ == "message_end" && ev.Message.Role == "assistant" && emptyStop(ev)
}

// waitsThroughTurnStart lists what can come between a turn_start and the
// message that decides whether the turn did anything: the opening of that
// message, and the user prompt omp echoes at the start of the first turn.
func waitsThroughTurnStart(typ, role string) bool {
	return typ == "message_start" || (typ == "message_end" && role != "assistant")
}

// emptyStop reports an assistant message that ended on an error or abort
// without spending anything: what omp emits for a turn that never reached the
// model, including the synthetic turn of an abort between turns.
func emptyStop(ev *meterEvent) bool {
	if sr := ev.Message.StopReason; sr != "error" && sr != "aborted" {
		return false
	}
	u, ok := parseUsage(ev.Message.Usage)
	return !ok || (u.InputTokens == 0 && u.OutputTokens == 0 && u.CostUSD == 0)
}

func (m *meter) checkCost() {
	m.used.CostUSD = m.usage.total.CostUSD + m.child.cost()
	if m.extra != nil {
		m.used.CostUSD += m.extra()
	}
	if m.limits.MaxCostUSD > 0 && m.used.CostUSD > m.limits.MaxCostUSD {
		m.trip("max_run_cost_usd", m.limits.MaxCostUSD, m.used.CostUSD)
	}
}

// check holds a turn or tool-call crossing rather than tripping on it; see meter.
func (m *meter) check(bound string, limit, used float64, toolCallID string) {
	if limit <= 0 || used <= limit || m.err != nil {
		return
	}
	if m.held != nil {
		m.fire(m.held)
		return
	}
	h := &heldTrip{bound: bound, limit: limit, used: used, toolCallID: toolCallID}
	h.timer = time.AfterFunc(heldGrace, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.held == h {
			m.fire(h)
		}
	})
	m.held = h
}

func (m *meter) fire(h *heldTrip) {
	m.held = nil
	h.timer.Stop()
	m.trip(h.bound, h.limit, h.used)
}

func (m *meter) trip(bound string, limit, used float64) {
	if m.err != nil {
		return
	}
	m.err = &LimitError{Bound: bound, Limit: limit, Used: used}
	m.stop()
}

// eventType reads the "type" of one JSONL event without decoding the whole line.
// omp writes type as the first key, which lets the multi-kilobyte
// message_update events that dominate the stream be skipped cheaply; any other
// shape falls back to a full decode.
func eventType(line []byte) string {
	line = bytes.TrimSpace(line)
	const prefix = `{"type":"`
	if bytes.HasPrefix(line, []byte(prefix)) {
		rest := line[len(prefix):]
		if i := bytes.IndexByte(rest, '"'); i >= 0 {
			return string(rest[:i])
		}
	}
	var ev struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return ""
	}
	return ev.Type
}

// usageTally accumulates one finalized usage per turn. omp repeats a turn's
// usage on both its message_end and the wrapping turn_end; a turn_end counts
// only when its turn produced no message_end usage, so the duplicate is not
// double-counted (#195). Parse and the live meter share it so the cost a run
// is stopped at and the cost the ledger records agree.
type usageTally struct {
	total     Usage
	have      bool
	sawMsgEnd bool
}

func (t *usageTally) messageEnd(raw any) {
	if u, ok := parseUsage(raw); ok {
		t.add(u)
		t.sawMsgEnd = true
	}
}

func (t *usageTally) turnEnd(raw any) {
	if u, ok := parseUsage(raw); ok && !t.sawMsgEnd {
		t.add(u)
	}
	// Turn boundary: the next turn's message_end usage counts fresh.
	t.sawMsgEnd = false
}

func (t *usageTally) add(u Usage) {
	t.total.InputTokens += u.InputTokens
	t.total.OutputTokens += u.OutputTokens
	t.total.CacheRead += u.CacheRead
	t.total.CacheCreate += u.CacheCreate
	t.total.CostUSD += u.CostUSD
	t.have = true
}

// childTally accounts for what omp's subagents spend. A `task` child runs its
// own loop: none of its messages reach the parent stream, so its usage arrives
// only on the parent's tool call, live as tool_execution_update
// partialResult.details.progress[].cost (each child's running total) and final
// as tool_execution_end result.details.usage. eval's agent bridge reports the
// same progress shape. While a call runs its latest progress counts; its end
// replaces that figure rather than adding to it, so a child is never counted
// twice.
//
// A child's tool calls and turns are not added to max_tool_calls or max_turns:
// those bound the parent's own loop and progress carries only a per-child
// toolCount snapshot. A child is bounded by max_run_cost_usd and the run's
// timeout.
type childTally struct {
	live    map[string]float64 // toolCallId -> latest progress cost
	ended   map[string]bool
	settled Usage
	have    bool
}

func (c *childTally) update(id string, details map[string]any) {
	cost, ok := progressCost(details)
	if !ok || id == "" || c.ended[id] {
		return
	}
	if c.live == nil {
		c.live = map[string]float64{}
	}
	c.live[id] = cost
	c.have = true
}

// end settles a call's child usage and reports whether it changed the tally.
// Only a subagent result (one carrying results or progress) is read, so a tool
// whose details merely contain a usage field is not mistaken for a child.
func (c *childTally) end(id string, details map[string]any) bool {
	if id == "" || c.ended[id] {
		return false
	}
	live, wasLive := c.live[id]
	_, results := details["results"]
	_, progress := details["progress"]
	if !wasLive && !results && !progress {
		return false
	}
	if c.ended == nil {
		c.ended = map[string]bool{}
	}
	c.ended[id] = true
	delete(c.live, id)
	if u, ok := parseUsage(details["usage"]); ok {
		c.settled.InputTokens += u.InputTokens
		c.settled.OutputTokens += u.OutputTokens
		c.settled.CacheRead += u.CacheRead
		c.settled.CacheCreate += u.CacheCreate
		c.settled.CostUSD += u.CostUSD
	} else {
		// A failed child can end with no usage; keep what its progress showed.
		if cost, ok := progressCost(details); ok {
			live = cost
		}
		c.settled.CostUSD += live
	}
	c.have = true
	return true
}

// cost is the children's spend so far: settled calls plus running ones.
func (c *childTally) cost() float64 {
	total := c.settled.CostUSD
	for _, v := range c.live {
		total += v
	}
	return total
}

// addTo folds the children's usage into a run's total.
func (c *childTally) addTo(u *Usage) {
	if !c.have {
		return
	}
	u.InputTokens += c.settled.InputTokens
	u.OutputTokens += c.settled.OutputTokens
	u.CacheRead += c.settled.CacheRead
	u.CacheCreate += c.settled.CacheCreate
	u.CostUSD += c.cost()
	u.Unknown = u.InputTokens == 0 && u.OutputTokens == 0
}

// progressCost sums the running cost of each child in a progress snapshot.
func progressCost(details map[string]any) (float64, bool) {
	items, ok := details["progress"].([]any)
	if !ok {
		return 0, false
	}
	var total float64
	for _, it := range items {
		if p, ok := it.(map[string]any); ok {
			total += floatNum(p, "cost")
		}
	}
	return total, true
}

// resultDetails decodes the details object of a tool result, or nil.
func resultDetails(raw json.RawMessage) map[string]any {
	if len(raw) == 0 || raw[0] != '{' {
		return nil
	}
	var r struct {
		Details map[string]any `json:"details"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return nil
	}
	return r.Details
}

// isSynthetic reports a tool result omp made up for a call it never ran: the
// placeholder pairing a tool call left behind by an errored, aborted or
// truncated message, or one skipped past the deadline.
func isSynthetic(details map[string]any) bool {
	s, _ := details["__synthetic"].(bool)
	return s
}
