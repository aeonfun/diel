package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/langfuse"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/score"
)

// exportTimeout bounds the Langfuse export at the end of a run, so a slow or
// unreachable host delays the run's return by at most this much.
const exportTimeout = 20 * time.Second

// pendingPerRun is how many unsent runs (delegated children, mostly) one run
// sends after its own trace.
const pendingPerRun = 10

// runTrace collects what a run's Langfuse trace is built from while the run
// goes. Run sends it when it returns (exportRun). A nil trace collects nothing.
type runTrace struct {
	system   string
	prompt   string
	output   string
	variant  string   // the variant the next attempt produces
	secrets  []string // masked again in every text before export
	vars     string   // the operator var, credentials masked
	digest   string   // the skill's digest as the run read it
	attempts []langfuse.Attempt
	scorers  []langfuse.Scorer
}

// attempt records one omp invocation.
func (t *runTrace) attempt(n int, provider, model string, err error, start, end time.Time, raw []byte) {
	if t == nil {
		return
	}
	reason := ""
	if err != nil {
		reason = omp.Classify(err)
		var le *omp.LimitError
		if errors.As(err, &le) {
			reason = "limit"
		}
	}
	t.attempts = append(t.attempts, langfuse.Attempt{
		N: n, Variant: t.variant, Provider: provider, Model: model, Reason: reason,
		Start: start, End: end, Raw: raw,
	})
}

// score records one scorer call; variant is "" for a single result.
func (t *runTrace) score(variant, model string, rep score.Report) {
	if t == nil {
		return
	}
	s := langfuse.Scorer{
		Variant:    variant,
		Model:      model,
		Score:      rep.Score,
		Dimensions: langfuse.Dimensions(rep.Correctness, rep.Usefulness, rep.StrategyAlignment, rep.Evidence, rep.ScopeCompliance, rep.MemoryHygiene, rep.ChannelFormatting),
		Flags:      rep.Flags,
		Error:      rep.Error,
	}
	if rep.Call != nil {
		s.Prompt, s.Raw, s.Start, s.End = rep.Call.Prompt, rep.Call.Raw, rep.Call.Start, rep.Call.End
	}
	t.scorers = append(t.scorers, s)
}

// build assembles the export input, masking the run's injected credentials
// once more in every text it carries. The omp streams were masked as they were
// kept; this also covers a token omp rotated mid-run.
func (t *runTrace) build(cfg *config.File, rec *ledger.Record) langfuse.Run {
	r := langfuse.Run{Record: rec, Content: cfg.TelemetryContentFor(rec.Skill)}
	if t == nil {
		r.Outcome = langfuse.ReadOutcome(cfg.WorkspaceDir, rec, "")
		return r
	}
	mask := func(s string) string { return redactSecrets(t.secrets, s) }
	r.System, r.Prompt, r.Output = mask(t.system), mask(t.prompt), mask(t.output)
	r.Var, r.SkillDigest = mask(t.vars), t.digest
	r.Outcome = langfuse.ReadOutcome(cfg.WorkspaceDir, rec, r.Var)
	for _, a := range t.attempts {
		a.Raw = omp.RedactJSONL(t.secrets, a.Raw)
		r.Attempts = append(r.Attempts, a)
	}
	for _, s := range t.scorers {
		s.Prompt = mask(s.Prompt)
		s.Raw = omp.RedactJSONL(t.secrets, s.Raw)
		r.Scorers = append(r.Scorers, s)
	}
	// A nested run masked its own credentials; this run's are masked again,
	// since the nested run's tools could print what this run's shell held.
	for _, n := range langfuse.ReadNested(cfg.WorkspaceDir, rec.ID) {
		n.Run.Error = mask(n.Run.Error)
		for i := range n.Attempts {
			n.Attempts[i].Raw = omp.RedactJSONL(t.secrets, n.Attempts[i].Raw)
		}
		r.Nested = append(r.Nested, n)
	}
	return r
}

// exportRun sends the run's trace to Langfuse when export is configured, then
// any earlier run still unsent (a delegated child cannot send its own: it runs
// inside the parent's omp, which never holds the export key). Best effort: a
// failure is reported and recorded in the run dir, never returned.
func exportRun(cfg *config.File, rec *ledger.Record, t *runTrace) {
	c, ok := langfuse.FromConfig(cfg)
	if !ok || rec == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), exportTimeout)
	defer cancel()
	if err := c.ExportRun(ctx, cfg.WorkspaceDir, t.build(cfg, rec)); err != nil {
		fmt.Fprintf(os.Stderr, "langfuse: %s: %v\n", rec.ID, err)
	}
	if _, err := c.ExportPending(ctx, cfg, time.Now().UTC(), pendingPerRun, rec.ID); err != nil {
		fmt.Fprintf(os.Stderr, "langfuse: earlier runs: %v\n", err)
	}
}

// exportReaction attaches the operator's reaction to the run's trace. The
// trace id is derived from the run id, so this works wherever the run itself
// was exported from.
func exportReaction(cfg *config.File, rec *ledger.Record) {
	c, ok := langfuse.FromConfig(cfg)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), exportTimeout)
	defer cancel()
	if err := c.SendScores(ctx, langfuse.ReactionScores(rec)); err != nil {
		fmt.Fprintf(os.Stderr, "langfuse: %s reaction: %v\n", rec.ID, err)
	}
}

// variantOf turns a score file suffix ("-a") into its variant label ("a").
func variantOf(suffix string) string {
	return strings.TrimPrefix(suffix, "-")
}
