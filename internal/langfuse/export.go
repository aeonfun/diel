package langfuse

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scope"
)

// Marker is .aeon/<run-id>/langfuse.json: when the run's trace was sent,
// or why sending it failed.
type Marker struct {
	SentAt time.Time `json:"sent_at,omitzero"`
	Spans  int       `json:"spans,omitempty"`
	Scores int       `json:"scores,omitempty"`
	Error  string    `json:"error,omitempty"`
	At     time.Time `json:"at"`
}

func markerRel(runID string) string {
	return filepath.Join(".aeon", runID, "langfuse.json")
}

// ReadMarker returns a run's export marker, and false when there is none.
func ReadMarker(workspace, runID string) (Marker, bool) {
	raw, _, err := scope.ReadFileNoFollow(workspace, markerRel(runID))
	if err != nil {
		return Marker{}, false
	}
	var m Marker
	if json.Unmarshal(raw, &m) != nil {
		return Marker{}, false
	}
	return m, true
}

// writeMarker records the outcome in the gitignored run dir. A skill can
// write there during its run, so the file is written without following a link.
func writeMarker(workspace, runID string, m Marker) {
	raw, err := json.Marshal(m)
	if err != nil {
		return
	}
	_, _ = scope.WriteFileNoFollow(workspace, markerRel(runID), append(raw, '\n'))
}

// MarkFetched gives a run dir fetched from another machine (`aeon fetch`)
// a marker when it brought none, so ExportPending does not send this machine
// a second copy of a run exported, or deliberately not, where it ran. `aeon
// langfuse send` still sends it.
func MarkFetched(workspace, runID string, now time.Time) {
	if _, ok := ReadMarker(workspace, runID); ok {
		return
	}
	writeMarker(workspace, runID, Marker{At: now.UTC()})
}

// ExportRun sends a run's trace and scores and records the outcome in the run
// dir.
func (c *Client) ExportRun(ctx context.Context, workspace string, r Run) error {
	spans := c.BuildRun(r)
	scores := RunScores(r)
	err := c.SendSpans(ctx, spans)
	if err == nil {
		err = c.SendScores(ctx, scores)
	}
	m := Marker{At: time.Now().UTC(), Spans: len(spans), Scores: len(scores)}
	if err != nil {
		m.Error = err.Error()
	} else {
		m.SentAt = m.At
	}
	writeMarker(workspace, r.Record.ID, m)
	return err
}

// LoadRun rebuilds a run's export input from what it left on disk, for a run
// whose trace was not sent when it finished (a delegated child, whose process
// has no export key, or a failed send). Only the last attempt's omp stream is
// kept (omp.jsonl), and the prompts are not stored, so such a trace is thinner
// than one sent live.
func LoadRun(cfg *config.File, rec *ledger.Record) Run {
	ws := cfg.WorkspaceDir
	r := Run{Record: rec, Content: cfg.TelemetryContentFor(rec.Skill)}
	if raw, err := os.ReadFile(filepath.Join(ws, "output", rec.Skill, rec.ID+".md")); err == nil {
		r.Output = string(raw)
	}
	// The stream of a long run is hundreds of MB: it is parsed as it is read,
	// once, rather than held whole and parsed again to build the spans.
	if f, err := os.Open(filepath.Join(ws, ".aeon", rec.ID, "omp.jsonl")); err == nil {
		st, serr := f.Stat()
		gens, calls := parseStreamFrom(f)
		f.Close()
		a := Attempt{N: max(rec.Attempts, 1), Provider: rec.Provider, Model: rec.ActualModel, parsed: &parsedStream{gens: gens, calls: calls}}
		if n := len(rec.AttemptLog); n > 0 {
			last := rec.AttemptLog[n-1]
			a.Provider, a.Model, a.Reason = last.Provider, last.Model, last.Reason
		}
		for _, g := range gens {
			if !g.Start.IsZero() && (a.Start.IsZero() || g.Start.Before(a.Start)) {
				a.Start = g.Start
			}
			if g.End.After(a.End) {
				a.End = g.End
			}
		}
		if serr == nil && st.Size() > 0 {
			r.Attempts = []Attempt{a}
		}
	}
	if raw, err := os.ReadFile(filepath.Join(ws, "output", rec.Skill, rec.ID+".score.json")); err == nil {
		if s, ok := scorerFromReport(raw); ok {
			r.Scorers = []Scorer{s}
		}
	}
	// The run's saved input (runner's runInput, input.json): a run dir
	// fetched from another machine has none.
	var in struct {
		Var         string `json:"var"`
		SkillDigest string `json:"skill_digest"`
	}
	if raw, _, err := scope.ReadFileNoFollow(ws, filepath.Join(".aeon", rec.ID, "input.json")); err == nil && json.Unmarshal(raw, &in) == nil {
		r.Var, r.SkillDigest = in.Var, in.SkillDigest
	}
	r.Outcome = ReadOutcome(ws, rec, r.Var)
	r.Nested = ReadNested(ws, rec.ID)
	return r
}

