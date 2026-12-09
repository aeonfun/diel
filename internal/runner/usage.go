package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/pricing"
	"github.com/aeonfun/aeon-next/internal/providerpause"
	"github.com/aeonfun/aeon-next/internal/scope"
	"github.com/aeonfun/aeon-next/internal/score"
	"github.com/aeonfun/aeon-next/internal/usage"
)

// attemptUsage prices one omp attempt at the model it ran on. A cost omp
// reported is kept as is; otherwise pricing.Apply estimates it. A failed
// attempt with no usage reported is charged the fixed unknown-usage amount only
// when it actually ran: it started a turn or produced output, and the provider
// did not refuse it (a rate limit, exhausted quota, an unavailable provider or
// a rejected credential). Otherwise it spent nothing and costs 0, so a provider
// that is down does not trip the daily cap.
func attemptUsage(model string, res omp.Result, err error) *usage.Usage {
	u := res.Usage
	if err != nil && u.Unknown && u.CostUSD == 0 && (!ranATurn(res) || refusedBeforeWork(omp.Classify(err))) {
		u.CostUSD, u.Estimated, u.PricedAs = 0, false, ""
		return &u
	}
	p := pricing.Apply(model, u)
	return &p
}

// stoppedUsage is attemptUsage for an attempt the operator or host stopped
// (ctx cancelled). One stopped before the model answered anything (no text, no
// tool call, at most the first turn started, no metered cost) with usage omp
// never reported is recorded as unknown usage costing 0, not the fixed
// fallback: a Ctrl-X a second into a run spent next to nothing, and a flat $1
// for it inflated aeon usage and the TUI spend. A stopped attempt that did real
// work keeps the conservative fallback.
func stoppedUsage(model string, res omp.Result, err error, stopped bool) *usage.Usage {
	u := attemptUsage(model, res, err)
	if stopped && u.PricedAs == pricing.FallbackRun && !answered(res) {
		u.CostUSD, u.Estimated, u.PricedAs = 0, false, ""
	}
	return u
}

// answered reports whether an attempt got anything back from the model.
func answered(res omp.Result) bool {
	m := res.Metered
	return m.ToolCalls > 0 || m.Turns > 1 || m.CostUSD > 0 || strings.TrimSpace(res.Text) != ""
}

// ranATurn reports whether an attempt got as far as the model: its live meter
// or its stream saw a turn_start, or it produced any text.
func ranATurn(res omp.Result) bool {
	if res.Metered.Turns > 0 || strings.TrimSpace(res.Text) != "" {
		return true
	}
	return bytes.Contains(res.RawJSONL, []byte(`"turn_start"`))
}

// refusedBeforeWork reports whether a failure class means the provider turned
// the request away rather than running it: any class in the rate-limit, quota,
// unavailable or auth family (a missing model and a dead key included).
func refusedBeforeWork(class string) bool {
	switch omp.Family(class) {
	case omp.ClassRateLimited, omp.ClassQuotaExceeded, omp.ClassUnavailable, omp.ClassAuth:
		return true
	}
	return false
}

// attemptsUsage totals every attempt the run made, across cascade fallbacks and
// variants, so a failed attempt's tokens reach the ledger and the spend cap
// instead of only the last attempt's. A run with no metered attempt keeps
// unknown usage.
func attemptsUsage(log []ledger.Attempt) usage.Usage {
	parts := make([]usage.Usage, 0, len(log))
	for _, a := range log {
		if a.Usage != nil {
			parts = append(parts, *a.Usage)
		}
	}
	return usage.Sum(parts)
}

