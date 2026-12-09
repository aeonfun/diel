package langfuse

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// Content levels: how much text a trace carries.
const (
	ContentFull     = "full"     // prompts, model replies, tool input and output, the result
	ContentOutput   = "output"   // the run's result only
	ContentMetadata = "metadata" // no text: models, tokens, cost, timings, tool names, status
)

// Run is everything one skill run's trace is built from.
type Run struct {
	Record  *ledger.Record
	Content string
	// System and Prompt are what the run sent omp: the appended system prompt
	// and the user prompt (the skill's SKILL.md reaches omp as a file and shows
	// up in the first model call's input).
	System string
	Prompt string
	// Output is the run's canonical result, as published.
	Output   string
	Attempts []Attempt
	Scorers  []Scorer
	// Var is the operator var the run was started with, credentials masked.
	Var string
	// SkillDigest fingerprints the skill's manifest and entrypoint as the run
	// read them (sha256 hex), "" when unknown.
	SkillDigest string
	// Outcome is what the run produced, read from its skill's ledgers.
	Outcome Outcome
	// Nested are the engine runs the skill started from its own shell
	// (internal/nested), traced under the tool call that ran each one.
	Nested []Nested
}

// Nested is one engine run a skill started from its shell, as it reported
// itself to the run (internal/nested).
type Nested struct {
	Run ledger.NestedRun
	// Content is the nested skill's own content level; the stricter of it and
	// the run's applies.
	Content  string
	Attempts []Attempt
}

// Attempt is one omp invocation of the run: a cascade attempt of one variant.
type Attempt struct {
	N        int
	Variant  string // choose-best / autoresearch label, "" for a single run
	Provider string
	Model    string
	Reason   string // why the attempt failed, as the cascade classified it; "" when it succeeded
	Start    time.Time
	End      time.Time
	Raw      []byte // the redacted omp stream
	// parsed is the stream already parsed, in place of Raw (LoadRun).
	parsed *parsedStream
}

type parsedStream struct {
	gens  []gen
	calls []*call
}

// Scorer is one scorer call grading the run (one per choose-best variant).
type Scorer struct {
	Variant    string
	Model      string
	Start, End time.Time
	Prompt     string
	Raw        []byte
	Score      int
	Dimensions map[string]int
	Flags      []string
	Error      string
}

// trace carries the trace-level attributes every span of one trace repeats:
// Langfuse v4 reads them per observation.
type trace struct {
	id      string
	name    string
	session string
	tags    []string
	user    string
	env     string
	release string
	version string
	content string
}

func (t trace) span(path, parent, name, kind string, start, end time.Time) Span {
	if end.Before(start) {
		end = start
	}
	s := Span{TraceID: t.id, SpanID: spanID(t.id, path), Name: name, Start: start, End: end}
	if parent != "" {
		s.ParentID = spanID(t.id, parent)
	}
	s.set("langfuse.trace.name", t.name)
	if t.session != "" {
		s.set("langfuse.session.id", t.session)
	}
	if len(t.tags) > 0 {
		s.set("langfuse.trace.tags", t.tags)
	}
	if t.user != "" {
		s.set("langfuse.user.id", t.user)
	}
	s.set("langfuse.environment", t.env)
	s.set("langfuse.release", t.release)
	if t.version != "" {
		s.set("langfuse.version", t.version)
	}
	s.set("langfuse.observation.type", kind)
	return s
}

func (t trace) full() bool { return t.content == ContentFull }

func (t trace) withOutput() bool { return t.content == ContentFull || t.content == ContentOutput }

// SessionID groups a run with the runs it delegated: a child's session is its
// parent's run id, a parent's its own.
func SessionID(rec *ledger.Record) string {
	if rec.ParentRunID != "" {
		return rec.ParentRunID
	}
	return rec.ID
}

// Target is what the run worked on, for the trace's user: the repository or
// on-chain address its operator var names, else the one its ledgers show it
// audited. "" for a run with no such target.
func Target(r Run) string {
	if t := TargetOf(r.Var); t != "" {
		return t
	}
	return r.Outcome.Target
}

// skillVersion is the trace version: the first 12 hex of the skill digest, so
// cost and scores compare before and after a skill edit.
func skillVersion(digest string) string {
	if len(digest) > 12 {
		return digest[:12]
	}
	return digest
}

