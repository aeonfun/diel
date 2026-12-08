package chat

import (
	"context"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// modelCapture records the model the settings turn asks omp to run, so a test can
// assert the configured model actually reaches the request.
type modelCapture struct{ got *string }

func (c modelCapture) Stream(ctx context.Context, req omp.StreamRequest, emit func(omp.StreamEvent)) (omp.Result, error) {
	if c.got != nil {
		*c.got = req.Model
	}
	return omp.Result{Text: "ok"}, nil
}

// A settings turn must run on the configured model, not omp's harness default
// (issue #142): Send never set StreamRequest.Model, so omp fell back to a model no
// [models] tier pointed at and 402'd.
func TestSendUsesConfiguredModel(t *testing.T) {
	cfg := newWorkspace(t)
	cfg.Models.Standard = "openrouter/anthropic/claude-haiku-4.5"

	var got string
	s := New(cfg, modelCapture{got: &got}, fakePub{})
	s.Send(context.Background(), "make a change", nil)

	if got != "openrouter/anthropic/claude-haiku-4.5" {
		t.Fatalf("StreamRequest.Model = %q, want the configured standard model", got)
	}
}

// With no [models] configured, Send resolves to the "standard" sentinel, which the
// omp adapter treats as "let omp choose" - so nothing regresses on a bare config.
func TestSendFallsBackToStandardSentinel(t *testing.T) {
	cfg := newWorkspace(t)
	prev := resolveRunModel
	resolveRunModel = func(*config.File, string) (string, string, error) { return "auto", "", nil }
	t.Cleanup(func() { resolveRunModel = prev })

	var got string
	s := New(cfg, modelCapture{got: &got}, fakePub{})
	s.Send(context.Background(), "make a change", nil)

	if got != "standard" {
		t.Fatalf("StreamRequest.Model = %q, want \"standard\" sentinel when [models] is unset", got)
	}
}

// An unset standard tier on a named provider runs that provider's default, the
// one doctor and aeon resources show and a skill run uses, not omp's own pick
// for the bare word "standard" (openrouter ran openai/gpt-5.5).
func TestSendUsesProviderDefault(t *testing.T) {
	t.Setenv(omp.PathEnv, "/nonexistent/aeon-chat-model-test")
	cfg := newWorkspace(t)
	cfg.OMP.Provider = "openrouter"
	cfg.OMP.Binary = "/nonexistent/aeon-chat-model-test"

	var got string
	s := New(cfg, modelCapture{got: &got}, fakePub{})
	s.Send(context.Background(), "make a change", nil)

	if want := config.DefaultModel("openrouter", "standard"); got != want {
		t.Fatalf("StreamRequest.Model = %q, want the openrouter standard default %q", got, want)
	}
}
