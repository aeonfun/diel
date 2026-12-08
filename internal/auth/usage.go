package auth

import (
	"encoding/json"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
)

type UsageSnap struct {
	Provider string
	Percent  float64
	Known    bool
	// ByProvider is each provider's own peak used percent, from the same
	// reading. Provider/Percent above is the highest of them.
	ByProvider map[string]float64
}

func parsePeakUsageSince(raw []byte, since time.Time) UsageSnap {
	var payload struct {
		Reports []struct {
			Provider  string `json:"provider"`
			FetchedAt int64  `json:"fetchedAt"`
			Limits    []struct {
				Amount struct {
					UsedFraction *float64 `json:"usedFraction"`
					Used         *float64 `json:"used"`
					Limit        *float64 `json:"limit"`
				} `json:"amount"`
			} `json:"limits"`
		} `json:"reports"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return UsageSnap{}
	}
	snap := UsageSnap{}
	for _, r := range payload.Reports {
		if !since.IsZero() && r.FetchedAt < since.UnixMilli() {
			continue
		}
		for _, lim := range r.Limits {
			// An entry counts only when it carries a usable reading: a
			// usedFraction, or used against a positive limit. One with neither
			// says nothing about headroom; reading it as 0% would wave a run
			// past the gate, so it is skipped and, if nothing else is usable,
			// the snapshot stays unknown and OverTarget is conservative.
			a := lim.Amount
			var pct float64
			switch {
			case a.UsedFraction != nil && (*a.UsedFraction > 0 || a.Used == nil || a.Limit == nil || *a.Limit <= 0):
				pct = *a.UsedFraction * 100
			case a.Used != nil && a.Limit != nil && *a.Limit > 0:
				pct = (*a.Used / *a.Limit) * 100
			default:
				continue
			}
			if prev, ok := snap.ByProvider[r.Provider]; !ok || pct > prev {
				if snap.ByProvider == nil {
					snap.ByProvider = map[string]float64{}
				}
				snap.ByProvider[r.Provider] = pct
			}
			if !snap.Known || pct > snap.Percent {
				snap.Known = true
				snap.Percent = pct
				snap.Provider = r.Provider
			}
		}
	}
	return snap
}

// For narrows the reading to one provider's own peak, named after it. A
// reading with no per-provider breakdown is returned as is, and "auto" keeps
// the overall peak. When the breakdown has no entry for provider, nothing is
// known about its headroom and the result is unknown.
func (s UsageSnap) For(provider string) UsageSnap {
	p := CanonicalProvider(provider)
	if p == "auto" || len(s.ByProvider) == 0 {
		return s
	}
	out := UsageSnap{Provider: p}
	for name, pct := range s.ByProvider {
		if CanonicalProvider(name) != p {
			continue
		}
		if !out.Known || pct > out.Percent {
			out.Known = true
			out.Percent = pct
		}
	}
	if out.Known {
		out.ByProvider = map[string]float64{p: out.Percent}
	}
	return out
}

func PeakUsage(cfg *config.File) UsageSnap {
	var since time.Time
	fresh := true
	if cfg != nil && cfg.Cascade.UsageThresholdPercent > 0 {
		since = time.Now().Add(-time.Second)
		_, err := runOMP(cfg, "usage", "invalidate")
		fresh = err == nil
	}
	raw, _ := runOMP(cfg, "usage", "--json")
	var snap UsageSnap
	if fresh {
		snap = parsePeakUsageSince(raw, since)
	}
	fillDurableUsage(cfg, &snap)
	return snap
}

// RenewalWindow is how close to a subscription's renewal the usage target
// stops applying and only the reserve is kept.
const RenewalWindow = 72 * time.Hour

func OverTarget(snap UsageSnap, sub config.Subscription, now time.Time) bool {
	if !snap.Known {
		// Usage could not be discovered. A configured, usage-capped subscription
		// must not be assumed to have unlimited headroom (spec section 4): be
		// conservative and gate the run unless the operator opted into spending
		// on unverified usage. A setup with no subscription (pay-as-you-go API
		// key) has no cap to respect, so it proceeds.
		return sub.Configured() && !sub.AllowUnknownUsage
	}
	target, reserve := sub.Limits()
	if config.NearRenewal(sub, now, RenewalWindow) {
		// Near renewal, unused allowance would expire, so relax the usage target
		// and let low-risk work spend down toward the cap. Still respect the
		// reserve (spec section 4): never spend into the last reserve% of
		// allowance.
		return (100 - snap.Percent) < float64(reserve)
	}
	if snap.Percent >= float64(target) {
		return true
	}
	return (100 - snap.Percent) < float64(reserve)
}