// BuildRun turns a run into its spans. The root span is the run (an agent
// observation). Each model call is a generation and each tool call a tool
// span under it, grouped by attempt when the run made more than one. Scorer
// calls are evaluator spans. Text is included as r.Content allows.
func (c *Client) BuildRun(r Run) []Span {
	rec := r.Record
	t := trace{
		id:      TraceID(rec.ID),
		name:    "aeon:" + rec.Skill,
		session: SessionID(rec),
		tags:    runTags(rec, c.Repo),
		user:    Target(r),
		env:     c.Environment,
		release: c.Release,
		version: skillVersion(r.SkillDigest),
		content: content(r.Content),
	}
	start := rec.CreatedAt
	end := runEnd(r)
	root := t.span("root", "", rec.Skill, "agent", start, end)
	for k, v := range runMetadata(rec) {
		root.set("langfuse.trace.metadata."+k, v)
	}
	if t.user != "" {
		root.set("langfuse.trace.metadata.target", t.user)
	}
	if t.version != "" {
		root.set("langfuse.trace.metadata.skill_sha", t.version)
	}
	if t.full() && (r.System != "" || r.Prompt != "") {
		root.setJSON("langfuse.observation.input", map[string]any{"system": r.System, "prompt": r.Prompt})
	}
	if t.withOutput() {
		switch {
		case r.Output != "":
			root.setText("langfuse.observation.output", r.Output)
		case rec.Error != "":
			root.setText("langfuse.observation.output", rec.Error)
		}
	}
	if level, msg := runLevel(rec, len(r.Attempts)); level != "" {
		root.problem(level, runClass(rec, r.Attempts, msg), msg)
	}
	spans := []Span{root}

	grouped := len(r.Attempts) > 1
	cursor := start
	for _, a := range r.Attempts {
		if a.Start.IsZero() {
			a.Start = cursor
		}
		if a.End.IsZero() || a.End.Before(a.Start) {
			a.End = a.Start
		}
		parent := "root"
		if grouped {
			path := "a" + strconv.Itoa(a.N)
			spans = append(spans, t.attemptSpan(path, "root", a))
			parent = path
		}
		if a.parsed != nil {
			spans = append(spans, t.parsedSpans("a"+strconv.Itoa(a.N), parent, a.parsed.gens, a.parsed.calls, a.Start, a.End, a.Provider)...)
		} else {
			spans = append(spans, t.streamSpans("a"+strconv.Itoa(a.N), parent, a.Raw, a.Start, a.End, a.Provider)...)
		}
		cursor = a.End
	}
	hosts := toolSpans(spans)
	for i, n := range r.Nested {
		spans = append(spans, t.nestedSpans("n"+strconv.Itoa(i+1), hostFor(hosts, n.Run, root.SpanID), n)...)
	}
	for i, s := range r.Scorers {
		path := "s" + strconv.Itoa(i+1)
		name := "score"
		if s.Variant != "" {
			name += " " + s.Variant
		}
		if s.Start.IsZero() {
			s.Start = cursor
		}
		if s.End.IsZero() {
			s.End = s.Start
		}
		ev := t.span(path, "root", name, "evaluator", s.Start, s.End)
		ev.set("langfuse.observation.metadata.model", s.Model)
		if t.full() {
			ev.setText("langfuse.observation.input", s.Prompt)
		}
		if t.withOutput() {
			ev.setJSON("langfuse.observation.output", map[string]any{"score": s.Score, "dimensions": s.Dimensions, "flags": s.Flags, "error": s.Error})
		} else {
			ev.set("langfuse.observation.metadata.score", s.Score)
		}
		if s.Error != "" {
			ev.problem("ERROR", classify(s.Error), s.Error)
		}
		spans = append(spans, ev)
		spans = append(spans, t.streamSpans(path, path, s.Raw, s.Start, s.End, "")...)
	}
	return spans
}