func scorerFromReport(raw []byte) (Scorer, bool) {
	var rep struct {
		Score             int      `json:"score"`
		Correctness       int      `json:"correctness"`
		Usefulness        int      `json:"usefulness"`
		StrategyAlignment int      `json:"strategy_alignment"`
		Evidence          int      `json:"evidence"`
		ScopeCompliance   int      `json:"scope_compliance"`
		MemoryHygiene     int      `json:"memory_hygiene"`
		ChannelFormatting int      `json:"channel_formatting"`
		Flags             []string `json:"flags"`
		Model             string   `json:"model"`
		Error             string   `json:"error"`
	}
	if json.Unmarshal(raw, &rep) != nil {
		return Scorer{}, false
	}
	return Scorer{
		Model:      rep.Model,
		Score:      rep.Score,
		Dimensions: Dimensions(rep.Correctness, rep.Usefulness, rep.StrategyAlignment, rep.Evidence, rep.ScopeCompliance, rep.MemoryHygiene, rep.ChannelFormatting),
		Flags:      rep.Flags,
		Error:      rep.Error,
	}, true
}

// Dimensions names the scorer's seven dimension grades.
func Dimensions(correctness, usefulness, strategy, evidence, scope, memory, formatting int) map[string]int {
	return map[string]int{
		"correctness":        correctness,
		"usefulness":         usefulness,
		"strategy_alignment": strategy,
		"evidence":           evidence,
		"scope_compliance":   scope,
		"memory_hygiene":     memory,
		"channel_formatting": formatting,
	}
}

// pendingWindow is how far back ExportPending looks for unsent runs.
const pendingWindow = 72 * time.Hour

// ExportPending sends, from disk, up to limit finished runs of the last 72
// hours that have a run dir here and no export marker: delegated children (a
// child runs as a process of the parent's omp, without the export key) and
// runs whose own send never happened. A run with a failed send keeps its
// marker and is not retried here; `aeon langfuse send` resends one. skip
// is a run id left alone (the caller's own run).
func (c *Client) ExportPending(ctx context.Context, cfg *config.File, now time.Time, limit int, skip string) (int, error) {
	recs, err := ledger.New(cfg.WorkspaceDir).List()
	if err != nil {
		return 0, err
	}
	sent := 0
	var errs []error
	for _, rec := range recs {
		if sent >= limit || ctx.Err() != nil {
			break
		}
		if rec == nil || rec.ID == skip || !finished(rec) || now.Sub(rec.CreatedAt) > pendingWindow {
			continue
		}
		if fi, err := os.Stat(filepath.Join(cfg.WorkspaceDir, ".aeon", rec.ID)); err != nil || !fi.IsDir() {
			continue
		}
		if _, ok := ReadMarker(cfg.WorkspaceDir, rec.ID); ok {
			continue
		}
		if err := c.ExportRun(ctx, cfg.WorkspaceDir, LoadRun(cfg, rec)); err != nil {
			errs = append(errs, err)
		}
		sent++
	}
	return sent, errors.Join(errs...)
}

func finished(rec *ledger.Record) bool {
	switch rec.Status {
	case ledger.StatusCompleted, ledger.StatusLost, ledger.StatusPartial:
		return true
	}
	return false
}