// billingFor is how provider p's credential here pays, as a run attempt
// records it (ledger.Attempt.Billing): a subscription when its durable OAuth
// token is set, or it has no API key at all (a vault login), else an API key.
// "" for "auto", where omp picks the provider and its credential.
//
// A model that names omp's own openai, google or minimax provider (openai/...)
// pays with that provider's API key (OPENAI_API_KEY, GEMINI_API_KEY,
// MINIMAX_API_KEY), which the run gets (providersFor), so it is checked on the
// raw id before the alias maps it to the subscription login of that vendor.
func billingFor(p string, getenv func(string) string) string {
	for _, k := range omp.SelectorEnvKeys(p) {
		if strings.TrimSpace(getenv(k)) != "" {
			return ledger.BillingAPIKey
		}
	}
	p = auth.CanonicalProvider(p)
	if p == "" || p == "auto" {
		return ""
	}
	durable := auth.DurableTokenEnv(p)
	if durable != "" && strings.TrimSpace(getenv(durable)) != "" {
		return ledger.BillingSubscription
	}
	keys := 0
	for _, k := range omp.ProviderEnvKeys(p) {
		if k == durable {
			continue
		}
		keys++
		if strings.TrimSpace(getenv(k)) != "" {
			return ledger.BillingAPIKey
		}
	}
	if keys == 0 || durable != "" {
		// No API key to pay with: the run went through the vault login.
		return ledger.BillingSubscription
	}
	return ledger.BillingAPIKey
}

// addScoreUsage prices one scorer call at its model and adds it to the run's
// score_usage, kept apart from the run's own usage so a run's cost and its
// grading cost can be told apart, while SpendSince still counts both. A scorer
// call that failed before it reached the model (omp rejected its flags, no
// credential, the provider turned it away) costs 0 like any other attempt that
// never ran (attemptUsage), not the fixed unknown-usage fallback, so it does not
// trip daily_cost_cap_usd.
func addScoreUsage(rec *ledger.Record, model string, rep score.Report) {
	res := omp.Result{Usage: rep.Usage}
	if rep.Call != nil {
		res.RawJSONL = rep.Call.Raw
	}
	var err error
	if rep.Error != "" {
		err = errors.New(rep.Error)
	}
	p := *attemptUsage(model, res, err)
	if rec.ScoreUsage != nil {
		p = usage.Sum([]usage.Usage{*rec.ScoreUsage, p})
	}
	rec.ScoreUsage = &p
}

// startProvider is the provider an unattended run's first attempt goes to:
// its own, unless that one is paused and the cascade moves the run on, the
// same choice invokeOMP makes before its first attempt.
func startProvider(cfg *config.File, provider, tier string, deps Deps, now time.Time) string {
	cur := auth.CanonicalProvider(provider)
	if cur == "auto" {
		return cur
	}
	e, ok := providerpause.Check(cfg.WorkspaceDir, cur, now)
	if !ok || !cfg.Cascade.Allows(e.Reason) {
		return cur
	}
	if next, _ := nextCascade(cfg, cascadeOrder(cfg, provider), map[string]bool{cur: true}, deps, tier); next != "" {
		return next
	}
	return cur
}

// usageGateTarget is the provider whose usage gates a run starting on provider,
// and the subscription whose target and reserve apply. A run left on "auto"
// is gated on the subscription's provider when it names one, else on the
// busiest provider. A subscription for another provider does not cap this one,
// so its limits do not apply (the zero Subscription keeps the defaults and lets
// an unknown reading through).
func usageGateTarget(cfg *config.File, provider string) (string, config.Subscription) {
	p := auth.CanonicalProvider(provider)
	primary := cfg.PrimarySubscription()
	if p == "auto" {
		return auth.CanonicalProvider(primary.Provider), primary
	}
	names := make([]string, 0, len(cfg.Subscriptions))
	for n := range cfg.Subscriptions {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if sub := cfg.Subscriptions[n]; auth.CanonicalProvider(sub.Provider) == p {
			return p, sub
		}
	}
	if strings.TrimSpace(primary.Provider) == "" {
		return p, primary
	}
	return p, config.Subscription{}
}

