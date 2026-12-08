package tui

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/usage"
)

// This file holds the two run-centric overlay loaders wired into overlay.go's
// dispatch table: loadRunDetail (one run's full record) and loadTrace (the
// causal delegation tree around a run). Both are pure reads over the committed
// ledger - they never write files or dirty git - so they are safe to run on the
// overlay's off-UI goroutine. They return a rendered lipgloss string that the
// overlay viewport scrolls; an empty cfg or a load failure renders an errStyle
// line rather than panicking, since the overlay goroutine has no other channel
// to report trouble on.

// rdLabelWidth is the label column the run-detail kv lines align to. Every label
// below is kept at or under this width so kv never truncates the gold column.
const rdLabelWidth = 18

// loadRunDetail loads one run by id and renders its full record as an aligned
// detail sheet, grouped into sections (trigger, model, scope, outcome, usage,
// tools, variants, artifacts, timing, error). Nil pointers and empty fields show
// "-" via kv; optional slices and choose-best variants are shown only when set so
// a plain single-attempt run stays uncluttered.
func loadRunDetail(cfg *config.File, id string) string {
	if cfg == nil {
		return errStyle.Render("no config")
	}
	rec, err := ledger.New(cfg.WorkspaceDir).Load(id)
	if err != nil {
		return errStyle.Render("load run " + id + ": " + err.Error())
	}

	var b strings.Builder
	line := func(label, value string) { b.WriteString(kv(label, value, rdLabelWidth) + "\n") }
	section := func(name string) { b.WriteString("\n" + titleStyle.Render(name) + "\n") }

	b.WriteString(titleStyle.Render(rec.ID) + "\n")
	line("status", ledger.DisplayStatus(rec))
	line("skill", rec.Skill)
	line("executor", rec.Executor)

	section("TRIGGER")
	line("kind", rec.TriggerKind)
	line("ref", rec.TriggerRef)
	line("parent run", rec.ParentRunID)
	line("delegate perm", rec.DelegatePerm)

	section("MODEL")
	line("req provider", rec.RequestedProvider)
	line("req model", rec.RequestedModel)
	line("actual model", rec.ActualModel)
	line("provider", rec.Provider)
	line("omp version", rec.OMPVersion)
	if rec.FallbackReason != "" {
		line("fallback", rec.FallbackReason)
	}
	if rec.Attempts > 0 {
		line("attempts", strconv.Itoa(rec.Attempts))
	}
	for i, a := range rec.AttemptLog {
		var parts []string
		if a.Provider != "" {
			parts = append(parts, a.Provider)
		}
		if a.Model != "" {
			parts = append(parts, a.Model)
		}
		if a.Reason != "" {
			parts = append(parts, "("+a.Reason+")")
		}
		if a.Usage != nil {
			parts = append(parts, rdUsageStr(*a.Usage))
		}
		line(fmt.Sprintf("attempt %d", i+1), strings.Join(parts, " "))
	}

	section("SCOPE & GOVERNANCE")
	line("write scope", rec.WriteScope)
	line("skill success", rdBoolStr(rec.SkillSuccess))
	line("scope ok", rdBoolStr(rec.ScopeOK))
	if len(rec.ScopeViolations) > 0 {
		line("scope viol", strings.Join(rec.ScopeViolations, ", "))
	}
	if len(rec.StrippedCaps) > 0 {
		line("stripped caps", strings.Join(rec.StrippedCaps, ", "))
	}
	if len(rec.WithheldSecrets) > 0 {
		line("withheld", strings.Join(rec.WithheldSecrets, ", "))
	}
	if len(rec.OutboundAttempts) > 0 {
		line("outbound tried", strings.Join(rec.OutboundAttempts, "; "))
	}
	if rec.Sandbox != "" {
		line("sandbox", rec.Sandbox)
	}

	section("OUTCOME")
	line("publish", rec.Publish)
	line("notify", rec.Notify)
	line("score status", rec.ScoreStatus)
	line("score", rdIntStr(rec.Score))
	if len(rec.ScoreFlags) > 0 {
		line("score flags", strings.Join(rec.ScoreFlags, ", "))
	}
	line("choice", rec.Choice)
	line("reaction", rdReactionStr(rec.Reaction))
	b.WriteString(approvalSection(rec.Approval))

	section("USAGE")
	u := rec.Usage
	if u.Unknown {
		line("tokens", "unknown")
	} else {
		line("tokens", fmt.Sprintf("in %d / out %d / cache r %d / cache w %d",
			u.InputTokens, u.OutputTokens, u.CacheRead, u.CacheCreate))
		if pct, ok := u.CacheHitPct(); ok {
			line("cache hit", fmt.Sprintf("%.0f%%", pct))
		}
	}
	line("cost", rdCostStr(u))
	if u.PricedAs != "" {
		line("priced as", u.PricedAs)
	}
	if rec.ScoreUsage != nil {
		line("scorer", rdUsageStr(*rec.ScoreUsage))
	}
	if rec.Quota != nil {
		var subs []string
		for _, p := range sortedKeys(rec.Quota.Providers) {
			subs = append(subs, fmt.Sprintf("%s %.0f%%", p, rec.Quota.Providers[p]))
		}
		line("subscription", strings.Join(subs, ", ")+" at "+rdTimeStr(rec.Quota.At))
	}

	if len(rec.ToolCalls) > 0 {
		section("TOOLS")
		for _, t := range rec.ToolCalls {
			line(t.Name, strconv.Itoa(t.Count))
		}
	}

	if rec.VariantAPath != "" || rec.VariantBPath != "" {
		section("VARIANTS")
		line("variant a", rec.VariantAPath)
		line("variant a score", rdIntStr(rec.VariantAScore))
		line("variant b", rec.VariantBPath)
		line("variant b score", rdIntStr(rec.VariantBScore))
	}

	section("ARTIFACTS")
	line("result path", rec.ResultPath)
	line("result hash", rec.ResultHash)
	line("commit sha", rec.CommitSHA)
	line("proposal url", rec.ProposalURL)
	if rec.IdempotencyKey != "" {
		line("idempotency", rec.IdempotencyKey)
	}

	section("TIMING")
	line("scheduled at", rdTimePtrStr(rec.ScheduledAt))
	line("deadline", rdTimePtrStr(rec.Deadline))
	line("created at", rdTimeStr(rec.CreatedAt))
	line("updated at", rdTimeStr(rec.UpdatedAt))
	line("completed at", rdTimePtrStr(rec.CompletedAt))

	if rec.Error != "" {
		section("ERROR")
		b.WriteString(errStyle.Render(rec.Error) + "\n")
	}

	return b.String()
}

