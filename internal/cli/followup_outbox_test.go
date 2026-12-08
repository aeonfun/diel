package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/runner"
)

// A follow-up child that did not succeed is reported on the job: a failed
// child fails it (exit 1, like a failed run), a refused or skipped child keeps
// it green as the same skip of a top-level run does, with an ::error
// annotation on Actions (a run once ended green with no word of the
// refused sc-audit child).
func TestFollowUpFailed(t *testing.T) {
	no, yes := false, true
	parent := func(child *ledger.Record) *ledger.Record {
		return &ledger.Record{ID: "run_p_bounty-radar", Status: ledger.StatusCompleted, SkillSuccess: &yes,
			FollowUp: &ledger.FollowUp{Skill: "sc-audit", Child: child}}
	}
	refused := &ledger.Record{ID: "run_c_sc-audit", Skill: "sc-audit", Status: ledger.StatusCompleted, SkillSuccess: &no,
		Error: "provider refused: omp exit 1: Codex error event: flagged, 50% sure (code=cyber_policy)\nline two"}
	failed := &ledger.Record{ID: "run_c_sc-audit", Skill: "sc-audit", Status: ledger.StatusCompleted, SkillSuccess: &no, Error: "omp exit 1: boom"}
	ok := &ledger.Record{ID: "run_c_sc-audit", Skill: "sc-audit", Status: ledger.StatusCompleted, SkillSuccess: &yes}

	t.Setenv("GITHUB_ACTIONS", "true")
	var w bytes.Buffer
	if followUpFailed(&w, parent(refused)) {
		t.Fatal("a refused follow-up must not fail the job")
	}
	got := w.String()
	for _, want := range []string{"::error title=follow-up sc-audit did not complete::", "run_c_sc-audit of run_p_bounty-radar", "50%25 sure", "%0Aline two"} {
		if !strings.Contains(got, want) {
			t.Errorf("annotation %q lacks %q", got, want)
		}
	}
	if strings.Count(got, "\n") != 1 {
		t.Errorf("annotation must be one line: %q", got)
	}
	w.Reset()
	if !followUpFailed(&w, parent(failed)) {
		t.Fatal("a failed follow-up must fail the job")
	}
	for _, rec := range []*ledger.Record{parent(ok), parent(nil), {ID: "run_p"}, nil} {
		w.Reset()
		if followUpFailed(&w, rec) || w.Len() != 0 {
			t.Fatalf("nothing to report for %+v, got %q", rec, w.String())
		}
	}

	t.Setenv("GITHUB_ACTIONS", "")
	w.Reset()
	followUpFailed(&w, parent(refused))
	if strings.Contains(w.String(), "::error") || !strings.Contains(w.String(), "follow-up sc-audit run_c_sc-audit") {
		t.Fatalf("off Actions it is a plain line: %q", w.String())
	}
}

// aeon run retries the queued outbox before its run: a workflow_dispatch
// that names a skill runs no scheduler tick, so messages that failed in an
// earlier job were never retried. --no-git carries over;
// --no-notify sends nothing.
func TestRunRetriesOutboxFirst(t *testing.T) {
	ws, _, _ := laptopAndCloud(t)
	chdir(t, ws)
	var calls []bool
	var order []string
	origRetry, origRun := outboxRetry, runOne
	outboxRetry = func(_ context.Context, _ *config.File, _ runner.Deps, noGit bool) (int, error) {
		calls = append(calls, noGit)
		order = append(order, "retry")
		return 0, nil
	}
	runOne = func(context.Context, *config.File, runner.Options, runner.Deps) (*ledger.Record, error) {
		order = append(order, "run")
		return nil, nil
	}
	t.Cleanup(func() { outboxRetry, runOne = origRetry, origRun })

	if code := cmdRun([]string{"watcher", "--no-git"}); code != 0 {
		t.Fatalf("run --no-git exit %d", code)
	}
	if code := cmdRun([]string{"watcher", "--no-git", "--no-notify"}); code != 0 {
		t.Fatalf("run --no-notify exit %d", code)
	}
	if len(calls) != 1 || !calls[0] {
		t.Fatalf("retry calls (noGit) = %v, want one with noGit and none under --no-notify", calls)
	}
	if strings.Join(order, ",") != "retry,run,run" {
		t.Fatalf("order = %v, want the retry before the run", order)
	}
}

// run-event retries the queued outbox too, after its pull and before it
// dispatches.
func TestRunEventRetriesOutboxFirst(t *testing.T) {
	ws, _, _ := behindWorkspace(t)
	chdir(t, ws)
	t.Setenv("GITHUB_EVENT_NAME", "issues")
	t.Setenv("GITHUB_EVENT_PATH", "")
	t.Setenv("GITHUB_REPOSITORY", "")
	var order []string
	origRetry, origDispatch := outboxRetry, runEventDispatch
	outboxRetry = func(context.Context, *config.File, runner.Deps, bool) (int, error) {
		order = append(order, "retry")
		return 0, nil
	}
	runEventDispatch = func(*config.File, []string, string, string, string, *ledger.RunEvent, runner.Options, runner.Deps) int {
		order = append(order, "dispatch")
		return 0
	}
	t.Cleanup(func() { outboxRetry, runEventDispatch = origRetry, origDispatch })
	if code := cmdRunEvent([]string{"--no-git"}); code != 0 {
		t.Fatalf("run-event exit %d", code)
	}
	if strings.Join(order, ",") != "retry,dispatch" {
		t.Fatalf("order = %v, want the retry before the dispatch", order)
	}
}
