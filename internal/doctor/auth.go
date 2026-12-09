package doctor

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/providerpause"
	"github.com/aeonfun/aeon-next/internal/remedy"
)

// recentRuns is how many of the newest ledger records the provider checks read.
const recentRuns = 30

// authState is what the provider checks read about this machine, gathered once
// so the checks themselves are pure.
type authState struct {
	recs    []*ledger.Record // newest first
	durable map[string]bool  // providers with a durable token in env
	vault   map[string]bool  // providers signed in to the omp vault
	// usageKnown reads whether omp can see subscription usage; called only
	// when the answer matters, since it runs omp.
	usageKnown func() bool
	getenv     func(string) string
	env        remedy.Env
}

// authFindings reports the provider failures that keep scheduled work from
// running, each with what to do: a usage gate that skips every run, recent
// credential, credit and model failures nothing has recovered from, and
// cascade providers with no credential here.
func authFindings(cfg *config.File, now time.Time) []Finding {
	recs, _ := ledger.New(cfg.WorkspaceDir).List()
	st := authState{
		recs:       recs,
		durable:    auth.DurableAuthed(),
		vault:      map[string]bool{},
		usageKnown: func() bool { return auth.PeakUsage(cfg).Known },
		getenv:     os.Getenv,
		env:        remedy.Current(),
	}
	if subs, err := auth.List(cfg); err == nil {
		for _, s := range subs {
			st.vault[auth.CanonicalProvider(s.Provider)] = true
		}
	}
	return authChecks(cfg, now, st)
}

func authChecks(cfg *config.File, now time.Time, st authState) []Finding {
	recs := st.recs
	if len(recs) > recentRuns {
		recs = recs[:recentRuns]
	}
	var out []Finding
	out = append(out, unknownUsageFinding(cfg, recs, st)...)
	out = append(out, recentFailureFindings(cfg, recs, now, st.env)...)
	out = append(out, cascadeCredFindings(cfg, st)...)
	return out
}

// unknownUsageFinding warns when the usage gate skips, or will skip, every
// scheduled run because a configured subscription's usage cannot be read: the
// usual cause is a durable token, which omp has no usage row for.
func unknownUsageFinding(cfg *config.File, recs []*ledger.Record, st authState) []Finding {
	name, sub := primarySubscription(cfg)
	if !sub.Configured() || sub.AllowUnknownUsage {
		return nil
	}
	provider := sub.Provider
	if p := auth.CanonicalProvider(provider); p == "" || p == "auto" {
		for p := range st.durable {
			provider = p
			break
		}
	}
	skipped := 0
	for _, r := range recs {
		if strings.HasPrefix(r.Error, "usage gate: quota undiscoverable") {
			skipped++
		}
	}
	will := len(st.durable) > 0 && st.usageKnown != nil && !st.usageKnown()
	if skipped == 0 && !will {
		return nil
	}
	what := "will skip every scheduled run"
	if skipped > 0 {
		what = fmt.Sprintf("skipped %d of the last %d runs", skipped, len(recs))
	}
	return []Finding{{"warn", "usage gate " + what + ": " + remedy.UnknownUsage(name, provider)}}
}

// primarySubscription is the subscription the usage gate reads, with its
// aeon.toml name.
func primarySubscription(cfg *config.File) (string, config.Subscription) {
	if _, ok := cfg.Subscriptions["primary"]; ok {
		return "primary", cfg.PrimarySubscription()
	}
	names := make([]string, 0, len(cfg.Subscriptions))
	for n := range cfg.Subscriptions {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "primary", config.Subscription{}
	}
	return names[0], cfg.Subscriptions[names[0]]
}

// recentFailureFindings lists each provider failure in the recent runs that
// needs the operator, newest first, unless a later attempt on that provider
// succeeded.
func recentFailureFindings(cfg *config.File, recs []*ledger.Record, now time.Time, env remedy.Env) []Finding {
	recovered := map[string]bool{}
	seen := map[string]bool{}
	var out []Finding
	for _, r := range recs { // newest first
		for i := len(r.AttemptLog) - 1; i >= 0; i-- {
			a := r.AttemptLog[i]
			p := auth.CanonicalProvider(a.Provider)
			if a.Reason == "" {
				recovered[p] = true
				continue
			}
			// A model the operator typed once with --model is not a pin
			// to fix; the run already said so.
			if r.ModelOverride && a.Reason == omp.ClassModelNotFound {
				continue
			}
			key := p + " " + a.Reason
			if recovered[p] || seen[key] || (!remedy.Actionable(a.Reason) && a.Reason != omp.ClassRefusal) {
				continue
			}
			seen[key] = true
			f := remedy.Failure{Class: a.Reason, Provider: p, Model: a.Model}
			if e, ok := providerpause.Check(cfg.WorkspaceDir, p, now); ok {
				f.Until = e.Until
			}
			out = append(out, Finding{"warn", fmt.Sprintf("provider %s failed with %s in run %s (%s): %s",
				p, a.Reason, r.ID, r.CreatedAt.UTC().Format("2006-01-02 15:04 MST"), remedy.For(f, env))})
		}
	}
	return out
}

// cascadeCredFindings warns about each provider in [cascade] order with no
// credential here, which the cascade would only fail on.
func cascadeCredFindings(cfg *config.File, st authState) []Finding {
	var out []Finding
	for _, p := range cfg.Cascade.Order {
		p = auth.CanonicalProvider(p)
		if p == "" || p == "auto" || st.vault[p] || st.durable[p] || len(omp.ProvidersWithCreds([]string{p}, st.getenv)) > 0 {
			continue
		}
		msg := fmt.Sprintf("cascade provider %s has no credential in this environment: %s", p,
			remedy.For(remedy.Failure{Class: omp.ClassAuthMissing, Provider: p}, st.env))
		level := "warn"
		if !st.env.OnActions {
			msg += " (if it is set only as an Actions secret, this machine just cannot see it)"
			if scheduledOnActions(cfg) {
				// The schedule runs on Actions, which has its own secrets.
				level = "note"
			}
		}
		out = append(out, Finding{level, msg})
	}
	return out
}