// attemptSpan groups one attempt's calls when a run made more than one.
func (t trace) attemptSpan(path, parent string, a Attempt) Span {
	name := "attempt " + strconv.Itoa(a.N)
	if a.Variant != "" {
		name += " (variant " + a.Variant + ")"
	}
	name += ": " + strings.TrimPrefix(a.Provider+"/"+a.Model, "/")
	as := t.span(path, parent, name, "span", a.Start, a.End)
	as.set("langfuse.observation.metadata.provider", a.Provider)
	as.set("langfuse.observation.metadata.model", a.Model)
	if a.Variant != "" {
		as.set("langfuse.observation.metadata.variant", a.Variant)
	}
	if a.Reason != "" {
		class := cascadeClasses[a.Reason]
		if class == "" {
			class = "other"
		}
		as.problem("WARNING", class, "attempt failed: "+a.Reason)
	}
	return as
}

// streamSpans renders one omp stream: a generation per model call and a tool
// span per tool call, all under parent. Calls the stream gives no time for
// are placed from start onward; nothing ends after end.
func (t trace) streamSpans(prefix, parent string, raw []byte, start, end time.Time, provider string) []Span {
	if len(raw) == 0 {
		return nil
	}
	gens, calls := parseStream(raw)
	return t.parsedSpans(prefix, parent, gens, calls, start, end, provider)
}

// parsedSpans is streamSpans for a stream already parsed (LoadRun streams a
// stored omp.jsonl instead of holding it whole).
func (t trace) parsedSpans(prefix, parent string, gens []gen, calls []*call, start, end time.Time, provider string) []Span {
	if len(gens) == 0 && len(calls) == 0 {
		return nil
	}
	// A stream that ended on a policy refusal fails its unrun tool calls for
	// that reason, whatever their result text says.
	refused := len(gens) > 0 && genClass(gens[len(gens)-1].Err) == "refusal"
	var spans []Span
	cursor := start
	for i, g := range gens {
		if g.Start.IsZero() {
			g.Start = cursor
		}
		if g.End.IsZero() || g.End.Before(g.Start) {
			g.End = g.Start
		}
		cursor = g.End
		path := prefix + "/g" + strconv.Itoa(i+1)
		// One stable name for every model call, so Langfuse groups them; the
		// call's place in the run is metadata.
		s := t.span(path, parent, "model call", "generation", g.Start, g.End)
		s.set("langfuse.observation.metadata.turn", i+1)
		model := g.Model
		if model != "" {
			s.set("langfuse.observation.model.name", model)
		}
		if g.Provider != "" {
			s.set("langfuse.observation.metadata.provider", g.Provider)
		} else if provider != "" {
			s.set("langfuse.observation.metadata.provider", provider)
		}
		if g.StopReason != "" {
			s.set("langfuse.observation.metadata.stop_reason", g.StopReason)
		}
		if !g.CompletionStart.IsZero() {
			s.set("langfuse.observation.completion_start_time", g.CompletionStart.Format(time.RFC3339Nano))
		}
		if g.HasUsage {
			setUsage(&s, g.Usage)
		}
		if t.full() {
			if len(g.Input) > 0 {
				s.setJSON("langfuse.observation.input", g.Input)
			}
			s.setJSON("langfuse.observation.output", g.Output)
		}
		if g.Err != "" {
			s.problem("ERROR", genClass(g.Err), g.Err)
		}
		spans = append(spans, s)
	}
	for i, c := range calls {
		if c.Name == "" {
			continue
		}
		if c.Start.IsZero() {
			c.Start = start
		}
		if c.End.IsZero() || c.End.Before(c.Start) {
			c.End = end
			if c.End.Before(c.Start) {
				c.End = c.Start
			}
		}
		path := prefix + "/t" + strconv.Itoa(i+1)
		s := t.span(path, parent, c.Name, "tool", c.Start, c.End)
		if c.ID != "" {
			s.set("langfuse.observation.metadata.call_id", c.ID)
		}
		if !c.Ended {
			s.set("langfuse.observation.metadata.ended", false)
		}
		if c.Async {
			s.set("langfuse.observation.metadata.backgrounded", true)
		}
		if t.full() {
			s.setJSON("langfuse.observation.input", c.Args)
			s.setText("langfuse.observation.output", c.Result)
		}
		if c.IsError {
			// Only the class, the exit code and one error line: the whole
			// result is the span's output already.
			level, class, reason := toolProblem(c.Result, refused)
			if !t.full() {
				reason = "tool call failed"
				if m := exitLine.FindAllStringSubmatch(c.Result, -1); len(m) > 0 {
					reason = "exit " + m[len(m)-1][1]
				}
			}
			s.problem(level, class, reason)
		}
		spans = append(spans, s)
		// A task tool's sub-agents never reach the parent stream. Each one is
		// a generation under the tool with its own model and spend, so the
		// trace's cost covers them and splits by model. When omp reported
		// no per-agent spend, their summed spend is one generation instead.
		if agents := c.Agents; len(agents) > 0 && allUsage(agents) {
			for j, a := range agents {
				spans = append(spans, t.subAgentSpan(path+"/sub"+strconv.Itoa(j+1), path, c, a))
			}
		} else if c.HasChild {
			sub := t.span(path+"/sub", path, c.Name+" sub-agents", "generation", c.Start, c.End)
			setUsage(&sub, c.Child)
			spans = append(spans, sub)
		}
	}
	return spans
}

