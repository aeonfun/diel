package omp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrEmptyOutput and ErrNoAssistantText are the generic "the stream carried no
// usable assistant text" failures. They carry no provider cause, so callers that
// weigh a parsed error against a process error (runErrorMessage) prefer the
// underlying command error - a timeout/kill must not be masked by these.
var (
	ErrEmptyOutput     = errors.New("empty omp stdout")
	ErrNoAssistantText = errors.New("no assistant text in omp json stream")
)

func Parse(raw []byte) (Result, error) {
	var res Result
	res.Usage.Unknown = true
	if len(bytes.TrimSpace(raw)) == 0 {
		return res, ErrEmptyOutput
	}
	// provErr captures a terminal provider error (usage limit, credits, 429, ...)
	// that omp reports in the stream but then masks by aborting the turn with no
	// assistant text and exit 0. Without this, such a run surfaces only "no
	// assistant text" and omp.Classify labels it `error`, so a real provider
	// exhaustion never cascades. Surfacing the real signal lets Classify route it.
	//
	// Two sources feed it, kept apart so their priorities hold. termErr is a
	// terminal event (auto_retry_end.finalError, a top-level error event) and
	// always wins. msgErr is the latest aborted/errored message: the last one
	// wins, and auto_retry_start clears it, because omp 18 ends the failed
	// attempt with an errored message_end before it retries. Without the clear,
	// a run that recovered from an early 429 and later ran out of time would be
	// reported as that stale 429 (rate_limited, which can cascade and re-run the
	// skill after side effects) instead of the deadline it actually hit.
	//
	// retryErr keeps the error the open retry saga is retrying (the last
	// auto_retry_start.errorMessage) until the saga succeeds. It is context
	// only: when the saga ends as "Retry cancelled" (--max-time fired during the
	// backoff) the run timed out, but the 429 it was waiting out is what the
	// operator needs to see.
	var termErr, msgErr, retryErr string
	// retries and retryDelay describe the open retry saga: how many retries
	// it started and the last wait omp was asked to make (RetryBlip).
	var retries int
	var retryDelay float64
	// omp reports usage per turn. Replacing res.Usage on each event (keeping the
	// last) drops every turn but the final one, undercounting total tokens and
	// cost several-fold (#195); usageTally accumulates one usage per turn.
	var tally usageTally
	var child childTally
	var lastUpdate Usage
	var haveUpdate bool
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal(line, &ev); err != nil {
			continue
		}
		typ, _ := ev["type"].(string)
		switch typ {
		case "session":
			if id, ok := ev["id"].(string); ok {
				res.SessionID = id
			}
		case "message_end":
			if msg, ok := ev["message"].(map[string]any); ok {
				applyMessage(&res, msg, &msgErr)
				tally.messageEnd(msg["usage"])
				if model := messageModel(msg); model != "" {
					res.ActualModel = model
				}
			}
		case "turn_end":
			var usage any
			if msg, ok := ev["message"].(map[string]any); ok {
				applyMessage(&res, msg, &msgErr)
				usage = msg["usage"]
			}
			tally.turnEnd(usage)
		case "auto_retry_start":
			// The errored message that triggered this retry is no longer the
			// session's outcome: the retry decides it.
			msgErr = ""
			if em, _ := ev["errorMessage"].(string); strings.TrimSpace(em) != "" {
				retryErr = strings.TrimSpace(em)
			}
			retries++
			retryDelay, _ = ev["delayMs"].(float64)
		case "auto_retry_end":
			if ok, _ := ev["success"].(bool); ok {
				retryErr = ""
				retries, retryDelay = 0, 0
			}
			// The terminal, most complete signal: omp gave up retrying and appends
			// the original provider error. Prefer it over a per-turn errorMessage.
			if fe, _ := ev["finalError"].(string); strings.TrimSpace(fe) != "" {
				termErr = strings.TrimSpace(fe)
				// A give-up names its cause; a cancelled saga does not.
				if retryErr != "" && strings.HasPrefix(strings.ToLower(termErr), "retry cancelled") {
					termErr += " (while retrying: " + retryErr + ")"
					res.RetryBlip = shortSaga(retries, retryDelay)
				}
			}
		case "tool_execution_update":
			if pr, ok := ev["partialResult"].(map[string]any); ok {
				details, _ := pr["details"].(map[string]any)
				child.update(stringField(ev, "toolCallId"), details)
			}
		case "tool_execution_end":
			if r, ok := ev["result"].(map[string]any); ok {
				details, _ := r["details"].(map[string]any)
				child.end(stringField(ev, "toolCallId"), details)
			}
		case "error":
			if m := errorEventText(ev); m != "" {
				termErr = m
			}
		case "message_update":
			// Streaming partials: remembered as a fallback only, never accumulated,
			// so a build that reports usage solely via message_update still yields a
			// figure while a per-turn build is not inflated by mid-turn snapshots.
			if u, ok := parseUsage(ev["usage"]); ok {
				lastUpdate = u
				haveUpdate = true
			}
		case "agent_end":
			if msgs, ok := ev["messages"].([]any); ok {
				for i := len(msgs) - 1; i >= 0; i-- {
					msg, _ := msgs[i].(map[string]any)
					if roleOf(msg) == "assistant" {
						if text := messageText(msg); text != "" {
							res.Text = text
							break
						}
					}
				}
				// The session's own record of its final assistant message is
				// authoritative for how the run ended.
				for i := len(msgs) - 1; i >= 0; i-- {
					msg, _ := msgs[i].(map[string]any)
					if roleOf(msg) == "assistant" {
						if sr := stringField(msg, "stopReason"); sr != "" {
							res.FinalStop = sr
						}
						break
					}
				}
			}
		}
	}
	switch {
	case tally.have:
		total := tally.total
		total.Unknown = total.InputTokens == 0 && total.OutputTokens == 0
		res.Usage = total
	case haveUpdate:
		res.Usage = lastUpdate
	}
	child.addTo(&res.Usage)
	if res.Text == "" {
		// last-ditch: some builds emit a single JSON object
		var one map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(raw), &one); err == nil {
			if t, ok := one["result"].(string); ok {
				res.Text = t
			}
			if u, ok := parseUsage(one["usage"]); ok && !tally.have && !haveUpdate {
				res.Usage = u
			}
		}
	}
	provErr := termErr
	if provErr == "" {
		provErr = msgErr
		// --max-time fired while a retry saga was still open: omp ends the
		// retried turn with "Deadline exceeded" and never closes the saga. The
		// provider was still failing when time ran out (a 503 storm, a 429
		// whose backoff outlasted the run), so the error it was retrying is
		// kept beside the deadline, the same way a cancelled saga keeps it,
		// and Classify reads the run as that provider failure.
		if retryErr != "" && strings.Contains(strings.ToLower(msgErr), "deadline exceeded") {
			provErr += " (while retrying: " + retryErr + ")"
			res.RetryBlip = shortSaga(retries, retryDelay)
		}
	}
	res.StopReason = provErr
	if res.Text == "" {
		if provErr != "" {
			return res, fmt.Errorf("%s", provErr)
		}
		return res, ErrNoAssistantText
	}
	return res, nil
}

