package chat

import (
	"context"
	"testing"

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

	var got string
	s := New(cfg, modelCapture{got: &got}, fakePub{})
	s.Send(context.Background(), "make a change", nil)

	if got != "standard" {
		t.Fatalf("StreamRequest.Model = %q, want \"standard\" sentinel when [models] is unset", got)
	}
}
