package omp

import (
	"encoding/json"
	"testing"
)

// TestNumHelpers pins intNum/floatNum across the value types omp's JSON stream
// can carry (float64 from a plain unmarshal, json.Number from a UseNumber
// decoder, a native int), the multi-key fallback used to read fields that omp
// names inconsistently, and the missing/unparseable cases that must yield 0
// rather than panic.
func TestNumHelpers(t *testing.T) {
	t.Parallel()
	if got := intNum(map[string]any{"a": 5.0}, "a"); got != 5 {
		t.Errorf("intNum float64 = %d, want 5", got)
	}
	if got := intNum(map[string]any{"a": 7}, "a"); got != 7 {
		t.Errorf("intNum int = %d, want 7", got)
	}
	if got := intNum(map[string]any{"a": json.Number("42")}, "a"); got != 42 {
		t.Errorf("intNum json.Number = %d, want 42", got)
	}
	// Multi-key fallback: first key absent, second present.
	if got := intNum(map[string]any{"output_tokens": 9.0}, "outputTokens", "output_tokens"); got != 9 {
		t.Errorf("intNum fallback key = %d, want 9", got)
	}
	if got := intNum(map[string]any{}, "missing"); got != 0 {
		t.Errorf("intNum missing = %d, want 0", got)
	}
	// A string value is not coerced: defensive 0, not a parse.
	if got := intNum(map[string]any{"a": "5"}, "a"); got != 0 {
		t.Errorf("intNum string = %d, want 0", got)
	}

	if got := floatNum(map[string]any{"c": 0.25}, "c"); got != 0.25 {
		t.Errorf("floatNum float64 = %v, want 0.25", got)
	}
	if got := floatNum(map[string]any{"c": 3}, "c"); got != 3 {
		t.Errorf("floatNum int = %v, want 3", got)
	}
	if got := floatNum(map[string]any{"c": json.Number("1.5")}, "c"); got != 1.5 {
		t.Errorf("floatNum json.Number = %v, want 1.5", got)
	}
	if got := floatNum(map[string]any{"total": 0.9}, "cost", "total"); got != 0.9 {
		t.Errorf("floatNum fallback key = %v, want 0.9", got)
	}
	if got := floatNum(map[string]any{}, "missing"); got != 0 {
		t.Errorf("floatNum missing = %v, want 0", got)
	}
}

func TestParseJSONL(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"session","version":3,"id":"abc"}
{"type":"agent_start"}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"HEARTBEAT_OK"}],"usage":{"input_tokens":10,"output_tokens":2,"cost":{"total":0.001}}}}
{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"HEARTBEAT_OK"}]}]}
`)
	res, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "HEARTBEAT_OK" {
		t.Fatalf("text %q", res.Text)
	}
	if res.SessionID != "abc" {
		t.Fatalf("session %s", res.SessionID)
	}
	if res.Usage.InputTokens != 10 || res.Usage.OutputTokens != 2 {
		t.Fatalf("usage %+v", res.Usage)
	}
	if res.Usage.CostUSD != 0.001 {
		t.Fatalf("cost %v", res.Usage.CostUSD)
	}
}

func TestParseEmpty(t *testing.T) {
	t.Parallel()
	if _, err := Parse(nil); err == nil {
		t.Fatal("expected error")
	}
}

// A real provider exhaustion (verified live on codex Spark and grok subs) shows
// up as a stopReason=error turn plus an auto_retry_end.finalError, then an empty
// agent_end and exit 0. Parse must surface that terminal signal so Classify can
// route it to a cascade reason instead of the opaque "no assistant text".
func TestParseSurfacesProviderExhaustion(t *testing.T) {
	t.Parallel()
	// codex: usage_limit_reached
	codex := []byte(`{"type":"session","id":"z"}
{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"Codex error event: The usage limit has been reached (code=usage_limit_reached)"}}
{"type":"auto_retry_end","success":false,"finalError":"Provider requested 1800000ms wait, exceeds retry.maxDelayMs (300000ms). Original error: Codex error event: The usage limit has been reached (code=usage_limit_reached)"}
{"type":"agent_end","messages":[{"role":"assistant","content":[]}]}
`)
	res, err := Parse(codex)
	if err == nil {
		t.Fatal("expected an error for an empty exhausted run")
	}
	if res.Text != "" {
		t.Fatalf("text should be empty, got %q", res.Text)
	}
	if Classify(err) != "subscription_exhausted" {
		t.Fatalf("codex exhaustion classified %q, want subscription_exhausted (err=%q)", Classify(err), err)
	}

	// grok: run out of credits, via a per-turn errorMessage with no auto_retry_end
	grok := []byte(`{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"403 You have run out of credits or need a Grok subscription."}}
{"type":"agent_end","messages":[{"role":"assistant","content":[]}]}
`)
	if _, err := Parse(grok); Classify(err) != "credits_exhausted" {
		t.Fatalf("grok exhaustion classified %q, want credits_exhausted (err=%v)", Classify(err), err)
	}
}

// A genuinely empty turn with no error event (the reasoning-model empty-text
// flake, finding 6) must still surface the opaque signal - not misread as a
// cascade reason - so it fails the run rather than falsely failing over.
func TestParseEmptyWithoutErrorStaysGeneric(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"}]}}
{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"}]}]}
`)
	_, err := Parse(raw)
	if err == nil {
		t.Fatal("expected error")
	}
	if got := err.Error(); got != "no assistant text in omp json stream" {
		t.Fatalf("err = %q, want the generic no-assistant-text signal", got)
	}
	if Classify(err) != "error" {
		t.Fatalf("empty-text flake classified %q, want error", Classify(err))
	}
}