// shortSaga reports whether a retry saga that ran out of time was a blip:
// one retry with no long provider-requested wait. Two or more retries, or a
// wait of sustainedRetryDelay or more, is a sustained pattern.
func shortSaga(retries int, delayMs float64) bool {
	return retries < 2 && time.Duration(delayMs)*time.Millisecond < sustainedRetryDelay
}

// errorEventText pulls a human-readable message out of a standalone {"type":
// "error", ...} event, whichever shape a given omp build emits.
func errorEventText(ev map[string]any) string {
	if e, ok := ev["error"].(map[string]any); ok {
		if m, _ := e["message"].(string); strings.TrimSpace(m) != "" {
			return strings.TrimSpace(m)
		}
	}
	if m, _ := ev["message"].(string); strings.TrimSpace(m) != "" {
		return strings.TrimSpace(m)
	}
	if m, _ := ev["error"].(string); strings.TrimSpace(m) != "" {
		return strings.TrimSpace(m)
	}
	return ""
}

// applyMessage pulls the assistant text, the stop reason and any provider
// error out of a message_end/turn_end message. The last aborted/errored message
// wins. Usage
// accounting is handled by the caller, which must dedupe the same turn's usage
// reported on both events.
func applyMessage(res *Result, msg map[string]any, msgErr *string) {
	if text := messageText(msg); text != "" && roleOf(msg) == "assistant" {
		res.Text = text
	}
	if sr := stringField(msg, "stopReason"); sr != "" && roleOf(msg) == "assistant" {
		res.FinalStop = sr
	}
	if sr, _ := msg["stopReason"].(string); sr == "error" || sr == "aborted" {
		if em, _ := msg["errorMessage"].(string); strings.TrimSpace(em) != "" {
			*msgErr = strings.TrimSpace(em)
		}
	}
}

