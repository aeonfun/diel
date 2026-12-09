package ledger

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/usage"
)

// UsageGroups are the keys a UsageReport can group runs by.
var UsageGroups = []string{"skill", "provider", "model", "day"}

// UsageRow is one group's totals in a UsageReport. CostUSD is what the runs
// themselves cost; EstimatedUSD is the part of it Aeon Next priced rather than
// omp reported; SubscriptionUSD is the part run on a subscription, a list
// price estimate nobody is billed; ScorerUSD is what grading them cost on top.
type UsageRow struct {
	Key          string  `json:"key"`
	Runs         int     `json:"runs"`
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	CacheRead    int     `json:"cache_read_tokens"`
	CacheCreate  int     `json:"cache_creation_tokens"`
	CacheHitPct  float64 `json:"cache_hit_pct"`
	CostUSD      float64 `json:"cost_usd"`
	EstimatedUSD float64 `json:"estimated_usd"`
	EstimatedPct float64 `json:"estimated_pct"`
	// SubscriptionUSD is the part of CostUSD that ran on a subscription.
	SubscriptionUSD float64 `json:"subscription_usd"`
	SubscriptionPct float64 `json:"subscription_pct"`
	ScorerUSD       float64 `json:"scorer_usd"`
}

// QuotaReading is the latest subscription used percent the usage gate read for
// one provider, and the run it was read for.
type QuotaReading struct {
	Provider string    `json:"provider"`
	Percent  float64   `json:"used_pct"`
	At       time.Time `json:"at"`
	RunID    string    `json:"run_id"`
}

// UsageReport folds the ledger's run usage into one row per group. It is a pure
// read of the records: nothing is priced again. Costs are at list price;
// BilledUSD is the part an API key paid for, what the spend cap counts by
// default (a subscription run's cost is an estimate nobody was charged).
type UsageReport struct {
	Since     time.Time      `json:"since"`
	By        string         `json:"by"`
	Rows      []UsageRow     `json:"rows"`
	Total     UsageRow       `json:"total"`
	BilledUSD float64        `json:"billed_usd"`
	Quota     []QuotaReading `json:"subscription,omitempty"`
}

// usagePart is one slice of a run's usage with the provider and model it ran
// on: one per metered cascade attempt, or the whole run for a record written
// before attempts were metered.
type usagePart struct {
	provider, model string
	u               Usage
	sub             bool // ran on a subscription, so CostUSD is list price
}

func usageParts(r *Record) []usagePart {
	metered := len(r.AttemptLog) > 0
	for _, a := range r.AttemptLog {
		if a.Usage == nil {
			metered = false
		}
	}
	if metered {
		out := make([]usagePart, 0, len(r.AttemptLog))
		for _, a := range r.AttemptLog {
			out = append(out, usagePart{provider: a.Provider, model: a.Model, u: *a.Usage, sub: a.Billing == BillingSubscription})
		}
		return out
	}
	model := r.ActualModel
	if model == "" {
		model = r.RequestedModel
	}
	return []usagePart{{provider: r.Provider, model: model, u: r.Usage, sub: r.attemptsOnSubscription()}}
}

// invokedModel reports whether a run reached a model at all. A skip (spend
// cap, usage gate, circuit) never did and is left out of the report.
func invokedModel(r *Record) bool {
	u := r.Usage
	return len(r.AttemptLog) > 0 || r.TotalCostUSD() > 0 || u.InputTokens+u.OutputTokens+u.CacheRead+u.CacheCreate > 0
}

// BuildUsageReport totals every run completed at or after since that invoked a
// model, grouped by "skill", "provider", "model" or "day" (in loc). Grouped by
// provider or model, a cascaded run counts once under each provider or model
// it ran on, with each attempt's own usage; its scorer cost goes to the
// provider and model it finished on. Quota carries the latest subscription
// reading per provider anywhere in the ledger.
func BuildUsageReport(recs []*Record, since time.Time, by string, loc *time.Location) (UsageReport, error) {
	if !validUsageGroup(by) {
		return UsageReport{}, fmt.Errorf("unknown grouping %q (use %s)", by, strings.Join(UsageGroups, ", "))
	}
	if loc == nil {
		loc = time.UTC
	}
	rep := UsageReport{Since: since, By: by}
	rows := map[string]*UsageRow{}
	row := func(key string) *UsageRow {
		if key == "" {
			key = "-"
		}
		if rows[key] == nil {
			rows[key] = &UsageRow{Key: key}
		}
		return rows[key]
	}
	latest := map[string]QuotaReading{}
	for _, r := range recs {
		if r == nil {
			continue
		}
		if r.Quota != nil {
			for p, v := range r.Quota.Providers {
				if q, ok := latest[p]; !ok || r.Quota.At.After(q.At) {
					latest[p] = QuotaReading{Provider: p, Percent: v, At: r.Quota.At, RunID: r.ID}
				}
			}
		}
		if r.CompletedAt == nil || r.CompletedAt.Before(since) || !invokedModel(r) {
			continue
		}
		parts := usageParts(r)
		keyOf := func(p usagePart) string {
			switch by {
			case "provider":
				return p.provider
			case "model":
				return p.model
			case "day":
				return r.CompletedAt.In(loc).Format("2006-01-02")
			}
			return r.Skill
		}
		counted := map[string]bool{}
		for _, p := range parts {
			k := keyOf(p)
			g := row(k)
			if !counted[g.Key] {
				counted[g.Key] = true
				g.Runs++
			}
			addUsage(g, p)
		}
		if r.ScoreUsage != nil {
			row(keyOf(parts[len(parts)-1])).ScorerUSD += r.ScoreUsage.CostUSD
		}
		rep.Total.Runs++
		for _, p := range parts {
			addUsage(&rep.Total, p)
		}
		if r.ScoreUsage != nil {
			rep.Total.ScorerUSD += r.ScoreUsage.CostUSD
		}
		rep.BilledUSD += r.BilledCostUSD()
	}
	for _, g := range rows {
		finishRow(g)
		rep.Rows = append(rep.Rows, *g)
	}
	rep.Total.Key = "TOTAL"
	finishRow(&rep.Total)
	sort.Slice(rep.Rows, func(i, j int) bool {
		a, b := rep.Rows[i], rep.Rows[j]
		if by == "day" {
			return a.Key < b.Key
		}
		if ca, cb := a.CostUSD+a.ScorerUSD, b.CostUSD+b.ScorerUSD; ca != cb {
			return ca > cb
		}
		return a.Key < b.Key
	})
	for _, q := range latest {
		rep.Quota = append(rep.Quota, q)
	}
	sort.Slice(rep.Quota, func(i, j int) bool { return rep.Quota[i].Provider < rep.Quota[j].Provider })
	return rep, nil
}