// omp 18.1.21 reports usage per turn and repeats each turn's usage on both its
// message_end and its turn_end (verified against a live --mode json capture).
// Parse must accumulate one finalized usage per turn, not keep the last event's
// (which drops every turn but the final one and undercounts cost several-fold,
// #195).
func TestParseAccumulatesPerTurnUsage(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"session","id":"s1"}
{"type":"turn_start"}
{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"echo AAA111"}}
{"type":"tool_execution_end","toolCallId":"c1","toolName":"bash","result":"AAA111"}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"one"}],"usage":{"input_tokens":2834,"output_tokens":61,"cost":{"total":0.016}}}}
{"type":"message_end","message":{"role":"assistant","content":[]}}
{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"one"}],"usage":{"input_tokens":2834,"output_tokens":61,"cost":{"total":0.016}}},"toolResults":[]}
{"type":"turn_start"}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"DONE"}],"usage":{"input_tokens":440,"output_tokens":5,"cache_read_input_tokens":2560,"cost":{"total":0.00363}}}}
{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"DONE"}],"usage":{"input_tokens":440,"output_tokens":5,"cache_read_input_tokens":2560,"cost":{"total":0.00363}}}}
{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"DONE"}]}]}
`)
	res, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "DONE" {
		t.Fatalf("text %q", res.Text)
	}
	if res.Usage.InputTokens != 3274 { // 2834 + 440, not the last turn's 440
		t.Fatalf("input tokens = %d, want 3274 (per-turn accumulation)", res.Usage.InputTokens)
	}
	if res.Usage.OutputTokens != 66 { // 61 + 5
		t.Fatalf("output tokens = %d, want 66", res.Usage.OutputTokens)
	}
	if res.Usage.CacheRead != 2560 {
		t.Fatalf("cache read = %d, want 2560", res.Usage.CacheRead)
	}
	if got := res.Usage.CostUSD; got < 0.019629 || got > 0.019631 { // 0.016 + 0.00363
		t.Fatalf("cost = %v, want ~0.01963 (accumulated, not last-turn 0.00363)", got)
	}
	if res.Usage.Unknown {
		t.Fatal("usage should not be unknown when turns reported tokens")
	}
}

// omp's usage names cache writes cacheWrite (catalog/src/types.ts); reading
// only cacheCreate dropped them, so a cache-heavy run priced from tokens was
// undercounted.
func TestParseReadsCacheWrite(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"ok"}],"usage":{"input":10,"output":5,"cacheRead":300,"cacheWrite":1200,"totalTokens":1515,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0}}}}
`)
	res, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if res.Usage.CacheCreate != 1200 || res.Usage.CacheRead != 300 {
		t.Fatalf("usage = %+v, want cacheWrite 1200 as CacheCreate", res.Usage)
	}
}

// ActualModel is the provider/model of the last assistant message: omp can
// serve a run on another model than requested (a tier word, a fallback), and
// tool results or user messages name none.
func TestParseRecordsActualModel(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"message_end","message":{"role":"user","content":[{"type":"text","text":"go"}]}}
{"type":"message_end","message":{"role":"assistant","api":"anthropic-messages","provider":"anthropic","model":"claude-sonnet-5","stopReason":"error","errorMessage":"529 overloaded","content":[]}}
{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":1000,"errorMessage":"529 overloaded"}
{"type":"retry_fallback_applied","from":"anthropic/claude-sonnet-5","to":"openrouter/anthropic/claude-sonnet-5","role":"default"}
{"type":"message_end","message":{"role":"assistant","api":"openai-completions","provider":"openrouter","model":"anthropic/claude-sonnet-5","stopReason":"stop","content":[{"type":"text","text":"done"}]}}
{"type":"message_end","message":{"role":"toolResult","toolCallId":"x","toolName":"read","content":[]}}
{"type":"auto_retry_end","success":true,"attempt":1}
`)
	res, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if res.ActualModel != "openrouter/anthropic/claude-sonnet-5" {
		t.Fatalf("actual model = %q", res.ActualModel)
	}
}

// TestParseUsageReadsOMPCacheWrite: a usage object exactly as omp writes it on
// an assistant message (captured from a live claude-haiku-4-5 session), so the
// cost and cache-hit math run on real field names.
func TestParseUsageReadsOMPCacheWrite(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"DONE"}],"api":"anthropic-messages","provider":"anthropic","model":"claude-haiku-4-5","stopReason":"stop","timestamp":1789504853000,"completedAt":1789504857001,"ttft":1654.4187920000002,"usage":{"input":10,"output":447,"cacheRead":15404,"cacheWrite":10787,"totalTokens":26648,"cost":{"input":0.000009999999999999999,"output":0.002235,"cacheRead":0.0015404000000000001,"cacheWrite":0.021574,"total":0.0253594},"cttl":{"ephemeral1h":10787}}}}
`)
	res, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	u := res.Usage
	if u.InputTokens != 10 || u.OutputTokens != 447 || u.CacheRead != 15404 || u.CacheCreate != 10787 {
		t.Fatalf("usage = %+v, want cacheWrite read as CacheCreate", u)
	}
	if u.CostUSD < 0.0253593 || u.CostUSD > 0.0253595 {
		t.Fatalf("cost = %v, want omp's 0.0253594", u.CostUSD)
	}
	if pct, ok := u.CacheHitPct(); !ok || pct < 58.79 || pct > 58.80 { // 15404 / (10+15404+10787)
		t.Fatalf("cache hit = %v, want ~58.79%% with cache writes in the prompt", pct)
	}
	// An older stream that still says cacheCreate keeps working.
	old, _ := parseUsage(map[string]any{"input": 1.0, "cacheCreate": 42.0})
	if old.CacheCreate != 42 {
		t.Fatalf("cacheCreate fallback = %d", old.CacheCreate)
	}
}
