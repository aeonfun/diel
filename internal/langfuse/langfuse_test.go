package langfuse

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// A real omp v18.8.3 --mode json stream (message_update deltas dropped): one
// bash call, then the reply.
func fixture(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "omp-18.8.3-bash.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// The same task-tool stream omp's own parser is tested with: the sub-agents'
// spend reaches the parent only on the tool's end event.
const taskStream = `{"type":"turn_start"}
{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-5","stopReason":"toolUse","content":[{"type":"toolCall","id":"toolu_1","name":"task","arguments":{"tasks":[{"assignment":"hunt a"}]}}],"usage":{"input":1000,"output":200,"cacheRead":0,"cacheWrite":500,"cost":{"total":0.1}}}}
{"type":"tool_execution_start","toolCallId":"toolu_1","toolName":"task","args":{"tasks":[{"assignment":"hunt a"}]}}
{"type":"tool_execution_end","toolCallId":"toolu_1","toolName":"task","result":{"content":[{"type":"text","text":"1 agent finished"}],"details":{"usage":{"input":20000,"output":3000,"cacheRead":40000,"cacheWrite":1000,"cost":{"total":0.25}}}}}
{"type":"turn_start"}
{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-5","stopReason":"stop","content":[{"type":"text","text":"two findings"}],"usage":{"input":1500,"output":100,"cacheRead":1000,"cacheWrite":0,"cost":{"total":0.05}}}}
`

func testClient() *Client {
	return &Client{Host: "http://lf.test", PublicKey: "pk-lf-test", SecretKey: "sk-lf-test", Environment: "local", Release: "test", HTTP: http.DefaultClient}
}

func attrs(s Span) map[string]any {
	m := map[string]any{}
	for _, a := range s.Attrs {
		m[a.Key] = a.Value
	}
	return m
}

func byName(spans []Span, name string) (Span, bool) {
	for _, s := range spans {
		if s.Name == name {
			return s, true
		}
	}
	return Span{}, false
}

func TestParseStreamRealOMP(t *testing.T) {
	gens, calls := parseStream(fixture(t))
	if len(gens) != 2 || len(calls) != 1 {
		t.Fatalf("gens = %d, calls = %d, want 2 and 1", len(gens), len(calls))
	}
	g := gens[0]
	if g.Model != "claude-haiku-5-5" || g.Provider != "anthropic" || !g.HasUsage || g.Usage.CacheCreate != 5085 || g.Usage.CostUSD <= 0 {
		t.Fatalf("first generation = %+v", g)
	}
	if g.Start.IsZero() || !g.End.After(g.Start) || !g.CompletionStart.After(g.Start) || g.CompletionStart.After(g.End) {
		t.Fatalf("times start=%v ttft=%v end=%v", g.Start, g.CompletionStart, g.End)
	}
	if len(g.Input) != 1 || g.Input[0]["role"] != "user" || !strings.Contains(g.Input[0]["content"].(string), "echo hi") {
		t.Fatalf("first input = %+v, want the user prompt", g.Input)
	}
	if tc, _ := g.Output["tool_calls"].([]map[string]any); len(tc) != 1 || tc[0]["name"] != "bash" {
		t.Fatalf("first output = %+v, want the bash call", g.Output)
	}
	if in := gens[1].Input; len(in) != 1 || in[0]["role"] != "tool" || in[0]["name"] != "bash" {
		t.Fatalf("second input = %+v, want the bash result", in)
	}
	if gens[1].Output["content"] != "DONE" {
		t.Fatalf("reply = %+v", gens[1].Output)
	}
	c := calls[0]
	if c.Name != "bash" || !c.Ended || c.IsError || !strings.Contains(c.Result, "hi") {
		t.Fatalf("call = %+v", c)
	}
	// The executed args, not the model's call with omp's intent note.
	if args, _ := c.Args.(map[string]any); args["command"] != "echo hi" || args["i"] != nil {
		t.Fatalf("args = %+v", c.Args)
	}
	if !c.Start.Equal(g.End) || !c.End.After(c.Start) || c.End.After(gens[1].Start) {
		t.Fatalf("call start=%v end=%v, want from the call's turn end to its result", c.Start, c.End)
	}
}

func TestParseStreamTaskChildSpend(t *testing.T) {
	_, calls := parseStream([]byte(taskStream))
	if len(calls) != 1 || !calls[0].HasChild || calls[0].Child.InputTokens != 20000 || calls[0].Child.CostUSD != 0.25 {
		t.Fatalf("calls = %+v, want the sub-agents' spend on the task call", calls)
	}
}

func runRecord() *ledger.Record {
	created := time.Date(2026, 10, 8, 0, 4, 10, 0, time.UTC)
	done := created.Add(10 * time.Second)
	score := 4
	return &ledger.Record{
		ID: "run_20261008T000410Z_digest_abc123", Skill: "digest", Status: ledger.StatusCompleted,
		Executor: "local", TriggerKind: "schedule", Provider: "anthropic", ActualModel: "anthropic/claude-haiku-5-5",
		SkillSuccess: ledger.Bool(true), Score: &score, Attempts: 1,
		CreatedAt: created, CompletedAt: &done,
	}
}

func TestBuildRunFull(t *testing.T) {
	r := Run{
		Record: runRecord(), Content: ContentFull, System: "rules", Prompt: "run it", Output: "the digest",
		Attempts: []Attempt{{N: 1, Provider: "anthropic", Model: "anthropic/claude-haiku-5-5", Raw: fixture(t)}},
		Scorers:  []Scorer{{Model: "anthropic/claude-haiku-5-5", Score: 4, Dimensions: Dimensions(4, 4, 4, 4, 5, 5, 5)}},
	}
	spans := testClient().BuildRun(r)
	root, ok := byName(spans, "digest")
	if !ok || root.ParentID != "" {
		t.Fatalf("no root span: %+v", spans)
	}
	ra := attrs(root)
	if ra["langfuse.trace.name"] != "aeon:digest" || ra["langfuse.observation.type"] != "agent" || ra["langfuse.session.id"] != r.Record.ID {
		t.Fatalf("root attrs = %+v", ra)
	}
	if ra["langfuse.observation.output"] != "the digest" || !strings.Contains(ra["langfuse.observation.input"].(string), "rules") {
		t.Fatalf("root io = %v / %v", ra["langfuse.observation.input"], ra["langfuse.observation.output"])
	}
	if ra["langfuse.trace.metadata.run_id"] != r.Record.ID || ra["langfuse.trace.metadata.score"] != 4 {
		t.Fatalf("root metadata = %+v", ra)
	}
	// One attempt: its calls hang off the root.
	g1, ok := byName(spans, "model call")
	if !ok || g1.ParentID != root.SpanID {
		t.Fatalf("model call = %+v", g1)
	}
	ga := attrs(g1)
	if ga["langfuse.observation.type"] != "generation" || ga["langfuse.observation.model.name"] != "claude-haiku-5-5" || ga["langfuse.observation.metadata.turn"] != 1 {
		t.Fatalf("generation attrs = %+v", ga)
	}
	var usage map[string]int
	if err := json.Unmarshal([]byte(ga["langfuse.observation.usage_details"].(string)), &usage); err != nil || usage["cache_creation_input_tokens"] != 5085 {
		t.Fatalf("usage_details = %v (%v)", ga["langfuse.observation.usage_details"], err)
	}
	if _, ok := ga["langfuse.observation.cost_details"]; !ok {
		t.Fatal("generation has no cost_details")
	}
	if _, ok := ga["langfuse.observation.input"]; !ok {
		t.Fatal("full content: generation has no input")
	}
	tool, ok := byName(spans, "bash")
	if !ok || tool.ParentID != root.SpanID || attrs(tool)["langfuse.observation.type"] != "tool" || attrs(tool)["langfuse.observation.output"] == nil {
		t.Fatalf("tool span = %+v", tool)
	}
	ev, ok := byName(spans, "score")
	if !ok || attrs(ev)["langfuse.observation.type"] != "evaluator" {
		t.Fatalf("scorer span = %+v", ev)
	}
	for _, s := range spans {
		if s.TraceID != TraceID(r.Record.ID) {
			t.Fatalf("span %s on trace %s", s.Name, s.TraceID)
		}
		if attrs(s)["langfuse.trace.name"] != "aeon:digest" || attrs(s)["langfuse.environment"] != "local" {
			t.Fatalf("span %s misses the trace attributes", s.Name)
		}
		if s.End.Before(s.Start) {
			t.Fatalf("span %s ends before it starts", s.Name)
		}
	}
}

// metadata keeps every text out of the trace; output keeps only the result.
func TestBuildRunContentLevels(t *testing.T) {
	for _, level := range []string{ContentMetadata, ContentOutput} {
		r := Run{
			Record: runRecord(), Content: level, System: "rules", Prompt: "run it", Output: "the digest",
			Attempts: []Attempt{{N: 1, Raw: fixture(t)}},
			Scorers:  []Scorer{{Score: 4, Prompt: "grade it"}},
		}
		for _, s := range testClient().BuildRun(r) {
			a := attrs(s)
			_, in := a["langfuse.observation.input"]
			out, hasOut := a["langfuse.observation.output"]
			if in {
				t.Fatalf("%s: span %s carries input", level, s.Name)
			}
			if hasOut && !(level == ContentOutput && (s.ParentID == "" || s.Name == "score")) {
				t.Fatalf("%s: span %s carries output %v", level, s.Name, out)
			}
		}
	}
}

func TestBuildRunGroupsAttempts(t *testing.T) {
	rec := runRecord()
	rec.Attempts = 2
	r := Run{Record: rec, Attempts: []Attempt{
		{N: 1, Provider: "anthropic", Model: "m1", Reason: "rate_limited", Raw: []byte(taskStream)},
		{N: 2, Provider: "zai", Model: "m2", Raw: fixture(t)},
	}}
	spans := testClient().BuildRun(r)
	a1, ok := byName(spans, "attempt 1: anthropic/m1")
	if !ok || attrs(a1)["langfuse.observation.level"] != "WARNING" {
		t.Fatalf("attempt 1 = %+v", a1)
	}
	a2, _ := byName(spans, "attempt 2: zai/m2")
	if tool, _ := byName(spans, "task"); tool.ParentID != a1.SpanID {
		t.Fatal("task call is not under attempt 1")
	}
	if bash, _ := byName(spans, "bash"); bash.ParentID != a2.SpanID {
		t.Fatal("bash call is not under attempt 2")
	}
	sub, ok := byName(spans, "task sub-agents")
	if !ok || attrs(sub)["langfuse.observation.type"] != "generation" || !strings.Contains(attrs(sub)["langfuse.observation.cost_details"].(string), "0.25") {
		t.Fatalf("sub-agents span = %+v", sub)
	}
	ids := map[string]bool{}
	for _, s := range spans {
		if ids[s.SpanID] {
			t.Fatalf("duplicate span id %s (%s)", s.SpanID, s.Name)
		}
		ids[s.SpanID] = true
	}
}

func TestBuildRunLevels(t *testing.T) {
	skipped := runRecord()
	skipped.SkillSuccess, skipped.Attempts, skipped.Error = ledger.Bool(false), 0, "usage gate: 85% used"
	failed := runRecord()
	failed.SkillSuccess, failed.Error = ledger.Bool(false), "omp exit 1: boom"
	for _, tc := range []struct {
		rec   *ledger.Record
		raw   []byte
		level string
	}{{skipped, nil, "WARNING"}, {failed, fixture(t), "ERROR"}, {runRecord(), fixture(t), ""}} {
		r := Run{Record: tc.rec}
		if tc.raw != nil {
			r.Attempts = []Attempt{{N: 1, Raw: tc.raw}}
		}
		root := testClient().BuildRun(r)[0]
		if got, _ := attrs(root)["langfuse.observation.level"].(string); got != tc.level {
			t.Fatalf("%s: level %q, want %q", tc.rec.Error, got, tc.level)
		}
		if tc.level == "ERROR" && root.Error == "" {
			t.Fatal("failed run has no error status")
		}
	}
}

func TestRunScores(t *testing.T) {
	rec := runRecord()
	rec.ScoreFlags = []string{"thin"}
	rec.Reaction = &ledger.Reaction{Rank: "up", Operator: "operator"}
	r := Run{Record: rec, Attempts: []Attempt{{N: 1}}, Scorers: []Scorer{{Score: 4, Dimensions: Dimensions(4, 3, 4, 4, 5, 5, 5)}}}
	got := map[string]Score{}
	for _, s := range RunScores(r) {
		got[s.Name] = s
	}
	if got["quality"].Value != 4 || got["quality"].Comment != "thin" || got["quality.usefulness"].Value != 3 || got["run_ok"].Value != 1 {
		t.Fatalf("scores = %+v", got)
	}
	if op := got["operator"]; op.Value != "up" || op.DataType != "CATEGORICAL" || op.Comment != "by operator" {
		t.Fatalf("reaction = %+v", op)
	}
	// Sending a changed reaction updates the same score.
	rec.Reaction.Rank = "down"
	if again := ReactionScores(rec); again[0].ID != got["operator"].ID {
		t.Fatal("reaction score id changed")
	}
}

func TestClipKeepsUTF8(t *testing.T) {
	s := strings.Repeat("é", maxText)
	out := clip(s)
	if len(out) > maxText+64 || !strings.Contains(out, "[clipped") || !json.Valid([]byte(`"`+strings.Split(out, "\n")[0]+`"`)) {
		t.Fatalf("clip len %d", len(out))
	}
}

// recorder is a fake Langfuse: it keeps every OTLP span and score posted.
type recorder struct {
	mu     sync.Mutex
	spans  []map[string]any
	scores []Score
	posts  int
	fail   int // answer 503 to this many requests first
	auth   string
	header string
}

func (rc *recorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.auth = r.Header.Get("Authorization")
	if rc.fail > 0 {
		rc.fail--
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	body, _ := io.ReadAll(r.Body)
	switch r.URL.Path {
	case "/api/public/otel/v1/traces":
		rc.posts++
		rc.header = r.Header.Get("x-langfuse-ingestion-version")
		var req struct {
			ResourceSpans []struct {
				ScopeSpans []struct {
					Spans []map[string]any `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"resourceSpans"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for _, rs := range req.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				rc.spans = append(rc.spans, ss.Spans...)
			}
		}
	case "/api/public/scores":
		var s Score
		_ = json.Unmarshal(body, &s)
		rc.scores = append(rc.scores, s)
	case "/api/public/projects":
		_, _ = w.Write([]byte(`{"data":[{"id":"p1","name":"aeon"}]}`))
		return
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_, _ = w.Write([]byte(`{}`))
}

func TestClientSendsOTLPAndScores(t *testing.T) {
	rc := &recorder{fail: 1}
	srv := httptest.NewServer(rc)
	defer srv.Close()
	c := testClient()
	c.Host = srv.URL
	ws := t.TempDir()
	r := Run{Record: runRecord(), Attempts: []Attempt{{N: 1, Raw: fixture(t)}}}
	if err := c.ExportRun(context.Background(), ws, r); err != nil {
		t.Fatal(err)
	}
	if want := "Basic " + base64.StdEncoding.EncodeToString([]byte("pk-lf-test:sk-lf-test")); rc.auth != want || rc.header != "4" {
		t.Fatalf("auth %q header %q", rc.auth, rc.header)
	}
	if len(rc.spans) != len(c.BuildRun(r)) || rc.spans[0]["traceId"] != TraceID(r.Record.ID) {
		t.Fatalf("spans = %d", len(rc.spans))
	}
	if len(rc.scores) == 0 || rc.scores[0].Environment != "local" {
		t.Fatalf("scores = %+v", rc.scores)
	}
	m, ok := ReadMarker(ws, r.Record.ID)
	if !ok || m.SentAt.IsZero() || m.Error != "" {
		t.Fatalf("marker = %+v %v", m, ok)
	}
	if name, err := c.Check(context.Background()); err != nil || name != "aeon" {
		t.Fatalf("check = %q %v", name, err)
	}
}

func TestSendSpansBatches(t *testing.T) {
	rc := &recorder{}
	srv := httptest.NewServer(rc)
	defer srv.Close()
	c := testClient()
	c.Host = srv.URL
	big := strings.Repeat("x", maxText)
	var spans []Span
	for i := 0; i < 80; i++ {
		s := Span{TraceID: TraceID("r"), SpanID: spanID(TraceID("r"), strings.Repeat("s", i+1)), Name: "s", Start: time.Now(), End: time.Now()}
		s.setText("langfuse.observation.output", big)
		spans = append(spans, s)
	}
	if err := c.SendSpans(context.Background(), spans); err != nil {
		t.Fatal(err)
	}
	if rc.posts < 2 || len(rc.spans) != 80 {
		t.Fatalf("posts = %d spans = %d, want several requests carrying all 80", rc.posts, len(rc.spans))
	}
}

func TestExportFailureIsRecorded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	defer srv.Close()
	c := testClient()
	c.Host = srv.URL
	ws := t.TempDir()
	if err := c.ExportRun(context.Background(), ws, Run{Record: runRecord()}); err == nil {
		t.Fatal("want an error on 401")
	}
	if m, ok := ReadMarker(ws, runRecord().ID); !ok || !strings.Contains(m.Error, "401") || !m.SentAt.IsZero() {
		t.Fatalf("marker = %+v", m)
	}
}

func TestExportPendingSendsUnsentRuns(t *testing.T) {
	rc := &recorder{}
	srv := httptest.NewServer(rc)
	defer srv.Close()
	c := testClient()
	c.Host = srv.URL
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
	store := ledger.New(ws)
	now := time.Now().UTC()
	mk := func(id string, dir bool) *ledger.Record {
		rec := runRecord()
		rec.ID, rec.CreatedAt = id, now.Add(-time.Hour)
		if err := store.Save(rec); err != nil {
			t.Fatal(err)
		}
		if dir {
			if err := os.MkdirAll(filepath.Join(ws, ".aeon", id), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		return rec
	}
	child := mk("run_child", true)
	if err := os.WriteFile(filepath.Join(ws, ".aeon", child.ID, "omp.jsonl"), fixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	mk("run_elsewhere", false) // exported from another machine: no run dir here
	sent := mk("run_sent", true)
	writeMarker(ws, sent.ID, Marker{SentAt: now, At: now})
	mk("run_self", true)
	n, err := c.ExportPending(context.Background(), cfg, now, 10, "run_self")
	if err != nil || n != 1 {
		t.Fatalf("sent %d (%v), want just the child", n, err)
	}
	if rc.spans[0]["traceId"] != TraceID(child.ID) || len(rc.spans) < 3 {
		t.Fatalf("spans = %+v", rc.spans)
	}
	if _, ok := ReadMarker(ws, child.ID); !ok {
		t.Fatal("child has no marker after sending")
	}
}

func TestFromConfig(t *testing.T) {
	t.Setenv(EnvPublicKey, "pk-lf-x")
	t.Setenv(EnvSecretKey, "sk-lf-x")
	t.Setenv(EnvHost, "")
	cfg := &config.File{}
	if _, ok := FromConfig(cfg); ok {
		t.Fatal("a test binary exported without " + envInTests)
	}
	t.Setenv(envInTests, "1")
	c, ok := FromConfig(cfg)
	if !ok || c.Host != DefaultHost {
		t.Fatalf("client = %+v %v", c, ok)
	}
	t.Setenv(EnvHost, "https://eu.example/")
	if c, _ := FromConfig(cfg); c.Host != "https://eu.example" {
		t.Fatalf("host = %s", c.Host)
	}
	cfg.Telemetry.Langfuse.Host = "https://cfg.example"
	if c, _ := FromConfig(cfg); c.Host != "https://cfg.example" {
		t.Fatalf("config host = %s", c.Host)
	}
	off := false
	cfg.Telemetry.Langfuse.Enabled = &off
	if _, ok := FromConfig(cfg); ok || !strings.Contains(Status(cfg), "enabled = false") {
		t.Fatal("enabled = false still exports")
	}
	cfg.Telemetry.Langfuse.Enabled = nil
	t.Setenv(EnvSecretKey, "")
	if _, ok := FromConfig(cfg); ok || !strings.Contains(Status(cfg), EnvSecretKey) {
		t.Fatalf("status = %s", Status(cfg))
	}
	// The plain LANGFUSE_* names are not read.
	t.Setenv("LANGFUSE_SECRET_KEY", "sk-lf-other")
	if _, ok := FromConfig(cfg); ok {
		t.Fatal("read LANGFUSE_SECRET_KEY")
	}
}

func TestBuildChat(t *testing.T) {
	start := time.Now().UTC()
	spans := testClient().BuildChat(ChatTurn{ID: "c1", Session: "sess", Message: "set tz", Reply: "done", Start: start, End: start.Add(time.Second), Raw: fixture(t), Changed: []string{"aeon.toml"}})
	root := spans[0]
	if a := attrs(root); a["langfuse.trace.name"] != "aeon:chat" || a["langfuse.session.id"] != "sess" || a["langfuse.observation.output"] != "done" {
		t.Fatalf("chat root = %+v", a)
	}
	if _, ok := byName(spans, "bash"); !ok {
		t.Fatal("chat turn has no tool span")
	}
}

func TestSetJSONKeepsMarkup(t *testing.T) {
	var s Span
	s.setJSON("k", map[string]string{"content": "<file name=\"a\"> & </file>"})
	if got := s.Attrs[0].Value.(string); got != `{"content":"<file name=\"a\"> & </file>"}` {
		t.Fatalf("got %s", got)
	}
}

// A task call's sub-agents as omp v18.8.3 reports them on the end event: one
// results entry per agent, each with its model and spend.
const taskItemsStream = `{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-opus-5-5","stopReason":"toolUse","timestamp":1791417850000,"completedAt":1791417851000,"content":[{"type":"toolCall","id":"toolu_1","name":"task","arguments":{"tasks":[{"assignment":"hunt a"},{"assignment":"hunt b"}]}}],"usage":{"input":1000,"output":200,"cost":{"total":0.1}}}}
{"type":"tool_execution_start","toolCallId":"toolu_1","toolName":"task","args":{"tasks":[{"assignment":"hunt a"},{"assignment":"hunt b"}]}}
{"type":"tool_execution_end","toolCallId":"toolu_1","toolName":"task","result":{"content":[{"type":"text","text":"2 agents finished"}],"details":{"usage":{"input":30000,"output":5000,"cacheRead":0,"cacheWrite":0,"cost":{"total":1.5}},"results":[{"id":"HuntA","agent":"task","index":0,"resolvedModel":"anthropic/claude-sonnet-5-5:high","resolvedModelIdentity":"anthropic/claude-sonnet-5-5","resolvedThinkingLevel":"high","durationMs":4000,"exitCode":0,"requests":7,"assignment":"hunt a","output":"{\"candidates\":[]}","usage":{"input":10000,"output":2000,"cacheRead":500,"cacheWrite":100,"cost":{"total":0.5}}},{"id":"HuntB","agent":"task","index":1,"resolvedModel":"openai-codex/gpt-6-sol:xhigh","durationMs":9000,"exitCode":1,"stderr":"\nboom\nmore","requests":3,"assignment":"hunt b","output":"","usage":{"input":20000,"output":3000,"cost":{"total":1.0}}}]}}}
{"type":"message_end","message":{"role":"toolResult","toolCallId":"toolu_1","toolName":"task","content":[{"type":"text","text":"2 agents finished"}],"isError":false,"timestamp":1791417860000}}
`

func TestBuildRunSplitsSubAgents(t *testing.T) {
	r := Run{Record: runRecord(), Content: ContentFull, Attempts: []Attempt{{N: 1, Raw: []byte(taskItemsStream)}}}
	spans := testClient().BuildRun(r)
	tool, _ := byName(spans, "task")
	var subs []Span
	for _, s := range spans {
		if s.Name == "task sub-agent" {
			subs = append(subs, s)
		}
	}
	if len(subs) != 2 {
		t.Fatalf("sub-agent spans = %d, want one per agent", len(subs))
	}
	if _, ok := byName(spans, "task sub-agents"); ok {
		t.Fatal("summed sub-agents span sent beside the per-agent ones")
	}
	a, b := attrs(subs[0]), attrs(subs[1])
	if subs[0].ParentID != tool.SpanID || a["langfuse.observation.type"] != "generation" || a["langfuse.observation.model.name"] != "claude-sonnet-5-5" || a["langfuse.observation.metadata.provider"] != "anthropic" || a["langfuse.observation.metadata.item_id"] != "HuntA" {
		t.Fatalf("first sub-agent = %+v", a)
	}
	if !strings.Contains(a["langfuse.observation.cost_details"].(string), "0.5") || !strings.Contains(a["langfuse.observation.usage_details"].(string), `"cache_read_input_tokens":500`) || a["langfuse.observation.input"] != "hunt a" {
		t.Fatalf("first sub-agent usage/io = %+v", a)
	}
	if got := subs[0].End.Sub(subs[0].Start); got != 4*time.Second {
		t.Fatalf("first sub-agent lasts %v, want its own 4s", got)
	}
	// No identity: the model comes from resolvedModel without its thinking level.
	if b["langfuse.observation.model.name"] != "gpt-6-sol" || b["langfuse.observation.level"] != "ERROR" || b["langfuse.observation.status_message"] != "tool_failed: sub-agent exited 1: boom" || b["langfuse.observation.metadata.error_class"] != "tool_failed" {
		t.Fatalf("second sub-agent = %+v", b)
	}
	if !subs[1].End.Equal(tool.End) {
		t.Fatalf("second sub-agent ends %v, after its call's end %v", subs[1].End, tool.End)
	}
}

// A task call whose agents carry no spend of their own keeps the summed one.
func TestBuildRunSubAgentsWithoutItemUsage(t *testing.T) {
	raw := strings.Replace(taskItemsStream, `"usage":{"input":10000,"output":2000,"cacheRead":500,"cacheWrite":100,"cost":{"total":0.5}}`, `"tokens":0`, 1)
	spans := testClient().BuildRun(Run{Record: runRecord(), Attempts: []Attempt{{N: 1, Raw: []byte(raw)}}})
	sum, ok := byName(spans, "task sub-agents")
	if !ok || !strings.Contains(attrs(sum)["langfuse.observation.cost_details"].(string), "1.5") {
		t.Fatalf("summed span = %+v", sum)
	}
	if _, ok := byName(spans, "task sub-agent"); ok {
		t.Fatal("per-agent span sent with incomplete spend")
	}
}

func TestBuildRunHandles(t *testing.T) {
	rec := runRecord()
	rec.Skill = "vuln-scanner"
	r := Run{Record: rec, Var: "https://github.com/ExampleHub/Wallet", SkillDigest: "0123456789abcdef0123", Attempts: []Attempt{{N: 1, Raw: fixture(t)}}}
	spans := testClient().BuildRun(r)
	for _, s := range spans {
		a := attrs(s)
		if a["langfuse.user.id"] != "ExampleHub/Wallet" || a["langfuse.version"] != "0123456789ab" || a["langfuse.release"] != "test" {
			t.Fatalf("span %s handles = %v %v %v", s.Name, a["langfuse.user.id"], a["langfuse.version"], a["langfuse.release"])
		}
	}
	root := attrs(spans[0])
	if root["langfuse.trace.metadata.target"] != "ExampleHub/Wallet" || root["langfuse.trace.metadata.skill_sha"] != "0123456789ab" {
		t.Fatalf("root metadata = %+v", root)
	}
	if tags := root["langfuse.trace.tags"].([]string); !strings.Contains(strings.Join(tags, ","), "skill:vuln-scanner") {
		t.Fatalf("tags = %v", tags)
	}
	// No target: no user at all.
	for _, s := range testClient().BuildRun(Run{Record: runRecord(), Var: "weekly"}) {
		if _, ok := attrs(s)["langfuse.user.id"]; ok {
			t.Fatalf("span %s has a user without a target", s.Name)
		}
	}
}

func TestTargetOf(t *testing.T) {
	for in, want := range map[string]string{
		"apache/struts":                        "apache/struts",
		"https://github.com/apache/struts.git": "apache/struts",
		"https://gitlab.com/group/sub/project": "gitlab.com/group/sub/project",
		"apache/struts#src/a.java:12":          "apache/struts",
		"example-org/py-widget|widget/session/_session.py|_handle_inputs|path-file": "example-org/py-widget",
		"gitlab.com/group/project|src/a.go|f|xss":                                   "gitlab.com/group/project",
		"|a.py|f|xss": "",
		"base:0x4200000000000000000000000000000000000006 report=x": "onchain:base:0x4200000000000000000000000000000000000006",
		"0xABCDEF0000000000000000000000000000000001":               "onchain:eth:0xabcdef0000000000000000000000000000000001",
		"GHSA-fr26-jjhm-638c":                                      "",
		"local:/work/src":                                          "",
		"pr:https://github.com/apache/struts/pull/1":               "",
		"track":        "",
		"vuln-scanner": "",
		"":             "",
	} {
		if got := TargetOf(in); got != want {
			t.Errorf("TargetOf(%q) = %q, want %q", in, got, want)
		}
	}
}

func writeWS(t *testing.T, ws, rel, body string) {
	t.Helper()
	p := filepath.Join(ws, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func outcomeRecord(skill string) *ledger.Record {
	created := time.Date(2026, 10, 15, 17, 49, 35, 0, time.UTC)
	done := created.Add(40 * time.Minute)
	return &ledger.Record{ID: "run_20261015T174935Z_" + skill + "_d7c9a0", Skill: skill, Status: ledger.StatusCompleted, SkillSuccess: ledger.Bool(true), Attempts: 1, CreatedAt: created, CompletedAt: &done}
}

func scoreMap(scores []Score) map[string][]Score {
	m := map[string][]Score{}
	for _, s := range scores {
		m[s.Name] = append(m[s.Name], s)
	}
	return m
}

func TestOutcomeScannerRecall(t *testing.T) {
	ws := t.TempDir()
	writeWS(t, ws, "memory/scanner-recall.json", `[
 {"ghsa":"GHSA-old0-0000-0000","repo":"a/old","result":"hit","vuln_scanner_run_id":"run_20261014T100000Z_vuln-scanner_000000","confirmed_total":9,"measured_at":"2026-10-14T10:30:00Z"},
 {"ghsa":"GHSA-fr26-jjhm-638c","repo":"pyload/pyload","result":"miss","miss_kind":"other_bug","vuln_scanner_run_id":"run_20261015T175022Z_vuln-scanner_9874b5","confirmed_total":4,"measured_at":"2026-10-15T18:21:00Z"},
 {"ghsa":"GHSA-2222-2222-2222","repo":"b/b","result":"hit","confirmed_total":2,"measured_at":"2026-10-15T18:25"},
 {"ghsa":"GHSA-3333-3333-3333","repo":"c/c","result":"error","measured_at":"2026-10-15T18:26:00Z"}]`)
	rec := outcomeRecord("scanner-recall")
	r := Run{Record: rec, Var: "GHSA-fr26-jjhm-638c", Outcome: ReadOutcome(ws, rec, "GHSA-fr26-jjhm-638c")}
	if Target(r) != "pyload/pyload" {
		t.Fatalf("target = %q", Target(r))
	}
	got := scoreMap(RunScores(r))
	recall := got["recall_hit"]
	if len(recall) != 2 || recall[0].Value != 0 || recall[0].Comment != "GHSA-fr26-jjhm-638c pyload/pyload: miss (other_bug)" || recall[1].Value != 1 || recall[0].ID == recall[1].ID || recall[0].DataType != "BOOLEAN" {
		t.Fatalf("recall_hit = %+v", recall)
	}
	if f := got["findings_total"]; len(f) != 1 || f[0].Value != 6 || f[0].DataType != "NUMERIC" {
		t.Fatalf("findings_total = %+v", f)
	}
	if len(got["patch_staged"]) != 0 {
		t.Fatal("scanner-recall sent patch_staged")
	}
	// A skipped run sends no outcome.
	rec.Attempts = 0
	if got := scoreMap(RunScores(Run{Record: rec, Outcome: r.Outcome})); len(got["recall_hit"]) != 0 {
		t.Fatal("skipped run sent recall_hit")
	}
}

func TestOutcomeScans(t *testing.T) {
	ws := t.TempDir()
	writeWS(t, ws, "memory/vuln-scanned.json", `[
 {"repo":"ExampleHub/Wallet","run_id":"run_20261012T164018Z_vuln-scanner_000001","scanned_at":"2026-10-12T17:15:00Z","findings":1},
 {"repo":"x/y","run_id":"run_20261015T174935Z_sc-audit_d7c9a0","scanned_at":"2026-10-15T18:00:00Z","findings":3},
 {"repo":"onchain:base:0xabc","scanned_at":"2026-10-15T18:10:00Z","findings":2}]`)
	// sc-audit writes the scan ledger, so its rows also count by timestamp.
	vs := outcomeRecord("sc-audit")
	o := ReadOutcome(ws, vs, "")
	if o.Target != "x/y" || o.FindingsTotal == nil || *o.FindingsTotal != 5 {
		t.Fatalf("sc-audit outcome = %+v", o)
	}
	// Another skill counts only rows that name its run.
	other := outcomeRecord("digest")
	if o := ReadOutcome(ws, other, ""); o.FindingsTotal != nil || o.Target != "" {
		t.Fatalf("digest outcome = %+v", o)
	}
	clean := outcomeRecord("sc-audit")
	clean.ID = "run_20261016T174935Z_sc-audit_0a0b0c"
	clean.CreatedAt = clean.CreatedAt.Add(24 * time.Hour)
	done := clean.CreatedAt.Add(time.Hour)
	clean.CompletedAt = &done
	if o := ReadOutcome(ws, clean, ""); o.FindingsTotal != nil {
		t.Fatalf("sc-audit with no receipt = %+v", o)
	}
}

func TestOutcomePatchRewards(t *testing.T) {
	ws := t.TempDir()
	rec := outcomeRecord("patch-rewards")
	ledgerBody := func(rows string) {
		writeWS(t, ws, "memory/patch-rewards/ledger.json", `{"patches":[`+rows+`],"submissions":[]}`)
	}
	ledgerBody(`{"id":"old","repo":"apache/struts","state":"merged","created_at":"2026-10-14T17:08:23Z","updated_at":"2026-10-15T18:00:00Z"},
 {"id":"failed","repo":"acme/webframe","state":"dropped","created_at":"2026-10-15T18:05:00Z"}`)
	if o := ReadOutcome(ws, rec, ""); o.PatchStaged == nil || *o.PatchStaged {
		t.Fatalf("nothing staged: %+v", o)
	}
	ledgerBody(`{"id":"new","repo":"acme/webframe","state":"drafted","created_at":"2026-10-15T18:05:00Z"}`)
	o := ReadOutcome(ws, rec, "")
	if o.PatchStaged == nil || !*o.PatchStaged || o.Target != "acme/webframe" {
		t.Fatalf("staged: %+v", o)
	}
	if got := scoreMap(RunScores(Run{Record: rec, Outcome: o})); len(got["patch_staged"]) != 1 || got["patch_staged"][0].Value != 1 {
		t.Fatalf("scores = %+v", got)
	}
	// A bookkeeping run never hunts: no patch_staged at all.
	if o := ReadOutcome(ws, rec, "track"); o.PatchStaged != nil {
		t.Fatalf("track run: %+v", o)
	}
	// A resumed patch staged again.
	ledgerBody(`{"id":"back","repo":"a/b","state":"drafted","created_at":"2026-10-01T00:00:00Z","updated_at":"2026-10-15T18:30:00Z"}`)
	if o := ReadOutcome(ws, rec, "review:back"); o.PatchStaged == nil || !*o.PatchStaged {
		t.Fatalf("restaged: %+v", o)
	}
}

func TestLoadRunReadsInput(t *testing.T) {
	ws := t.TempDir()
	rec := outcomeRecord("vuln-scanner")
	writeWS(t, ws, ".aeon/"+rec.ID+"/input.json", `{"var":"apache/struts","var_set":true,"skill_digest":"feedfacecafebeef00"}`)
	r := LoadRun(&config.File{WorkspaceDir: ws}, rec)
	if r.Var != "apache/struts" || skillVersion(r.SkillDigest) != "feedfacecafe" || Target(r) != "apache/struts" {
		t.Fatalf("run = %+v", r)
	}
}

// Every trace carries repo:<owner/name> when the instance repo is known, so
// instances sharing one project split by repo; none without it.
func TestTracesTagRepo(t *testing.T) {
	c := testClient()
	c.Repo = "example-org/my-agent"
	run := attrs(c.BuildRun(Run{Record: runRecord()})[0])["langfuse.trace.tags"].([]string)
	want := []string{"executor:local", "outcome:ok", "provider:anthropic", "repo:example-org/my-agent", "skill:digest", "trigger:schedule"}
	if strings.Join(run, ",") != strings.Join(want, ",") {
		t.Fatalf("run tags = %v, want %v", run, want)
	}
	chat := attrs(c.BuildChat(ChatTurn{ID: "c1", Session: "s"})[0])["langfuse.trace.tags"].([]string)
	if strings.Join(chat, ",") != "chat,repo:example-org/my-agent" {
		t.Fatalf("chat tags = %v", chat)
	}
	for _, s := range testClient().BuildRun(Run{Record: runRecord()}) {
		if strings.Contains(strings.Join(attrs(s)["langfuse.trace.tags"].([]string), ","), "repo:") {
			t.Fatalf("span %s has a repo tag without a repo", s.Name)
		}
	}
}

// The repo is the job's own on Actions, else the github.com origin remote's,
// else unknown.
func TestInstanceRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	git := func(dir string, args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	gh := t.TempDir()
	git(gh, "init", "-q")
	git(gh, "remote", "add", "origin", "git@github.com:example-org/agent-home.git")
	other := t.TempDir()
	git(other, "init", "-q")
	git(other, "remote", "add", "origin", "/srv/mirror/repo")
	bare := t.TempDir()

	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("GITHUB_REPOSITORY", "example-org/audit-agent")
	for dir, want := range map[string]string{gh: "example-org/agent-home", other: "", bare: "", "": ""} {
		if got := instanceRepo(dir); got != want {
			t.Fatalf("local %q: repo = %q, want %q", dir, got, want)
		}
	}
	t.Setenv("GITHUB_ACTIONS", "true")
	if got := instanceRepo(gh); got != "example-org/audit-agent" {
		t.Fatalf("actions: repo = %q, want the job's", got)
	}
	t.Setenv("GITHUB_REPOSITORY", "")
	if got := instanceRepo(gh); got != "example-org/agent-home" {
		t.Fatalf("actions without GITHUB_REPOSITORY: repo = %q, want origin's", got)
	}
}