// messageModel is the provider/model an assistant message was actually served
// by, in the selector form a run is configured with (anthropic/claude-sonnet-5,
// openrouter/anthropic/claude-sonnet-5), or "" for any other message.
func messageModel(msg map[string]any) string {
	if roleOf(msg) != "assistant" {
		return ""
	}
	provider := strings.TrimSpace(stringField(msg, "provider"))
	model := strings.TrimSpace(stringField(msg, "model"))
	if provider == "" || model == "" {
		return ""
	}
	return provider + "/" + model
}

func stringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func roleOf(msg map[string]any) string {
	if msg == nil {
		return ""
	}
	r, _ := msg["role"].(string)
	return r
}

func messageText(msg map[string]any) string {
	if msg == nil {
		return ""
	}
	switch c := msg["content"].(type) {
	case string:
		return strings.TrimSpace(c)
	case []any:
		var b strings.Builder
		for _, part := range c {
			m, _ := part.(map[string]any)
			if m == nil {
				continue
			}
			typ, _ := m["type"].(string)
			if typ == "" || typ == "text" {
				if t, ok := m["text"].(string); ok {
					b.WriteString(t)
				}
			}
		}
		return strings.TrimSpace(b.String())
	}
	return ""
}

func parseUsage(v any) (Usage, bool) {
	m, ok := v.(map[string]any)
	if !ok || m == nil {
		return Usage{}, false
	}
	u := Usage{}
	u.InputTokens = intNum(m, "input_tokens", "input", "prompt_tokens")
	u.OutputTokens = intNum(m, "output_tokens", "output", "completion_tokens")
	u.CacheRead = intNum(m, "cache_read_input_tokens", "cacheRead", "cache_read")
	// omp names cache writes "cacheWrite"; "cacheCreate" is kept for older
	// streams. Reading only the old key left every cache write at 0, so the
	// estimate priced the most expensive input class as free.
	u.CacheCreate = intNum(m, "cacheWrite", "cache_creation_input_tokens", "cacheCreate", "cache_creation")
	if cost, ok := m["cost"].(map[string]any); ok {
		u.CostUSD = floatNum(cost, "total", "totalUSD")
	} else {
		u.CostUSD = floatNum(m, "cost_usd", "total_cost_usd")
	}
	u.Unknown = u.InputTokens == 0 && u.OutputTokens == 0
	return u, true
}

func intNum(m map[string]any, keys ...string) int {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch n := v.(type) {
			case float64:
				return int(n)
			case int:
				return n
			case json.Number:
				i, _ := n.Int64()
				return int(i)
			}
		}
	}
	return 0
}

func floatNum(m map[string]any, keys ...string) float64 {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch n := v.(type) {
			case float64:
				return n
			case int:
				return float64(n)
			case json.Number:
				f, _ := n.Float64()
				return f
			}
		}
	}
	return 0
}

// UsageOf reads one omp usage object (a message's usage, or a task tool's
// details.usage) the way Parse does.
func UsageOf(v any) (Usage, bool) {
	return parseUsage(v)
}
