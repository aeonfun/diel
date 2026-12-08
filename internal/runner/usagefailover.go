package runner

import (
	"fmt"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/providerpause"
)

func runUsage(cfg *config.File, deps Deps) *auth.UsageSnap {
	if deps.Usage != nil {
		return deps.Usage
	}
	if deps.UsageProbe != nil {
		u := deps.UsageProbe(cfg)
		return &u
	}
	if isFake(deps.OMP) {
		return nil
	}
	u := auth.PeakUsage(cfg)
	return &u
}

func usageEligible(cfg *config.File, provider string, snap auth.UsageSnap) bool {
	own := snap.For(provider)
	return own.Known && own.Percent < float64(cfg.Cascade.UsageThresholdPercent)
}

// The reasons a run moves to another provider before it starts, by plan:
// the preferred one is at its usage threshold, or its usage cannot be read.
const (
	reasonUsageThreshold = "usage_threshold"
	reasonUsageUnknown   = "usage_unknown"
)

// plannedSwitch reports whether a fallback reason is a planned usage switch
// rather than a failure. Such a run is a normal run, not a warning.
func plannedSwitch(reason string) bool {
	return reason == reasonUsageThreshold || reason == reasonUsageUnknown
}

func hasLogin(cfg *config.File, deps Deps, provider string) bool {
	if deps.HasLogin != nil {
		return deps.HasLogin(provider)
	}
	if deps.OMP == nil || isFake(deps.OMP) {
		return false
	}
	return auth.HasLogin(cfg, provider)
}

func disabledLogin(cfg *config.File, deps Deps, provider string) string {
	if deps.DisabledLogin != nil {
		return deps.DisabledLogin(provider)
	}
	if deps.HasLogin != nil || deps.OMP == nil || isFake(deps.OMP) {
		return ""
	}
	return auth.DisabledLogin(cfg, provider)
}

// usageProvider picks the provider a usage-routed run starts on. A provider
// with a reading below the threshold wins, in cascade order. A provider whose
// quota cannot be read is never treated as 0% used, but when it has a login
// (an env key or a seeded vault credential) it is a last resort, tried only
// after every readable provider is at its threshold or paused: a fallback
// whose usage endpoint gives no reading must not leave the instance dark
// while the readable plan is spent. The reactive cascade still pauses it on
// a real rate limit.
func usageProvider(cfg *config.File, current, model, tier string, snap *auth.UsageSnap, deps Deps, now time.Time) (string, string, string) {
	threshold := cfg.Cascade.UsageThresholdPercent
	current = auth.CanonicalProvider(current)
	order := append([]string{current}, cascadeOrder(cfg, current)...)
	seen := map[string]bool{}
	var skipped []string
	var blind []string
	reason := reasonUsageThreshold
	for _, provider := range order {
		provider = auth.CanonicalProvider(provider)
		if provider == "" || provider == "auto" || seen[provider] {
			continue
		}
		seen[provider] = true
		if pause, paused := providerpause.Check(cfg.WorkspaceDir, provider, now); paused {
			if pause.Reason == providerpause.SubscriptionExhausted && snap != nil && usageEligible(cfg, provider, *snap) {
				providerRecovered(cfg.WorkspaceDir, provider, now)
			} else {
				skipped = append(skipped, provider+" paused")
				continue
			}
		}
		if snap == nil || !snap.For(provider).Known {
			if provider == current {
				reason = reasonUsageUnknown
			}
			if hasLogin(cfg, deps, provider) {
				blind = append(blind, provider)
				skipped = append(skipped, provider+" quota unknown (logged in, tried last)")
			} else if cause := disabledLogin(cfg, deps, provider); cause != "" {
				skipped = append(skipped, provider+" quota unknown (login disabled by omp, re-export it: "+cause+")")
			} else {
				skipped = append(skipped, provider+" quota unknown")
			}
			continue
		}
		own := snap.For(provider)
		if own.Percent >= float64(threshold) {
			skipped = append(skipped, fmt.Sprintf("%s %.1f%% used", provider, own.Percent))
			continue
		}
		selector := model
		if provider != current {
			selector = pickSelector(deps, cfg, provider, tier)
			if selector == "" {
				skipped = append(skipped, provider+" model unavailable")
				continue
			}
		}
		return provider, selector, reason
	}
	for _, provider := range blind {
		selector := model
		if provider != current {
			selector = pickSelector(deps, cfg, provider, tier)
			if selector == "" {
				skipped = append(skipped, provider+" model unavailable")
				continue
			}
		}
		return provider, selector, reasonUsageUnknown
	}
	return "", "", fmt.Sprintf("usage gate: no provider below %d%% used with readable quota or a login (%s)", threshold, strings.Join(skipped, "; "))
}
