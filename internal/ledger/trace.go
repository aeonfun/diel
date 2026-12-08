package ledger

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/aeonfun/aeon-next/internal/usage"
)

// TraceNode is one run in a causal tree. Children are delegated runs (which
// record ParentRunID) and explicit checkpoint resumes (which record their source
// run in TriggerRef).
type TraceNode struct {
	Record   *Record
	Children []*TraceNode
}

// BuildTrace assembles the causal tree that contains id. It walks ParentRunID
// up to the topmost ancestor so the whole chain that led to id is visible, then
// builds the subtree of every run each node spawned. It is read-only over the
// records the ledger already holds and adds no new writes.
func BuildTrace(recs []*Record, id string) (root *TraceNode, target *Record, err error) {
	index := map[string]*Record{}
	for _, r := range recs {
		if r != nil {
			index[r.ID] = r
		}
	}
	target = index[id]
	if target == nil {
		return nil, nil, fmt.Errorf("run %s not found", id)
	}
	parentID := func(r *Record) string {
		if r.ParentRunID != "" {
			return r.ParentRunID
		}
		if r.TriggerKind == "resume" {
			return r.TriggerRef
		}
		return ""
	}
	children := map[string][]*Record{}
	for _, r := range recs {
		if r == nil || parentID(r) == "" {
			continue
		}
		children[parentID(r)] = append(children[parentID(r)], r)
	}
	// Walk to the topmost ancestor still present in the ledger. A guard bounds
	// the walk so a corrupt cycle in ParentRunID cannot loop forever.
	rootRec := target
	seen := map[string]bool{}
	for i := 0; i < len(recs)+1; i++ {
		parentRef := parentID(rootRec)
		if parentRef == "" || seen[rootRec.ID] {
			break
		}
		seen[rootRec.ID] = true
		parent, ok := index[parentRef]
		if !ok {
			break
		}
		rootRec = parent
	}
	built := map[string]bool{}
	var build func(r *Record) *TraceNode
	build = func(r *Record) *TraceNode {
		node := &TraceNode{Record: r}
		if built[r.ID] {
			return node
		}
		built[r.ID] = true
		kids := children[r.ID]
		sort.Slice(kids, func(i, j int) bool { return kids[i].CreatedAt.Before(kids[j].CreatedAt) })
		for _, k := range kids {
			node.Children = append(node.Children, build(k))
		}
		return node
	}
	return build(rootRec), target, nil
}

// Format renders a trace tree as an indented causal outline. When report is
// true each node also gets a why-line explaining its trigger, cost, and score,
// and, when the run dir kept one, a per-turn usage breakdown (turnLines).
// The target run is marked so a deep tree still shows what was asked for. ws is
// the workspace dir; a report run-line reads the per-run notify.json under it to
// surface per-channel delivery outcomes (empty ws falls back to the aggregate).
func Format(root *TraceNode, targetID string, report bool, ws string) string {
	var b strings.Builder
	var walk func(n *TraceNode, depth int)
	walk = func(n *TraceNode, depth int) {
		r := n.Record
		indent := strings.Repeat("  ", depth)
		marker := ""
		if r.ID == targetID {
			marker = " *"
		}
		fmt.Fprintf(&b, "%s%s [%s] %s%s\n", indent, r.ID, r.Skill, DisplayStatus(r), marker)
		if r.Error != "" && (r.SkillSuccess == nil || !*r.SkillSuccess) {
			what := "error"
			if NotStarted(r) {
				what = "not run"
			}
			fmt.Fprintf(&b, "%s  %s: %s\n", indent, what, r.Error)
			if r.Remedy != "" {
				fmt.Fprintf(&b, "%s  what to do: %s\n", indent, r.Remedy)
			}
		}
		if r.Unmasked != "" {
			fmt.Fprintf(&b, "%s  warning: %s\n", indent, r.Unmasked)
		}
		if report {
			fmt.Fprintf(&b, "%s  why: %s\n", indent, whyLine(r))
			fmt.Fprintf(&b, "%s  run: %s\n", indent, runLine(r, ws))
			for _, l := range turnLines(ws, r.ID) {
				fmt.Fprintf(&b, "%s  %s\n", indent, l)
			}
		}
		for _, c := range n.Children {
			walk(c, depth+1)
		}
	}
	walk(root, 0)
	return b.String()
}

