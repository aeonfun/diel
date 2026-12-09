// Package registry unifies every runnable resource - provider, model, tool,
// skill, pack - into one view carrying two orthogonal fields (spec section 7):
//
//   - health: can it run now (available | verification-pending |
//     approval-pending | unavailable | deprecated)
//   - rating: how well it runs (rolling reliability from run scores, 0-5)
//
// The axes answer different questions: a provider can be available but low-rated,
// or high-rated but unavailable. Health derives from real checks (a credential
// present, a command on PATH, a completed run, a circuit breaker), never from a
// prompt claim: a discovered-but-unproven resource is verification-pending, not
// available.
package registry

import (
	"fmt"
	"sort"
	"strings"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/health"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

type Health string

const (
	Available           Health = "available"
	VerificationPending Health = "verification-pending"
	ApprovalPending     Health = "approval-pending"
	Unavailable         Health = "unavailable"
	Deprecated          Health = "deprecated"
)

// Resource is one registered thing with its two orthogonal axes.
type Resource struct {
	Kind   string   `json:"kind"`
	Name   string   `json:"name"`
	Health Health   `json:"health"`
	Rating *float64 `json:"rating,omitempty"` // 0-5, nil when nothing has scored it
	Detail string   `json:"detail,omitempty"`
}

// SkillRef is an enabled skill and its display detail, gathered by the caller so
// Build stays a pure function over data.
type SkillRef struct{ Name, Detail string }

// PackRef is an installed pack from the lockfile. Verified is true once the pack
// has passed the §14 lifecycle contract test; only then is it `available`.
type PackRef struct {
	Name, Version, Commit string
	Verified              bool
}

// Inputs are everything Build needs, pre-gathered so it does no I/O itself.
// LookPath and HasCred are the two real-check seams (both may be nil in tests
// that do not exercise tools or providers).
type Inputs struct {
	Cfg      *config.File
	Skills   []SkillRef
	Records  []*ledger.Record
	Cron     map[string]ledger.CronEntry
	Packs    []PackRef
	LookPath func(string) (string, error)
	HasCred  func(provider string) bool
	// AutoProvider is the provider [omp] provider = "auto" resolves to on this
	// machine (auth.AutoProvider), gathered by the caller. Empty leaves an
	// unset tier under auto unresolved.
	AutoProvider string
	// RetrievalDocs is the number of documents the memory-search provider has
	// indexed, gathered by the caller (Build does no I/O). Zero leaves the
	// provider verification-pending; a populated index makes it available.
	RetrievalDocs int
}

// Build assembles the two-axis view across every resource kind.
func Build(in Inputs) []Resource {
	var out []Resource

	// Skills: rating from run scores, health from run history and circuit state.
	rows := map[string]health.Row{}
	for _, r := range health.Rank(in.Records, in.Cron) {
		rows[r.Skill] = r
	}
	circuit := 3
	if in.Cfg != nil && in.Cfg.Scheduler.CircuitFails > 0 {
		circuit = in.Cfg.Scheduler.CircuitFails
	}
	for _, s := range in.Skills {
		h := VerificationPending // enabled but not yet proven by a real run
		var rating *float64
		if row, ok := rows[s.Name]; ok && row.Runs > 0 {
			h = Available
			if row.ScoredRuns > 0 {
				v := row.AvgScore
				rating = &v
			}
		}
		if e, ok := in.Cron[s.Name]; ok && e.ConsecutiveFails >= circuit {
			h = Unavailable // circuit breaker open
		}
		out = append(out, Resource{Kind: "skill", Name: s.Name, Health: h, Rating: rating, Detail: s.Detail})
	}

	// Providers: a configured provider is available only if a credential is reachable.
	for _, p := range providerList(in.Cfg) {
		h := ApprovalPending
		if in.HasCred != nil && in.HasCred(p) {
			h = Available
		}
		out = append(out, Resource{Kind: "provider", Name: p, Health: h})
	}

	// Models: a semantic tier is available only when a concrete model resolves it.
	if in.Cfg != nil {
		for _, m := range []struct{ tier, id string }{
			{"top", in.Cfg.Models.Top}, {"standard", in.Cfg.Models.Standard},
			{"small", in.Cfg.Models.Small}, {"scorer", in.Cfg.Models.Scorer},
		} {
			h, detail := VerificationPending, "auto (unresolved)"
			// An alias ("claude") runs on its canonical provider, whose
			// defaults are the ones a run takes.
			provider := auth.CanonicalProvider(in.Cfg.OMP.Provider)
			if (provider == "" || provider == "auto") && in.AutoProvider != "" {
				provider = auth.CanonicalProvider(in.AutoProvider)
			}
			if m.id != "" {
				h, detail = Available, m.id
			} else if d := config.DefaultModel(provider, m.tier); d != "" {
				// An unset tier runs on the provider's default model.
				h, detail = Available, d+" ("+provider+" default)"
			}
			// A model on a provider with no credential here cannot run: every
			// run on it is refused for the missing login.
			if h == Available && in.HasCred != nil {
				if mp := auth.CanonicalProvider(auth.SelectorProvider(strings.Fields(detail)[0])); mp != "auto" && !in.HasCred(mp) {
					h, detail = ApprovalPending, detail+", no "+mp+" login"
				}
			}
			out = append(out, Resource{Kind: "model", Name: m.tier, Health: h, Detail: detail})
		}
	}

	// Tools: an MCP server is available only if its command is on PATH.
	if in.Cfg != nil {
		for _, s := range in.Cfg.Tools.Servers {
			h := VerificationPending
			if s.Command != "" && in.LookPath != nil {
				if _, err := in.LookPath(s.Command); err == nil {
					h = Available
				} else {
					h = Unavailable
				}
			}
			out = append(out, Resource{Kind: "tool", Name: s.Name, Health: h, Detail: strings.TrimSpace(s.Transport + " " + s.Command)})
		}
	}

	// Packs: verification-pending until they pass the §14 lifecycle contract test;
	// a verified pack is available.
	for _, p := range in.Packs {
		detail := p.Version
		if p.Commit != "" {
			detail = strings.TrimSpace(p.Version + " " + shortSHA(p.Commit))
		}
		h := VerificationPending
		if p.Verified {
			h = Available
		}
		out = append(out, Resource{Kind: "pack", Name: p.Name, Health: h, Detail: detail})
	}

	// Retrieval: the memory-search provider is available once it has indexed at
	// least one document; an empty index is verification-pending (nothing to
	// recall yet, same as an enabled-but-never-run skill).
	{
		h, detail := VerificationPending, "keyword, empty"
		if in.RetrievalDocs > 0 {
			h = Available
			detail = fmt.Sprintf("keyword, %d docs", in.RetrievalDocs)
		}
		out = append(out, Resource{Kind: "retrieval", Name: "memory", Health: h, Detail: detail})
	}

	sort.SliceStable(out, func(i, j int) bool {
		if ki, kj := kindOrder(out[i].Kind), kindOrder(out[j].Kind); ki != kj {
			return ki < kj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func providerList(cfg *config.File) []string {
	if cfg == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		p = auth.CanonicalProvider(p)
		if p == "" || p == "auto" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	add(cfg.OMP.Provider)
	for _, p := range cfg.Cascade.Order {
		add(p)
	}
	return out
}

func kindOrder(kind string) int {
	switch kind {
	case "provider":
		return 0
	case "model":
		return 1
	case "tool":
		return 2
	case "skill":
		return 3
	case "pack":
		return 4
	case "retrieval":
		return 5
	default:
		return 6
	}
}

func shortSHA(sha string) string {
	if len(sha) <= 10 {
		return sha
	}
	return sha[:10]
}

// Table renders the resource view as an aligned plain-text table for the CLI.
func Table(rs []Resource) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%-9s %-16s %-20s %-8s %s\n", "KIND", "NAME", "HEALTH", "RATING", "DETAIL")
	for _, r := range rs {
		fmt.Fprintf(&b, "%-9s %-16s %-20s %-8s %s\n", r.Kind, r.Name, string(r.Health), ratingStr(r.Rating), r.Detail)
	}
	return b.String()
}

func ratingStr(r *float64) string {
	if r == nil {
		return "-"
	}
	return fmt.Sprintf("%.1f", *r)
}
