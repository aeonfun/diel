package langfuse

import (
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// A nested engine run (internal/nested) is an agent span under the tool call
// that ran it, with its own model calls below it, so the trace's cost covers
// it and splits by model. One whose stream was not saved still carries its
// spend as one generation.
func TestBuildRunNestsEngineRunsUnderTheirToolCall(t *testing.T) {
	base := Run{
		Record: runRecord(), Content: ContentFull,
		Attempts: []Attempt{{N: 1, Provider: "anthropic", Model: "anthropic/claude-haiku-5-5", Raw: fixture(t)}},
	}
	bash, ok := byName(testClient().BuildRun(base), "bash")
	if !ok || !bash.End.After(bash.Start) {
		t.Fatalf("fixture has no timed bash call: %+v", bash)
	}
	inside := bash.Start.Add(bash.End.Sub(bash.Start) / 4)
	r := base
	r.Nested = []Nested{
		{
			Run: ledger.NestedRun{RunID: "run_n1", Skill: "vuln-scanner", Status: ledger.StatusCompleted, Provider: "anthropic",
				Start: inside, End: inside.Add(time.Millisecond), Usage: ledger.Usage{InputTokens: 1, OutputTokens: 1, CostUSD: 2.86}},
			Content:  ContentMetadata,
			Attempts: []Attempt{{N: 1, Provider: "anthropic", Model: "anthropic/claude-haiku-5-5", Start: inside, End: inside.Add(time.Millisecond), Raw: fixture(t)}},
		},
		{
			// Long after the parent's calls, a policy skip, no stream saved.
			Run: ledger.NestedRun{RunID: "run_n2", Skill: "vuln-scanner", Error: "provider refused: Refusal (cyber)", Model: "anthropic/claude-opus-5-5",
				Start: bash.End.Add(time.Hour), End: bash.End.Add(2 * time.Hour), Usage: ledger.Usage{OutputTokens: 10, CostUSD: 0.4}},
		},
	}
	spans := testClient().BuildRun(r)
	bash, _ = byName(spans, "bash")
	root, _ := byName(spans, "digest")
	var agents []Span
	for _, s := range spans {
		if s.Name == "nested run: vuln-scanner" {
			agents = append(agents, s)
		}
	}
	if len(agents) != 2 {
		t.Fatalf("nested agent spans = %d, want 2", len(agents))
	}
	first, second := agents[0], agents[1]
	if first.ParentID != bash.SpanID || attrs(first)["langfuse.observation.type"] != "agent" || attrs(first)["langfuse.observation.metadata.run_id"] != "run_n1" {
		t.Fatalf("first nested run = %+v, want an agent span under the bash call", first)
	}
	if second.ParentID != root.SpanID {
		t.Fatal("a nested run no tool call covers must hang off the root")
	}
	if attrs(second)["langfuse.observation.level"] != "WARNING" {
		t.Fatalf("a policy-skipped nested run's level = %v, want WARNING", attrs(second)["langfuse.observation.level"])
	}
	var gens, under int
	for _, s := range spans {
		if s.ParentID == first.SpanID {
			under++
			if attrs(s)["langfuse.observation.type"] == "generation" {
				gens++
				if _, ok := attrs(s)["langfuse.observation.input"]; ok {
					t.Fatal("the nested skill asked for metadata only, yet its model input was sent")
				}
			}
		}
	}
	if gens == 0 || under < 2 {
		t.Fatalf("the nested run's own calls are missing: %d spans, %d generations", under, gens)
	}
	usage, ok := byName(spans, "nested run usage")
	if !ok || usage.ParentID != second.SpanID || attrs(usage)["langfuse.observation.model.name"] != "claude-opus-5-5" {
		t.Fatalf("usage generation = %+v", usage)
	}
	if _, ok := attrs(usage)["langfuse.observation.cost_details"]; !ok {
		t.Fatal("the usage generation carries no cost")
	}
}