func whyLine(r *Record) string {
	kind := r.TriggerKind
	if kind == "" {
		kind = "unknown"
	}
	switch kind {
	case "delegate":
		ref := r.ParentRunID
		if ref == "" {
			ref = r.TriggerRef
		}
		perm := r.DelegatePerm
		if perm == "" {
			perm = "run"
		}
		detail := "permission " + perm
		if h := r.Handoff.Ref(); h != "" {
			detail += ", handoff " + h
		}
		return fmt.Sprintf("delegated by %s (%s)", ref, detail)
	case "schedule":
		if r.TriggerRef != "" {
			return "scheduled slot " + r.TriggerRef
		}
		return "scheduled"
	case "reactive":
		if r.TriggerRef != "" {
			return "reactive when " + r.TriggerRef
		}
		return "reactive condition"
	case "event":
		if r.TriggerRef != "" {
			return "github event " + r.TriggerRef
		}
		return "external event"
	case "resume":
		if r.TriggerRef != "" {
			return "resumed from checkpoint on " + r.TriggerRef
		}
		return "resumed from checkpoint"
	case "manual":
		return "manual run"
	default:
		return kind
	}
}

func runLine(r *Record, ws string) string {
	parts := []string{"skill=" + r.Skill}
	if r.Provider != "" {
		parts = append(parts, "provider="+r.Provider)
	}
	model := r.ActualModel
	if model == "" {
		model = r.RequestedModel
	}
	if model != "" {
		parts = append(parts, "model="+model)
	}
	if u := r.Usage; !u.Unknown && u.Prompt()+u.OutputTokens > 0 {
		tok := fmt.Sprintf("tokens=%s/%s", usage.FormatTokens(u.Prompt()), usage.FormatTokens(u.OutputTokens))
		if pct, ok := u.CacheHitPct(); ok && u.CacheRead > 0 {
			tok += fmt.Sprintf("(cache %.0f%%)", pct)
		}
		parts = append(parts, tok)
	}
	if r.Usage.CostUSD > 0 {
		cost := fmt.Sprintf("cost=$%.4f", r.Usage.CostUSD)
		if r.Usage.Estimated {
			cost += "(est)"
		}
		parts = append(parts, cost)
	}
	if r.ScoreUsage != nil && r.ScoreUsage.CostUSD > 0 {
		cost := fmt.Sprintf("scorer=$%.4f", r.ScoreUsage.CostUSD)
		if r.ScoreUsage.Estimated {
			cost += "(est)"
		}
		parts = append(parts, cost)
	}
	if r.Score != nil {
		parts = append(parts, fmt.Sprintf("score=%d", *r.Score))
	}
	if r.CommitSHA != "" {
		parts = append(parts, "snapshot="+shortSHA(r.CommitSHA))
	}
	if len(r.ToolCalls) > 0 {
		parts = append(parts, "tools="+toolSummary(r.ToolCalls))
	}
	if len(r.StrippedCaps) > 0 {
		parts = append(parts, "stripped="+strings.Join(r.StrippedCaps, ","))
	}
	if len(r.OutboundAttempts) > 0 {
		parts = append(parts, fmt.Sprintf("outbound-blocked=%d", len(r.OutboundAttempts)))
	}
	if n := notifySummary(ws, r.ID, r.Notify); n != "" {
		parts = append(parts, "notify="+n)
	}
	parts = append(parts, "status="+r.Status)
	return strings.Join(parts, " ")
}

// notifySummary renders the per-channel delivery outcome for a run's report
// line. The runner writes the full channels.Result to .aeon/<run-id>/
// notify.json but only an aggregate status ever reached the ledger, so a
// Telegram-ok + Slack-fail run read as a flat "delivered" and the per-channel
// failure was invisible from any command. This reads that side file back and
// derives ok channels from its receipts and failed channels from its errors.
// It mirrors the JSON the runner round-trips rather than importing channels.
// A skipped or no-notify run never writes the file, so an absent file is normal
// and falls back to the aggregate the ledger recorded (r.Notify).
func notifySummary(ws, runID, aggregate string) string {
	if ws != "" && runID != "" {
		if data, err := os.ReadFile(filepath.Join(ws, ".aeon", runID, "notify.json")); err == nil {
			var nr struct {
				Status   string            `json:"status"`
				Receipts map[string]string `json:"receipts"`
				Errors   map[string]string `json:"errors"`
			}
			if json.Unmarshal(data, &nr) == nil {
				if s := channelSummary(nr.Receipts, nr.Errors); s != "" {
					return s
				}
				if nr.Status != "" {
					return nr.Status
				}
			}
		}
	}
	return aggregate
}

