package runner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/langfuse"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/score"
)

// fakeLangfuse records the span names and scores posted to it.
type fakeLangfuse struct {
	mu     sync.Mutex
	spans  map[string]map[string]any // span name -> attributes
	traces map[string]bool
	scores []langfuse.Score
}

func (f *fakeLangfuse) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	switch r.URL.Path {
	case "/api/public/otel/v1/traces":
		var req struct {
			ResourceSpans []struct {
				ScopeSpans []struct {
					Spans []struct {
						TraceID    string `json:"traceId"`
						Name       string `json:"name"`
						Attributes []struct {
							Key   string         `json:"key"`
							Value map[string]any `json:"value"`
						} `json:"attributes"`
					} `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"resourceSpans"`
		}
		_ = json.Unmarshal(body, &req)
		for _, rs := range req.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				for _, s := range ss.Spans {
					a := map[string]any{}
					for _, kv := range s.Attributes {
						for _, v := range kv.Value {
							a[kv.Key] = v
						}
					}
					f.spans[s.Name] = a
					f.traces[s.TraceID] = true
				}
			}
		}
	case "/api/public/scores":
		var s langfuse.Score
		_ = json.Unmarshal(body, &s)
		f.scores = append(f.scores, s)
	}
	_, _ = w.Write([]byte(`{}`))
}