// quotaOf is the snapshot of subscription usage to keep on the record, or nil
// when the reading was unknown.
func quotaOf(snap auth.UsageSnap, at time.Time) *ledger.Quota {
	if !snap.Known {
		return nil
	}
	q := &ledger.Quota{At: at.UTC(), Providers: map[string]float64{}}
	for p, v := range snap.ByProvider {
		q.Providers[p] = v
	}
	if len(q.Providers) == 0 {
		name := snap.Provider
		if name == "" {
			name = "subscription"
		}
		q.Providers[name] = snap.Percent
	}
	return q
}

// turnLog collects the per-turn breakdown of every attempt a run makes, so the
// run dir's turns.json covers a cascade's failed attempts and every variant,
// not just the last stream.
type turnLog struct {
	turns []usage.Turn
}

// add records one attempt's turns, pricing any turn omp reported no cost for at
// the model omp says answered it, else the attempt's model. A nil log does
// nothing.
func (l *turnLog) add(attempt int, model string, raw []byte) {
	if l == nil {
		return
	}
	for _, t := range omp.Turns(raw) {
		t.Attempt = attempt
		if t.Model == "" {
			t.Model = model
		}
		if t.CostUSD == 0 {
			p := pricing.Apply(t.Model, t.Usage())
			t.CostUSD, t.Estimated = p.CostUSD, p.Estimated
		}
		l.turns = append(l.turns, t)
	}
}

// write saves the collected turns to .aeon/<run-id>/turns.json, where
// `aeon trace --report` reads them. The run dir is gitignored and
// scope-skipped, so the file is written without following a link a skill could
// have left at that name. Nothing is written for a run with no turns.
func (l *turnLog) write(workspace, runID string) {
	if l == nil || len(l.turns) == 0 {
		return
	}
	raw, err := json.Marshal(l.turns)
	if err != nil {
		return
	}
	_, _ = scope.WriteFileNoFollow(workspace, filepath.Join(".aeon", runID, "turns.json"), append(raw, '\n'))
}

// withUsageFooter appends the footer line to a channel message body: the run's
// usage, then the instance name, so two instances posting to one chat can be
// told apart, unless [channels] show_usage turns those off; then the run's
// warning (runWarning), which is always shown.
func withUsageFooter(cfg *config.File, rec *ledger.Record, body string) string {
	f := footerLine(cfg, rec)
	if f == "" {
		return body
	}
	return strings.TrimRight(body, "\n") + "\n\n" + f
}

// footerLine is the footer text withUsageFooter appends, "" when there is none.
func footerLine(cfg *config.File, rec *ledger.Record) string {
	var parts []string
	if cfg.Channels.UsageFooter() {
		if f := usageFooter(rec); f != "" {
			parts = append(parts, f)
		}
		if name := instanceName(cfg.WorkspaceDir); name != "" {
			parts = append(parts, "🏷️ "+name)
		}
	}
	if w := runWarning(rec); w != "" {
		parts = append(parts, w)
	}
	return strings.Join(parts, " · ")
}

// runWarning says why a finished run is a Warn: it ran on another provider
// after a failure, or capabilities were stripped. It sits in the footer rather
// than the title, so the message still opens with the result.
func runWarning(rec *ledger.Record) string {
	var parts []string
	if rec.FallbackReason != "" && !plannedSwitch(rec.FallbackReason) {
		parts = append(parts, fmt.Sprintf("ran on %s after %s", rec.Provider, rec.FallbackReason))
	}
	if len(rec.StrippedCaps) > 0 {
		parts = append(parts, "stripped "+strings.Join(rec.StrippedCaps, ", "))
	}
	if len(parts) == 0 {
		return ""
	}
	return "⚠️ " + strings.Join(parts, "; ")
}

// withInstance adds the instance name to an approval card's or an alert's
// title, so one sent to a chat several instances share says which one needs
// the operator.
func withInstance(cfg *config.File, title string) string {
	if name := instanceName(cfg.WorkspaceDir); name != "" {
		return title + " · " + name
	}
	return title
}