func validUsageGroup(by string) bool {
	for _, g := range UsageGroups {
		if g == by {
			return true
		}
	}
	return false
}

func addUsage(g *UsageRow, p usagePart) {
	u := p.u
	if p.sub {
		g.SubscriptionUSD += u.CostUSD
	}
	g.InputTokens += u.InputTokens
	g.OutputTokens += u.OutputTokens
	g.CacheRead += u.CacheRead
	g.CacheCreate += u.CacheCreate
	g.CostUSD += u.CostUSD
	if u.Estimated {
		g.EstimatedUSD += u.CostUSD
	}
}

func finishRow(g *UsageRow) {
	u := Usage{InputTokens: g.InputTokens, CacheRead: g.CacheRead, CacheCreate: g.CacheCreate}
	g.CacheHitPct, _ = u.CacheHitPct()
	if g.CostUSD > 0 {
		g.EstimatedPct = g.EstimatedUSD * 100 / g.CostUSD
		g.SubscriptionPct = g.SubscriptionUSD * 100 / g.CostUSD
	}
}

// Text renders the report as an aligned table with a totals row, the combined
// spend, and the latest subscription reading per provider.
func (r UsageReport) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "usage since %s, by %s\n\n", r.Since.Format("2006-01-02 15:04 MST"), r.By)
	if len(r.Rows) == 0 {
		b.WriteString("no runs invoked a model in this window\n")
	} else {
		width := len(r.By)
		for _, g := range r.Rows {
			width = max(width, len(g.Key))
		}
		width = min(max(width, 5), 40)
		line := func(g UsageRow) {
			hit := "-"
			if g.InputTokens+g.CacheRead+g.CacheCreate > 0 {
				hit = fmt.Sprintf("%.0f%%", g.CacheHitPct)
			}
			est, sub := "-", "-"
			if g.CostUSD > 0 {
				est = fmt.Sprintf("%.0f%%", g.EstimatedPct)
				sub = fmt.Sprintf("%.0f%%", g.SubscriptionPct)
			}
			fmt.Fprintf(&b, "%-*s %5d %8s %8s %8s %8s %5s %10s %5s %5s %9s\n", width, clip(g.Key, width), g.Runs,
				usage.FormatTokens(g.InputTokens), usage.FormatTokens(g.OutputTokens),
				usage.FormatTokens(g.CacheRead), usage.FormatTokens(g.CacheCreate), hit,
				fmt.Sprintf("$%.4f", g.CostUSD), est, sub, fmt.Sprintf("$%.4f", g.ScorerUSD))
		}
		fmt.Fprintf(&b, "%-*s %5s %8s %8s %8s %8s %5s %10s %5s %5s %9s\n", width, strings.ToUpper(r.By), "RUNS", "IN", "OUT", "CACHE_R", "CACHE_W", "HIT", "COST", "EST", "SUB", "SCORER")
		for _, g := range r.Rows {
			line(g)
		}
		line(r.Total)
		fmt.Fprintf(&b, "\nspend (runs + scorer): $%.4f at list price, $%.4f of it billed to API keys (SUB is the share run on a subscription, priced at list price but not billed; EST the share Aeon Next priced itself)\n", r.Total.CostUSD+r.Total.ScorerUSD, r.BilledUSD)
	}
	if len(r.Quota) > 0 {
		b.WriteString("\nsubscription used (latest reading):\n")
		for _, q := range r.Quota {
			fmt.Fprintf(&b, "  %-20s %3.0f%%  %s\n", q.Provider, q.Percent, q.At.UTC().Format("2006-01-02 15:04 UTC"))
		}
	}
	return b.String()
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