// channelSummary renders per-channel outcomes as "name:ok"/"name:failed", ok
// receipts first then failures, each group sorted for a deterministic line:
// "telegram:ok,slack:failed". It mirrors toolSummary's comma-joined idiom.
func channelSummary(receipts, errors map[string]string) string {
	ok := make([]string, 0, len(receipts))
	for ch := range receipts {
		ok = append(ok, ch+":ok")
	}
	sort.Strings(ok)
	fail := make([]string, 0, len(errors))
	for ch := range errors {
		fail = append(fail, ch+":failed")
	}
	sort.Strings(fail)
	return strings.Join(append(ok, fail...), ",")
}

// turnLines renders the per-turn usage the runner kept in .aeon/<run-id>/
// turns.json, one line per turn, so context growth across a run is visible:
// "turn 3: ctx 48.2k (in 1.1k, cache 46.0k/1.1k) out 412 $0.0150 ttft 1.7s
// gen 4.0s tools=bash*2". ctx is every prompt token the turn read. A turn of a
// cascade's later attempt is prefixed with its attempt, and the model is named
// on the first turn and wherever it changes. The file is local to the machine that ran the
// run (the run dir is gitignored), so an absent or unreadable file shows
// nothing.
func turnLines(ws, runID string) []string {
	if ws == "" || runID == "" {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(ws, ".aeon", runID, "turns.json"))
	if err != nil {
		return nil
	}
	var turns []usage.Turn
	if json.Unmarshal(data, &turns) != nil || len(turns) == 0 {
		return nil
	}
	multi := false
	for _, t := range turns {
		if t.Attempt > 1 {
			multi = true
		}
	}
	out := []string{"turns:"}
	prevModel := ""
	for _, t := range turns {
		u := t.Usage()
		label := fmt.Sprintf("turn %d", t.N)
		if multi {
			label = fmt.Sprintf("attempt %d turn %d", t.Attempt, t.N)
		}
		l := fmt.Sprintf("  %s: ctx %s (in %s, cache %s/%s) out %s", label,
			usage.FormatTokens(u.Prompt()), usage.FormatTokens(t.In),
			usage.FormatTokens(t.CacheRead), usage.FormatTokens(t.CacheCreate), usage.FormatTokens(t.Out))
		if t.CostUSD > 0 {
			l += fmt.Sprintf(" $%.4f", t.CostUSD)
			if t.Estimated {
				l += "(est)"
			}
		}
		if t.TTFTMs > 0 {
			l += fmt.Sprintf(" ttft %.1fs", float64(t.TTFTMs)/1000)
		}
		if t.DurationMs > 0 {
			l += fmt.Sprintf(" gen %.1fs", float64(t.DurationMs)/1000)
		}
		if len(t.Tools) > 0 {
			l += " tools=" + toolSummary(countTools(t.Tools))
		}
		if t.Model != "" && t.Model != prevModel {
			l += " model=" + t.Model
			prevModel = t.Model
		}
		out = append(out, l)
	}
	return out
}

// countTools folds a turn's tool names into name*count stats in first-call
// order, the shape toolSummary renders.
func countTools(names []string) []ToolStat {
	var out []ToolStat
	idx := map[string]int{}
	for _, n := range names {
		if i, ok := idx[n]; ok {
			out[i].Count++
			continue
		}
		idx[n] = len(out)
		out = append(out, ToolStat{Name: n, Count: 1})
	}
	return out
}

// toolSummary renders recorded tool calls as name*count, comma-separated, for
// the trace line: "tools=bash*3,web_fetch".
func toolSummary(calls []ToolStat) string {
	var b strings.Builder
	for i, c := range calls {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(c.Name)
		if c.Count > 1 {
			fmt.Fprintf(&b, "*%d", c.Count)
		}
	}
	return b.String()
}

// shortSHA trims a commit hash to its first 10 characters for display, leaving
// anything shorter untouched.
func shortSHA(sha string) string {
	if len(sha) <= 10 {
		return sha
	}
	return sha[:10]
}