// instanceName names this instance in channel messages: the repository name
// of its origin, else the workspace directory's name.
func instanceName(workspace string) string {
	if r := strings.TrimSpace(gitpub.OriginRepo(workspace)); r != "" {
		r = strings.TrimSuffix(r[strings.LastIndex(r, "/")+1:], ".git")
		if r != "" {
			return r
		}
	}
	if workspace == "" {
		return ""
	}
	return filepath.Base(filepath.Clean(workspace))
}

// scorerRendered is the channel render the scorer grades for a delivered run:
// the same render of the result without the usage footer. The footer is for the
// operator only, so it is in what was sent (and in notify.json) but never in
// what score reads. A channel the notifier rendered nothing for stays empty.
func scorerRendered(d channels.Delivery, title, body string, sev channels.Severity) channels.Delivery {
	sev = sev.Normalize()
	if d.Telegram != "" {
		d.Telegram = channels.RenderTelegram(title, body, sev)
	}
	if d.Slack != "" {
		d.Slack = channels.RenderSlack(title, body, sev)
	}
	return d
}

// runQuota is the used percent of the subscription the run spent, from the
// reading the usage gate kept on the record: the run's own provider's entry,
// not the busiest provider in the profile (a codex run at 2% must not read as
// anthropic's 91%). A reading with no per-provider breakdown (quotaOf keys it
// "subscription") is shown as is; one that breaks providers down but has no
// entry for the run's provider says nothing about it and is left out.
func runQuota(rec *ledger.Record) (float64, bool) {
	q := rec.Quota
	if q == nil || len(q.Providers) == 0 {
		return 0, false
	}
	p := auth.CanonicalProvider(rec.Provider)
	if p == "auto" {
		_, pct, ok := q.Peak()
		return pct, ok
	}
	pct, ok := 0.0, false
	for name, v := range q.Providers {
		if auth.CanonicalProvider(name) == p && (!ok || v > pct) {
			pct, ok = v, true
		}
	}
	if ok {
		return pct, true
	}
	if v, unattributed := q.Providers["subscription"]; unattributed && len(q.Providers) == 1 {
		return v, true
	}
	return 0, false
}

// goodCachePct is the cache hit at or above which the footer leaves out token
// counts: a well-cached run's tokens are noise next to its cost.
const goodCachePct = 90

// usageFooter is the one-line usage summary appended to a run's channel
// message, e.g. "📥 12.3k · 📤 1.1k · ♻️ 64% · 💵 $0.08 est · ⏳ sub 41%": tokens
// in and out, the cache hit, the cost and the subscription used. "in" counts
// every prompt token, cache reads included. Tokens and the cache hit are shown
// only when the cache hit is under goodCachePct (or unknown), the one case
// they say something. A part with nothing known behind it is left out; a run
// with nothing known at all has no footer.
func usageFooter(rec *ledger.Record) string {
	u := rec.Usage
	var parts []string
	if !u.Unknown && u.Prompt()+u.OutputTokens > 0 {
		pct, ok := u.CacheHitPct()
		ok = ok && u.CacheRead > 0
		if !ok || pct < goodCachePct {
			parts = append(parts, "📥 "+usage.FormatTokens(u.Prompt()), "📤 "+usage.FormatTokens(u.OutputTokens))
			if ok {
				parts = append(parts, fmt.Sprintf("♻️ %.0f%%", pct))
			}
		}
	}
	if u.CostUSD > 0 {
		cost := fmt.Sprintf("$%.2f", u.CostUSD)
		if u.CostUSD < 0.01 {
			cost = fmt.Sprintf("$%.4f", u.CostUSD)
		}
		switch {
		case rec.OnSubscription():
			// Nobody was charged this: it is what the tokens cost at list price.
			cost += " list (sub)"
		case u.Estimated:
			cost += " est"
		}
		parts = append(parts, "💵 "+cost)
	}
	if pct, ok := runQuota(rec); ok {
		parts = append(parts, fmt.Sprintf("⏳ sub %.0f%%", pct))
	}
	return strings.Join(parts, " · ")
}
