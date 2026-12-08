package score

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/omp"
)

type fakeInvoker struct {
	text string
	err  error
	last omp.Request
}

func (f *fakeInvoker) Run(_ context.Context, req omp.Request) (omp.Result, error) {
	f.last = req
	if f.err != nil {
		return omp.Result{}, f.err
	}
	return omp.Result{Text: f.text}, nil
}

// TestRunPopulatesMetadata: the scorer must stamp rubric version, model, and run
// id onto the parsed report (§10 provenance).
func TestRunPopulatesMetadata(t *testing.T) {
	inv := &fakeInvoker{text: `{"score":4,"correctness":4,"usefulness":4,"strategy_alignment":3,"evidence":5,"scope_compliance":5,"memory_hygiene":4,"channel_formatting":4,"flags":["terse"]}`}
	in := Context{
		RunID:    "run_score_1",
		Skill:    "digest",
		Provider: "anthropic",
		Model:    "small",
		Status:   "completed",
		Rendered: channels.Delivery{Telegram: "tg body", Slack: "slack body"},
	}
	rep := Run(context.Background(), inv, t.TempDir(), "omp-pinned", "small", "", in)
	if rep.Error != "" {
		t.Fatalf("unexpected error: %s", rep.Error)
	}
	if rep.Score != 4 {
		t.Errorf("score = %d, want 4", rep.Score)
	}
	if rep.RubricVersion != RubricVersion {
		t.Errorf("rubric = %q, want %q", rep.RubricVersion, RubricVersion)
	}
	if rep.Model != "small" || rep.RunID != "run_score_1" {
		t.Errorf("metadata not stamped: %+v", rep)
	}
	if len(rep.Flags) != 1 || rep.Flags[0] != "terse" {
		t.Errorf("flags = %v", rep.Flags)
	}
	// The scorer must be given the canonical + both channel renders in its prompt.
	for _, want := range []string{"Score this Aeon Next skill run", "tg body", "slack body"} {
		if !strings.Contains(inv.last.Prompt, want) {
			t.Errorf("scorer prompt missing %q", want)
		}
	}
	if !inv.last.NoTools {
		t.Error("scorer should run with NoTools")
	}
	// Regression: the scorer must honor the configured omp binary, not shell out
	// to a bare "omp" that may resolve to a different (or missing) binary.
	if inv.last.Binary != "omp-pinned" {
		t.Errorf("scorer omp.Request.Binary = %q, want the configured binary", inv.last.Binary)
	}
}

// TestRunSurfacesInvokerError: a scorer-provider failure is recorded, not
// swallowed (§11 do-not-collapse-failure-types).
func TestRunSurfacesInvokerError(t *testing.T) {
	inv := &fakeInvoker{err: errors.New("rate limited")}
	rep := Run(context.Background(), inv, t.TempDir(), "omp", "small", "", Context{RunID: "r"})
	if rep.Error == "" || !strings.Contains(rep.Error, "rate limited") {
		t.Errorf("expected invoker error surfaced, got %q", rep.Error)
	}
}

// TestRunRejectsUnparseableScore: non-JSON scorer output becomes an error, not
// a silent zero score.
func TestRunRejectsUnparseableScore(t *testing.T) {
	inv := &fakeInvoker{text: "I think it was pretty good honestly"}
	rep := Run(context.Background(), inv, t.TempDir(), "omp", "small", "", Context{RunID: "r"})
	if rep.Error == "" {
		t.Error("expected parse error for prose scorer output")
	}
}

// TestParseReportStripsFences confirms a fenced/markdown-wrapped JSON body is
// still parsed (real models wrap despite the "JSON only" instruction).
func TestParseReportStripsFences(t *testing.T) {
	r, err := parseReport("```json\n{\"score\":3,\"usefulness\":2}\n```")
	if err != nil {
		t.Fatal(err)
	}
	if r.Score != 3 {
		t.Fatalf("score = %d", r.Score)
	}
}