func allUsage(agents []subAgent) bool {
	for _, a := range agents {
		if !a.HasUsage {
			return false
		}
	}
	return true
}

// subAgentSpan is one sub-agent of tool call c. Sub-agents of one call run in
// parallel, so each starts with the call and lasts its own duration.
func (t trace) subAgentSpan(path, parent string, c *call, a subAgent) Span {
	end := c.End
	if a.Duration > 0 {
		end = c.Start.Add(a.Duration)
		if c.End.After(c.Start) && end.After(c.End) {
			end = c.End
		}
	}
	s := t.span(path, parent, c.Name+" sub-agent", "generation", c.Start, end)
	if a.Model != "" {
		s.set("langfuse.observation.model.name", a.Model)
	}
	if a.Provider != "" {
		s.set("langfuse.observation.metadata.provider", a.Provider)
	}
	if a.ID != "" {
		s.set("langfuse.observation.metadata.item_id", a.ID)
	}
	if a.Agent != "" {
		s.set("langfuse.observation.metadata.agent", a.Agent)
	}
	if a.Thinking != "" {
		s.set("langfuse.observation.metadata.thinking", a.Thinking)
	}
	s.set("langfuse.observation.metadata.index", a.Index)
	s.set("langfuse.observation.metadata.requests", a.Requests)
	setUsage(&s, a.Usage)
	if t.full() {
		s.setText("langfuse.observation.input", a.Assignment)
		s.setText("langfuse.observation.output", a.Output)
	}
	if a.ExitCode != 0 {
		msg := "sub-agent exited " + strconv.Itoa(a.ExitCode)
		if line := firstLine(a.Stderr); t.full() && line != "" {
			msg += ": " + line
		}
		s.problem("ERROR", exitClass(a.ExitCode, a.Stderr), msg)
	}
	return s
}

// firstLine is the first non-empty line of s, cut to 200 bytes.
func firstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			if len(l) > 200 {
				l = strings.ToValidUTF8(l[:200], "")
			}
			return l
		}
	}
	return ""
}

func setUsage(s *Span, u omp.Usage) {
	details := map[string]int{"input": u.InputTokens, "output": u.OutputTokens}
	if u.CacheRead > 0 {
		details["cache_read_input_tokens"] = u.CacheRead
	}
	if u.CacheCreate > 0 {
		details["cache_creation_input_tokens"] = u.CacheCreate
	}
	s.setJSON("langfuse.observation.usage_details", details)
	if u.CostUSD > 0 {
		s.setJSON("langfuse.observation.cost_details", map[string]float64{"total": u.CostUSD})
	}
}

func content(c string) string {
	switch c {
	case ContentOutput, ContentMetadata:
		return c
	}
	return ContentFull
}

func runEnd(r Run) time.Time {
	rec := r.Record
	end := rec.CreatedAt
	if rec.CompletedAt != nil && rec.CompletedAt.After(end) {
		end = *rec.CompletedAt
	} else if rec.UpdatedAt.After(end) {
		end = rec.UpdatedAt
	}
	for _, a := range r.Attempts {
		if a.End.After(end) {
			end = a.End
		}
	}
	for _, s := range r.Scorers {
		if s.End.After(end) {
			end = s.End
		}
	}
	return end
}

