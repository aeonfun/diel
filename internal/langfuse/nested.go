package langfuse

import (
	"strconv"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/nested"
)

// ReadNested loads the engine runs run runID's skill started from its shell,
// with their saved omp streams (internal/nested).
func ReadNested(workspace, runID string) []Nested {
	rows := nested.Read(workspace, runID)
	out := make([]Nested, 0, len(rows))
	for _, r := range rows {
		n := Nested{Run: r.NestedRun, Content: r.Content}
		for _, a := range r.Attempts {
			n.Attempts = append(n.Attempts, Attempt{
				N: a.N, Variant: a.Variant, Provider: a.Provider, Model: a.Model, Reason: a.Reason,
				Start: a.Start, End: a.End, Raw: nested.Stream(workspace, runID, a.Stream),
			})
		}
		out = append(out, n)
	}
	return out
}

// nestedSlack allows for clock rounding between a nested run's own times and
// the tool call that ran it: the nested run starts after its process did and
// ends before it exited, so the call covers it.
const nestedSlack = 2 * time.Second

type hostSpan struct {
	id         string
	start, end time.Time
}

func toolSpans(spans []Span) []hostSpan {
	var out []hostSpan
	for _, s := range spans {
		for _, a := range s.Attrs {
			if a.Key == "langfuse.observation.type" && a.Value == "tool" {
				out = append(out, hostSpan{s.SpanID, s.Start, s.End})
				break
			}
		}
	}
	return out
}

// hostFor is the span id a nested run hangs under: the shortest tool call
// whose time covers it, else the root.
func hostFor(hosts []hostSpan, n ledger.NestedRun, root string) string {
	best, span := root, time.Duration(-1)
	for _, h := range hosts {
		if h.start.After(n.Start.Add(nestedSlack)) || h.end.Before(n.End.Add(-nestedSlack)) {
			continue
		}
		if d := h.end.Sub(h.start); span < 0 || d < span {
			best, span = h.id, d
		}
	}
	return best
}

// stricter is the content level that sends less of a and b.
func stricter(a, b string) string {
	rank := map[string]int{ContentMetadata: 0, ContentOutput: 1, ContentFull: 2}
	if rank[content(b)] < rank[content(a)] {
		return content(b)
	}
	return content(a)
}

// nestedSpans renders one nested run under parentID: an agent span for the
// run, then its calls the same way the run's own are rendered. A nested run
// whose streams were not saved still gets its spend as one generation, so the
// trace's cost covers it.
func (t trace) nestedSpans(path, parentID string, n Nested) []Span {
	run := n.Run
	nt := t
	nt.content = stricter(t.content, n.Content)
	start, end := run.Start, run.End
	for _, a := range n.Attempts {
		if start.IsZero() || (!a.Start.IsZero() && a.Start.Before(start)) {
			start = a.Start
		}
		if a.End.After(end) {
			end = a.End
		}
	}
	s := nt.span(path, "", "nested run: "+run.Skill, "agent", start, end)
	s.ParentID = parentID
	s.set("langfuse.observation.metadata.run_id", run.RunID)
	s.set("langfuse.observation.metadata.skill", run.Skill)
	s.set("langfuse.observation.metadata.cost_usd", run.Usage.CostUSD)
	for _, kv := range [][2]string{{"status", run.Status}, {"provider", run.Provider}, {"model", run.Model}} {
		if kv[1] != "" {
			s.set("langfuse.observation.metadata."+kv[0], kv[1])
		}
	}
	if run.Error != "" {
		if nt.withOutput() {
			s.setText("langfuse.observation.output", run.Error)
		}
		level := "ERROR"
		if ledger.IsPolicySkip(run.Error) {
			level = "WARNING"
		}
		s.problem(level, classify(run.Error), run.Error)
	}
	spans := []Span{s}
	streamed := false
	grouped := len(n.Attempts) > 1
	for j, a := range n.Attempts {
		if a.Start.IsZero() {
			a.Start = start
		}
		if a.End.IsZero() || a.End.Before(a.Start) {
			a.End = a.Start
		}
		apath := path + "/a" + strconv.Itoa(j+1)
		parent := path
		if grouped {
			spans = append(spans, nt.attemptSpan(apath, path, a))
			parent = apath
		}
		if len(a.Raw) > 0 {
			streamed = true
		}
		spans = append(spans, nt.streamSpans(apath, parent, a.Raw, a.Start, a.End, a.Provider)...)
	}
	u := run.Usage
	if !streamed && (u.CostUSD > 0 || u.Prompt()+u.OutputTokens > 0) {
		g := nt.span(path+"/usage", path, "nested run usage", "generation", start, end)
		if m := run.Model; m != "" {
			g.set("langfuse.observation.model.name", m[strings.LastIndex(m, "/")+1:])
		}
		if run.Provider != "" {
			g.set("langfuse.observation.metadata.provider", run.Provider)
		}
		setUsage(&g, u)
		spans = append(spans, g)
	}
	return spans
}
