package runner

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/nested"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/usage"
)

// A skill can start a whole engine run from its own shell, `aeon run` in
// a throwaway sub-workspace (scanner-recall and injection-drill drive
// a scanner skill that way). That nested run keeps its ledger in the
// sub-workspace, which is deleted, and cannot export its trace, so the parent
// hands it a report file in the parent's run dir (internal/nested): the
// nested run's spend counts in the parent's usage, its cost caps and its
// trace.

// parentReport is the report file this run writes to when it finishes, or ""
// when it is not a nested run. A run in the parent's own workspace (a
// delegated child) is not one: its record is in that workspace's ledger
// already and is counted from there.
func parentReport(cfg *config.File) string {
	f := strings.TrimSpace(os.Getenv(nested.EnvFile))
	if f == "" || !filepath.IsAbs(f) || filepath.Base(f) != nested.FileName {
		return ""
	}
	if inside, err := resolvedPathWithin(cfg.WorkspaceDir, filepath.Dir(f)); err != nil || inside {
		return ""
	}
	return f
}

// nestedLimits bounds a nested run's cost by its parent's max_run_cost_usd:
// the parent's meter only sees the nested spend once the nested run exits, so
// a nested run may never be handed more than the parent's whole budget.
func nestedLimits(l omp.Limits, report string) omp.Limits {
	if report == "" {
		return l
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(os.Getenv(nested.EnvMaxCost)), 64)
	if err != nil || v <= 0 || math.IsInf(v, 0) || math.IsNaN(v) {
		return l
	}
	if l.MaxCostUSD <= 0 || v < l.MaxCostUSD {
		l.MaxCostUSD = v
	}
	return l
}

// nestedEnv is what a run puts in its skill's env so a nested run it starts
// reports back to it.
func nestedEnv(workspace, runID string, l omp.Limits) []string {
	file := filepath.Join(workspace, nested.Rel(runID))
	if abs, err := filepath.Abs(file); err == nil {
		file = abs
	}
	env := []string{nested.EnvFile + "=" + file}
	if l.MaxCostUSD > 0 {
		env = append(env, nested.EnvMaxCost+"="+strconv.FormatFloat(l.MaxCostUSD, 'f', -1, 64))
	}
	return env
}

// foldNested adds what the run's nested runs reported to its record: each one
// in NestedRuns (its error masked like the run's own), and its spend in Usage,
// so cost_usd, the daily cap and `aeon usage` count it.
func foldNested(workspace string, rec *ledger.Record, secretVals []string) {
	rows := nested.Read(workspace, rec.ID)
	if len(rows) == 0 {
		return
	}
	runs := nested.Runs(rows)
	parts := []usage.Usage{rec.Usage}
	for i := range runs {
		runs[i].Error = redactSecrets(secretVals, runs[i].Error)
		parts = append(parts, runs[i].Usage)
	}
	rec.NestedRuns = runs
	rec.Usage = usage.Sum(parts)
}

// reportToParent is a nested run's last step: it tells the run that started
// it what it spent and saves its redacted omp streams for that run's trace.
// Best effort; a failure is reported and never fails the run.
func reportToParent(cfg *config.File, rec *ledger.Record, t *runTrace, report string) {
	if report == "" || rec == nil {
		return
	}
	u := rec.Usage
	if rec.ScoreUsage != nil {
		u = usage.Sum([]usage.Usage{u, *rec.ScoreUsage})
	}
	end := rec.UpdatedAt
	if rec.CompletedAt != nil {
		end = *rec.CompletedAt
	}
	model := rec.ActualModel
	if model == "" {
		model = rec.RequestedModel
	}
	row := nested.Row{
		NestedRun: ledger.NestedRun{
			RunID: rec.ID, Skill: rec.Skill, Status: rec.Status, Error: rec.Error,
			Provider: rec.Provider, Model: model, Start: rec.CreatedAt, End: end,
			Usage: u, BilledUSD: rec.BilledCostUSD(),
		},
		Content: cfg.TelemetryContentFor(rec.Skill),
	}
	streams := map[string][]byte{}
	if t != nil {
		for i, a := range t.attempts {
			name := nested.StreamName(rec.ID, i+1)
			row.Attempts = append(row.Attempts, nested.Attempt{
				N: a.N, Variant: a.Variant, Provider: a.Provider, Model: a.Model, Reason: a.Reason,
				Start: a.Start, End: a.End, Stream: name,
			})
			streams[name] = omp.RedactJSONL(t.secrets, a.Raw)
		}
	}
	if err := nested.Report(report, row, streams); err != nil {
		fmt.Fprintf(os.Stderr, "nested run %s: report to parent: %v\n", rec.ID, err)
	}
}