// loadTrace renders the causal delegation tree that contains id. It lists the
// whole ledger, builds the tree that walks up to the topmost ancestor and back
// down through every delegated child, and formats it in report mode so each node
// carries its why/cost/score/tools/notify lines. The output is plain text that
// the viewport scrolls.
func loadTrace(cfg *config.File, id string) string {
	return loadTraceMode(cfg, id, true)
}

// sortedKeys returns a map's keys in order, for a stable detail line.
func sortedKeys(m map[string]float64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// rdCostStr renders a cost with "(est)" when Aeon Next priced it.
func rdCostStr(u ledger.Usage) string {
	s := fmt.Sprintf("$%.4f", u.CostUSD)
	if u.Estimated {
		s += " (est)"
	}
	return s
}

// rdUsageStr renders one invocation's usage on a single line: "1.2k in /
// 300 out, cache 4.0k, $0.0123 (est)".
func rdUsageStr(u ledger.Usage) string {
	if u.Unknown && u.CostUSD == 0 {
		return "usage unknown"
	}
	s := fmt.Sprintf("%s in / %s out", usage.FormatTokens(u.InputTokens), usage.FormatTokens(u.OutputTokens))
	if u.CacheRead+u.CacheCreate > 0 {
		s += fmt.Sprintf(", cache %s/%s", usage.FormatTokens(u.CacheRead), usage.FormatTokens(u.CacheCreate))
	}
	return s + ", " + rdCostStr(u)
}

// rdBoolStr renders a *bool tri-state: "yes"/"no", or "-" when the run never
// recorded the flag (nil).
func rdBoolStr(b *bool) string {
	if b == nil {
		return "-"
	}
	if *b {
		return "yes"
	}
	return "no"
}

// rdIntStr renders a *int, showing "-" for an unscored/unset value.
func rdIntStr(i *int) string {
	if i == nil {
		return "-"
	}
	return strconv.Itoa(*i)
}

// rdReactionStr renders the single reward record as "rank=up pick=a by=operator
// at=...", or "-" when no human has reacted.
func rdReactionStr(rx *ledger.Reaction) string {
	if rx == nil {
		return "-"
	}
	parts := []string{"rank=" + rx.Rank}
	if rx.Pick != "" {
		parts = append(parts, "pick="+rx.Pick)
	}
	if rx.Operator != "" {
		parts = append(parts, "by="+rx.Operator)
	}
	if !rx.At.IsZero() {
		parts = append(parts, "at="+rdTimeStr(rx.At))
	}
	return strings.Join(parts, " ")
}

// rdTimeStr renders an absolute local timestamp with a compact relative age, e.g.
// "2026-09-10 14:03:11 (2m)". A zero time shows "-".
func rdTimeStr(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04:05") + " (" + rdRelative(t) + ")"
}

// rdRelative is a run-detail time relative to now: its age for a past time
// (shortAge), "in 4m" for a future one such as a deadline not yet reached, so
// a deadline minutes ahead never reads as "now".
func rdRelative(t time.Time) string {
	d := time.Until(t)
	if d < time.Minute {
		return shortAge(t)
	}
	switch {
	case d < time.Hour:
		return fmt.Sprintf("in %dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("in %dh", int(d.Hours()))
	default:
		return fmt.Sprintf("in %dd", int(d.Hours()/24))
	}
}

// rdTimePtrStr renders an optional timestamp, showing "-" when unset (nil).
func rdTimePtrStr(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return rdTimeStr(*t)
}