// runLevel is the root span's level: ERROR for a run that started and failed,
// WARNING for one that was skipped before omp ran, ended lost or partial, or
// ended on a policy skip after it ran (a provider refusal): the engine counts
// that as a skip, not a failure (ledger.IsPolicySkip), for the circuit and
// health alike, so the trace must not page on it either.
func runLevel(rec *ledger.Record, attempts int) (string, string) {
	ok := rec.SkillSuccess != nil && *rec.SkillSuccess
	switch {
	case rec.Status == ledger.StatusLost || rec.Status == ledger.StatusPartial:
		return "WARNING", "run " + rec.Status
	case ok:
		return "", ""
	case attempts == 0 && rec.Error != "":
		return "WARNING", "skipped: " + rec.Error
	case ledger.IsPolicySkip(rec.Error):
		return "WARNING", "policy skip: " + rec.Error
	case rec.Error != "":
		return "ERROR", rec.Error
	case rec.Status == ledger.StatusCompleted && rec.SkillSuccess != nil:
		return "ERROR", "skill did not succeed"
	}
	return "", ""
}

// runClass is the error class of a run that did not succeed: a stuck run
// reconciled as lost or partial hit its deadline; otherwise the last failed
// attempt's cascade class, then the message text.
func runClass(rec *ledger.Record, attempts []Attempt, msg string) string {
	if rec.Status == ledger.StatusLost || rec.Status == ledger.StatusPartial {
		return "timeout"
	}
	for i := len(attempts) - 1; i >= 0; i-- {
		if c := cascadeClasses[attempts[i].Reason]; c != "" {
			return c
		}
	}
	return classify(msg)
}

// runTags are the run's trace tags; repo is the instance's owner/name, "" for
// none.
func runTags(rec *ledger.Record, repo string) []string {
	tags := []string{"skill:" + rec.Skill}
	if repo != "" {
		tags = append(tags, "repo:"+repo)
	}
	if rec.TriggerKind != "" {
		tags = append(tags, "trigger:"+rec.TriggerKind)
	}
	if rec.Executor != "" {
		tags = append(tags, "executor:"+rec.Executor)
	}
	if rec.Provider != "" {
		tags = append(tags, "provider:"+rec.Provider)
	}
	tags = append(tags, "outcome:"+outcome(rec))
	if rec.ParentRunID != "" {
		tags = append(tags, "delegated")
	}
	sort.Strings(tags)
	return tags
}

func outcome(rec *ledger.Record) string {
	switch {
	case rec.Status == ledger.StatusLost || rec.Status == ledger.StatusPartial:
		return rec.Status
	case rec.SkillSuccess != nil && *rec.SkillSuccess:
		return "ok"
	case rec.Attempts == 0 && rec.Error != "":
		return "skipped"
	case rec.Status != ledger.StatusCompleted:
		return rec.Status
	}
	return "failed"
}

// runMetadata is the record's fields worth filtering and reading in Langfuse.
func runMetadata(rec *ledger.Record) map[string]any {
	m := map[string]any{
		"run_id":       rec.ID,
		"skill":        rec.Skill,
		"status":       rec.Status,
		"executor":     rec.Executor,
		"write_scope":  rec.WriteScope,
		"publish":      rec.Publish,
		"notify":       rec.Notify,
		"score_status": rec.ScoreStatus,
		"attempts":     rec.Attempts,
		"cost_usd":     rec.Usage.CostUSD,
	}
	opt := func(k, v string) {
		if v != "" {
			m[k] = v
		}
	}
	opt("trigger_kind", rec.TriggerKind)
	opt("trigger_ref", rec.TriggerRef)
	opt("parent_run_id", rec.ParentRunID)
	opt("provider", rec.Provider)
	opt("requested_model", rec.RequestedModel)
	opt("actual_model", rec.ActualModel)
	opt("model_swap", rec.ModelSwap)
	opt("score_model", rec.ScoreModel)
	opt("cyber_access_program", rec.CyberAccessProgram)
	opt("fallback_reason", rec.FallbackReason)
	opt("omp_version", rec.OMPVersion)
	opt("limit_stop", rec.LimitStop)
	opt("remedy", rec.Remedy)
	opt("error", rec.Error)
	opt("commit_sha", rec.CommitSHA)
	opt("proposal_url", rec.ProposalURL)
	opt("choice", rec.Choice)
	if rec.SkillSuccess != nil {
		m["skill_success"] = *rec.SkillSuccess
	}
	if rec.ScopeOK != nil {
		m["scope_ok"] = *rec.ScopeOK
	}
	if len(rec.ScopeViolations) > 0 {
		m["scope_violations"] = strings.Join(rec.ScopeViolations, ", ")
	}
	if len(rec.OutboundAttempts) > 0 {
		m["outbound_attempts"] = strings.Join(rec.OutboundAttempts, "; ")
	}
	if rec.Score != nil {
		m["score"] = *rec.Score
	}
	if len(rec.ScoreFlags) > 0 {
		m["score_flags"] = strings.Join(rec.ScoreFlags, "; ")
	}
	if rec.Usage.Estimated {
		m["cost_estimated"] = true
	}
	if len(rec.ToolCalls) > 0 {
		var parts []string
		for _, tc := range rec.ToolCalls {
			parts = append(parts, fmt.Sprintf("%s x%d", tc.Name, tc.Count))
		}
		m["tool_calls"] = strings.Join(parts, ", ")
	}
	if rec.Quota != nil {
		for p, pct := range rec.Quota.Providers {
			m["quota_used_pct."+p] = pct
		}
	}
	return m
}