func withFakeLangfuse(t *testing.T) *fakeLangfuse {
	t.Helper()
	f := &fakeLangfuse{spans: map[string]map[string]any{}, traces: map[string]bool{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	t.Setenv("AEON_LANGFUSE_IN_TESTS", "1")
	t.Setenv(langfuse.EnvPublicKey, "pk-lf-test")
	t.Setenv(langfuse.EnvSecretKey, "sk-lf-test")
	t.Setenv(langfuse.EnvHost, srv.URL)
	return f
}

// A finished run is exported once Run returns: the run as the root, its model
// and tool calls, the scorer, and the scores, with a sent marker in the run
// dir.
func TestRunExportsTraceToLangfuse(t *testing.T) {
	lf := withFakeLangfuse(t)
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"type":"turn_start"}
{"type":"message_end","message":{"role":"user","content":[{"type":"text","text":"Run this Aeon Next skill."}],"timestamp":1791417851373}}
{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-5-5","stopReason":"toolUse","timestamp":1791417851415,"completedAt":1791417852400,"ttft":700,"content":[{"type":"toolCall","id":"c1","name":"bash","arguments":{"command":"date"}}],"usage":{"input":10,"output":5,"cacheRead":0,"cacheWrite":100,"cost":{"total":0.001}}}}
{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"date"}}
{"type":"tool_execution_end","toolCallId":"c1","toolName":"bash","result":{"content":[{"type":"text","text":"Thu"}]},"isError":false}
{"type":"message_end","message":{"role":"toolResult","toolCallId":"c1","toolName":"bash","content":[{"type":"text","text":"Thu"}],"isError":false,"timestamp":1791417852469}}
{"type":"turn_start"}
{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-5-5","stopReason":"stop","timestamp":1791417852471,"completedAt":1791417853075,"content":[{"type":"text","text":"HEARTBEAT_OK"}],"usage":{"input":2,"output":5,"cacheRead":100,"cacheWrite":0,"cost":{"total":0.0001}}}}
`)
	snap := auth.UsageSnap{Known: true, Provider: "anthropic", Percent: 10}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoNotify: true}, Deps{
		OMP: &meterOMP{raw: raw}, Git: noopGit{}, Notify: skipNotify{}, Usage: &snap,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !lf.traces[langfuse.TraceID(rec.ID)] || len(lf.traces) != 1 {
		t.Fatalf("traces = %v, want the run's", lf.traces)
	}
	for _, name := range []string{"heartbeat", "model call", "bash", "score"} {
		if _, ok := lf.spans[name]; !ok {
			t.Fatalf("no %q span in %v", name, keys(lf.spans))
		}
	}
	if got := lf.spans["heartbeat"]["langfuse.observation.output"]; got != sentResult {
		t.Fatalf("root output = %v", got)
	}
	if got, _ := lf.spans["heartbeat"]["langfuse.observation.input"].(string); !strings.Contains(got, "Run this Aeon Next skill") {
		t.Fatalf("root input = %v, want the run's prompt", got)
	}
	names := map[string]bool{}
	for _, s := range lf.scores {
		names[s.Name] = true
	}
	if !names["quality"] || !names["quality.correctness"] || !names["run_ok"] {
		t.Fatalf("scores = %+v", lf.scores)
	}
	if m, ok := langfuse.ReadMarker(root, rec.ID); !ok || m.SentAt.IsZero() {
		t.Fatalf("marker = %+v %v", m, ok)
	}
}

// A run skipped before omp ran is exported too, as a warning.
func TestSkippedRunIsExported(t *testing.T) {
	lf := withFakeLangfuse(t)
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	snap := auth.UsageSnap{Known: true, Provider: "anthropic", Percent: 99}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoNotify: true}, Deps{
		OMP: &meterOMP{}, Git: noopGit{}, Notify: skipNotify{}, Usage: &snap,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rec.Error, "usage gate") {
		t.Fatalf("run was not skipped by the usage gate: %q", rec.Error)
	}
	a, ok := lf.spans["heartbeat"]
	if !ok || a["langfuse.observation.level"] != "WARNING" {
		t.Fatalf("skipped run root = %+v", a)
	}
	// The sent marker is in the run dir, so a later sync does not send the
	// skip twice.
	if m, ok := langfuse.ReadMarker(root, rec.ID); !ok || m.SentAt.IsZero() {
		t.Fatalf("skipped run marker = %+v %v", m, ok)
	}
}

// A run refused at preflight while export was off (no key at the time, or a
// delegated child, whose process never holds the key) is sent by a later
// sync, like any other unsent run of this machine.
func TestSyncSendsASkippedRun(t *testing.T) {
	lf := withFakeLangfuse(t)
	t.Setenv(langfuse.EnvSecretKey, "")
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	snap := auth.UsageSnap{Known: true, Provider: "anthropic", Percent: 99}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoNotify: true}, Deps{
		OMP: &meterOMP{}, Git: noopGit{}, Notify: skipNotify{}, Usage: &snap,
	})
	if err != nil || !strings.HasPrefix(rec.Error, "usage gate") {
		t.Fatalf("run was not skipped by the usage gate: %v %q", err, rec.Error)
	}
	if len(lf.spans) != 0 {
		t.Fatalf("sent %v without a secret key", keys(lf.spans))
	}
	t.Setenv(langfuse.EnvSecretKey, "sk-lf-test")
	c, ok := langfuse.FromConfig(cfg)
	if !ok {
		t.Fatal("export should be on with both keys")
	}
	n, err := c.ExportPending(context.Background(), cfg, time.Now().UTC(), 10, "")
	if err != nil || n != 1 || !lf.traces[langfuse.TraceID(rec.ID)] {
		t.Fatalf("sync sent %d (%v), traces %v; want the skipped run", n, err, lf.traces)
	}
	if a := lf.spans["heartbeat"]; a["langfuse.observation.level"] != "WARNING" {
		t.Fatalf("skipped run root = %+v", a)
	}
}

// Without the keys, nothing is sent and no marker is written.
func TestRunWithoutKeysExportsNothing(t *testing.T) {
	lf := withFakeLangfuse(t)
	t.Setenv(langfuse.EnvSecretKey, "")
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	snap := auth.UsageSnap{Known: true, Provider: "anthropic", Percent: 10}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoNotify: true, NoScore: true}, Deps{
		OMP: &meterOMP{}, Git: noopGit{}, Notify: skipNotify{}, Usage: &snap,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(lf.spans) != 0 {
		t.Fatalf("sent %v without a secret key", keys(lf.spans))
	}
	if _, ok := langfuse.ReadMarker(root, rec.ID); ok {
		t.Fatal("marker written without export")
	}
}

func TestReactSendsOperatorScore(t *testing.T) {
	lf := withFakeLangfuse(t)
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	rec := &ledger.Record{ID: "run_20261008T000000Z_heartbeat_aaaaaa", Skill: "heartbeat", Status: ledger.StatusCompleted, CreatedAt: time.Now().UTC()}
	if err := ledger.New(root).Save(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := React(cfg, rec.ID, "down", "", "operator", time.Now(), nil, true); err != nil {
		t.Fatal(err)
	}
	if len(lf.scores) != 1 || lf.scores[0].Name != "operator" || lf.scores[0].Value != "down" || lf.scores[0].TraceID != langfuse.TraceID(rec.ID) {
		t.Fatalf("scores = %+v", lf.scores)
	}
}

// Every text the trace carries is masked for the run's credentials again.
func TestRunTraceMasksSecrets(t *testing.T) {
	t.Parallel()
	const secret = "sk-ant-oat01-SECRETSECRETSECRET"
	tr := &runTrace{secrets: []string{secret}, system: "sys " + secret, prompt: "p", output: "out " + secret}
	tr.attempt(1, "anthropic", "m", nil, time.Now(), time.Now(), []byte(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"`+secret+`"}]}}`))
	tr.score("", "m", score.Report{Score: 3, Call: &score.Call{Prompt: "grade " + secret}})
	r := tr.build(&config.File{}, &ledger.Record{ID: "run_x", Skill: "s"})
	all := r.System + r.Output + string(r.Attempts[0].Raw) + r.Scorers[0].Prompt
	if strings.Contains(all, secret) {
		t.Fatalf("secret left in the trace input: %s", all)
	}
}

func keys(m map[string]map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