// Score names, the same in every Langfuse project of this operator: run_ok
// (BOOLEAN), quality and quality.<dimension> (NUMERIC 1-5), operator
// (CATEGORICAL), and the outcome scores recall_hit and patch_staged (BOOLEAN)
// and findings_total (NUMERIC, 0 and up).
const (
	ScoreRunOK         = "run_ok"
	ScoreQuality       = "quality"
	ScoreOperator      = "operator"
	ScoreRecallHit     = "recall_hit"
	ScorePatchStaged   = "patch_staged"
	ScoreFindingsTotal = "findings_total"
)

// RunScores are the scores a run's trace carries: the scorer's overall grade
// and its dimensions, choose-best variant grades, whether the run succeeded,
// what it produced (Outcome), and the operator's reaction when there is one.
func RunScores(r Run) []Score {
	rec := r.Record
	id := TraceID(rec.ID)
	var out []Score
	if rec.Score != nil {
		out = append(out, newScore(id, ScoreQuality, *rec.Score, "NUMERIC", strings.Join(rec.ScoreFlags, "; ")))
	}
	if len(r.Scorers) == 1 && r.Scorers[0].Error == "" {
		dims := make([]string, 0, len(r.Scorers[0].Dimensions))
		for k := range r.Scorers[0].Dimensions {
			dims = append(dims, k)
		}
		sort.Strings(dims)
		for _, k := range dims {
			out = append(out, newScore(id, ScoreQuality+"."+k, r.Scorers[0].Dimensions[k], "NUMERIC", ""))
		}
	}
	if rec.VariantAScore != nil {
		out = append(out, newScore(id, ScoreQuality+".variant_a", *rec.VariantAScore, "NUMERIC", ""))
	}
	if rec.VariantBScore != nil {
		out = append(out, newScore(id, ScoreQuality+".variant_b", *rec.VariantBScore, "NUMERIC", ""))
	}
	ran := len(r.Attempts) > 0 || rec.Attempts > 0
	if rec.SkillSuccess != nil && ran {
		out = append(out, newScore(id, ScoreRunOK, boolValue(*rec.SkillSuccess), "BOOLEAN", ""))
	}
	if ran {
		out = append(out, outcomeScores(id, r.Outcome)...)
	}
	out = append(out, ReactionScores(rec)...)
	return out
}

// ReactionScores is the operator's reaction to a run as a score, empty when
// there is none.
func ReactionScores(rec *ledger.Record) []Score {
	if rec.Reaction == nil || rec.Reaction.Rank == "" {
		return nil
	}
	comment := ""
	if rec.Reaction.Operator != "" {
		comment = "by " + rec.Reaction.Operator
	}
	if rec.Reaction.Pick != "" {
		comment = strings.TrimSpace(comment + " (picked " + rec.Reaction.Pick + ")")
	}
	return []Score{newScore(TraceID(rec.ID), ScoreOperator, rec.Reaction.Rank, "CATEGORICAL", comment)}
}
