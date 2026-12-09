package tui

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/envelope"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/pack"
	"github.com/aeonfun/aeon-next/internal/registry"
	"github.com/aeonfun/aeon-next/internal/retrieval"
	"github.com/aeonfun/aeon-next/internal/runner"
	"github.com/aeonfun/aeon-next/internal/skill"
	"github.com/charmbracelet/lipgloss"
)

// skLabelW is the gold-label column width shared by the skill and envelope
// detail lines, wide enough for the longest label ("Delegate actions").
const skLabelW = 18

// loadSkillDetail resolves one skill by name and renders every resolved
// manifest+instance field. It is a pure read: skill.Load only reads the skill
// dir, so it never writes files or dirties git.
func loadSkillDetail(cfg *config.File, name string) string {
	sk, err := skResolve(cfg, name)
	if err != nil {
		return errStyle.Render(fmt.Sprintf("skill %q: %v", name, err))
	}
	var b strings.Builder
	b.WriteString(titleStyle.Render(sk.Name))
	b.WriteString("\n\n")
	lines := []struct{ k, v string }{
		{"Dir", sk.Dir},
		{"Enabled", skBool(sk.Enabled)},
		{"Schedule", sk.Schedule},
		{"Runtime", sk.Runtime},
		{"Role", sk.Role},
		{"Risk", sk.Risk},
		{"Model", sk.Model},
		{"Write scope", sk.WriteScope},
		{"Feedback mode", sk.FeedbackMode},
		{"Review mode", sk.ReviewMode},
		{"Approval", sk.Approval},
		// The resolved struct field is OnMissed (from on_missed_run in the manifest).
		{"On missed run", sk.OnMissed},
		{"On", strings.Join(sk.On, ", ")},
		{"When", sk.When},
		{"Variants", fmt.Sprintf("%d", sk.Variants)},
		{"Capabilities", strings.Join(sk.Capabilities, ", ")},
		{"Tools", strings.Join(sk.Tools, ", ")},
		{"Requires", strings.Join(sk.Requires, ", ")},
		{"Secrets", strings.Join(sk.Secrets, ", ")},
		{"Min score", fmt.Sprintf("%d", sk.MinScore)},
		{"Timeout (min)", fmt.Sprintf("%d", sk.TimeoutMinutes)},
		{"Allow downgrade", skBool(sk.AllowDowngrade)},
	}
	for _, ln := range lines {
		b.WriteString(kv(ln.k, ln.v, skLabelW))
		b.WriteString("\n")
	}
	return b.String()
}

// loadEnvelope renders a skill's effective permissions: the context envelope
// omp would build for a run. envelope.Build is a pure function over config and
// the resolved skill (it only stats soul files), so this writes nothing.
func loadEnvelope(cfg *config.File, name string) string {
	sk, err := skResolve(cfg, name)
	if err != nil {
		return errStyle.Render(fmt.Sprintf("skill %q: %v", name, err))
	}
	// "tui" is the run id label and runner.Executor() reports local vs actions;
	// neither triggers a run - Build only assembles the envelope data.
	env := envelope.Build(cfg, sk, "tui", runner.Executor())
	var b strings.Builder
	b.WriteString(titleStyle.Render("envelope: " + sk.Name))
	b.WriteString("\n\n")
	b.WriteString(kv("Runtime", env.Runtime, skLabelW) + "\n")
	b.WriteString(kv("Executor", env.Executor, skLabelW) + "\n")
	b.WriteString(kv("Write scope", env.WriteScope, skLabelW) + "\n")
	b.WriteString(kv("Role", env.Role, skLabelW) + "\n")
	b.WriteString(kv("Risk", env.Risk, skLabelW) + "\n")
	b.WriteString("\n")
	b.WriteString(kv("Capabilities", strings.Join(env.Capabilities, ", "), skLabelW) + "\n")
	b.WriteString(kv("Granted", strings.Join(env.Granted, ", "), skLabelW) + "\n")
	// Missing grants degrade the run (the skill runs without those actions), so
	// draw them in the error tone when present to make the gap obvious.
	if len(env.MissingGrants) > 0 {
		b.WriteString(skKVErr("Missing grants", strings.Join(env.MissingGrants, ", "), skLabelW) + "\n")
	} else {
		b.WriteString(kv("Missing grants", "", skLabelW) + "\n")
	}
	b.WriteString(kv("Available tools", strings.Join(env.AvailableTools, ", "), skLabelW) + "\n")
	b.WriteString(kv("Channels", strings.Join(env.Channels, ", "), skLabelW) + "\n")
	b.WriteString(kv("Read paths", strings.Join(env.ReadPaths, ", "), skLabelW) + "\n")
	b.WriteString(kv("Write paths", strings.Join(env.WritePaths, ", "), skLabelW) + "\n")
	b.WriteString(kv("Delegate skills", strings.Join(env.DelegateSkills, ", "), skLabelW) + "\n")
	b.WriteString(kv("Delegate actions", strings.Join(env.DelegateActions, ", "), skLabelW) + "\n")
	return b.String()
}

// loadResources renders the unified capability/registry table. It mirrors the
// read-only gathering in cli.cmdResources - ledger records, cron state, enabled
// skills, and the pack lockfile - all of which only read files. It self-renders
// (rather than returning registry.Table) so each row's health can carry the
// brand color the rest of the overlays use.
func loadResources(cfg *config.File) string {
	if cfg == nil {
		return errStyle.Render("no config loaded")
	}
	store := ledger.New(cfg.WorkspaceDir)
	recs, _ := store.List()
	cron, _ := store.LoadCron()
	var skills []registry.SkillRef
	if list, err := skill.List(cfg.WorkspaceDir, cfg); err == nil {
		for _, s := range list {
			if !s.Enabled {
				continue
			}
			skills = append(skills, registry.SkillRef{Name: s.Name, Detail: strings.TrimSpace(s.WriteScope + " " + s.Model)})
		}
	}
	var packs []registry.PackRef
	if lock, err := pack.LoadLock(cfg.WorkspaceDir); err == nil {
		for _, p := range lock.Packs {
			packs = append(packs, registry.PackRef{Name: p.Name, Version: p.Version, Commit: p.Commit, Verified: p.Verified})
		}
	}
	retrievalDocs := 0
	if idx, err := retrieval.Index(retrieval.DefaultRoots(cfg.WorkspaceDir)...); err == nil {
		retrievalDocs = idx.Len()
	}
	rs := registry.Build(registry.Inputs{
		Cfg:           cfg,
		Skills:        skills,
		Records:       recs,
		Cron:          cron,
		Packs:         packs,
		LookPath:      exec.LookPath,
		HasCred:       skHasCred(cfg),
		AutoProvider:  skAutoProvider(cfg),
		RetrievalDocs: retrievalDocs,
	})

	var b strings.Builder
	b.WriteString(titleStyle.Render("resources"))
	b.WriteString("\n\n")
	b.WriteString(labelStyle.Render(fmt.Sprintf("%-9s %-16s %-20s %-8s %s", "KIND", "NAME", "HEALTH", "RATING", "DETAIL")))
	b.WriteString("\n")
	for _, r := range rs {
		kind := inkStyle.Render(fmt.Sprintf("%-9s", truncate(r.Kind, 9)))
		nm := inkStyle.Render(fmt.Sprintf("%-16s", truncate(r.Name, 16)))
		health := skHealthStyle(r.Health).Render(fmt.Sprintf("%-20s", truncate(string(r.Health), 20)))
		rating := inkStyle.Render(fmt.Sprintf("%-8s", skRating(r.Rating)))
		detail := inkStyle.Render(r.Detail)
		b.WriteString(kind + " " + nm + " " + health + " " + rating + " " + detail + "\n")
	}
	// Provider health here reflects only environment credentials (durable token,
	// seeded OAuth blob, or API key). The cmdResources auth.HasAuth fallback - the
	// omp subscription-vault check - is skipped because it shells out to `omp
	// usage`, a live call the overlay goroutine must never make. A subscription-only
	// provider therefore shows approval-pending here rather than available.
	b.WriteString("\n")
	b.WriteString(dimStyle.Render("provider health = env credentials only; omp subscription-vault check skipped (no live omp)"))
	return b.String()
}

// skResolve loads a single skill by dir name via the same path a run uses
// (skill.Load with the instance overrides), guarding a nil config.
func skResolve(cfg *config.File, name string) (*skill.Skill, error) {
	if cfg == nil {
		return nil, fmt.Errorf("no config loaded")
	}
	return skill.Load(cfg.WorkspaceDir, name, cfg.Skill(name))
}

// skBool renders a bool as the plain words the detail lines use.
func skBool(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

// skKVErr is kv with the value drawn in the error tone, used so missing grants
// stand out from the muted ink of every other field. It mirrors kv's padding
// rather than redefining it.
func skKVErr(label, value string, w int) string {
	if strings.TrimSpace(value) == "" {
		value = "-"
	}
	pad := w - len([]rune(label))
	if pad < 1 {
		pad = 1
	}
	return labelStyle.Render(label) + strings.Repeat(" ", pad) + errStyle.Render(value)
}

// skHealthStyle maps a resource health to the brand tone: gold for available,
// red for unavailable/deprecated, dim for the pending/rate-limited middle.
func skHealthStyle(h registry.Health) lipgloss.Style {
	switch h {
	case registry.Available:
		return okStyle
	case registry.Unavailable, registry.Deprecated:
		return errStyle
	default:
		return dimStyle
	}
}

// skRating formats a rolling reliability score, or "-" when nothing has scored
// the resource (mirrors registry's own ratingStr).
func skRating(r *float64) string {
	if r == nil {
		return "-"
	}
	return fmt.Sprintf("%.1f", *r)
}

// modelSummary is what /model prints: the provider runs use and the model
// each tier resolves to (the same rows as /resources, read without running
// omp), then how to switch.
func modelSummary(cfg *config.File) []string {
	if cfg == nil {
		return []string{"no config loaded"}
	}
	p := auth.CanonicalProvider(cfg.OMP.Provider)
	head := "provider " + p
	if p == "auto" {
		if a := skAutoProvider(cfg); a != "" {
			head = "provider auto: " + a + " (the login this machine has)"
		} else {
			head = "provider auto: no login found here"
		}
	}
	if len(cfg.Cascade.Order) > 0 {
		head += "; fallbacks " + strings.Join(cfg.Cascade.Order, ", ")
	}
	out := []string{head}
	for _, r := range registry.Build(registry.Inputs{Cfg: cfg, HasCred: skHasCred(cfg), AutoProvider: skAutoProvider(cfg)}) {
		if r.Kind == "model" {
			out = append(out, fmt.Sprintf("  %-9s %s (%s)", r.Name, r.Detail, r.Health))
		}
	}
	return append(out,
		"switch for good: set [omp] provider or [models] top/standard/small/scorer in aeon.toml (or ask here to change them)",
		"switch one run: /run <skill> --model provider/model")
}

// skAutoProvider is the provider [omp] provider = "auto" resolves to, read
// without running omp (auth.AutoProviderLocal), so unset tiers show the
// defaults a run takes, as `aeon resources` does, instead of "unresolved".
func skAutoProvider(cfg *config.File) string {
	if cfg == nil {
		return ""
	}
	if p := auth.CanonicalProvider(cfg.OMP.Provider); p != "" && p != "auto" {
		return ""
	}
	return auth.AutoProviderLocal(cfg)
}

// skHasCred is the read-only credential check for the resource view. It mirrors
// cli.providerCredentialed's environment probes (durable OAuth token, seeded
// OAuth blob, a key omp reads for the provider) but omits its auth.HasAuth
// fallback, which shells out to `omp usage` (a live call).
func skHasCred(cfg *config.File) func(string) bool {
	return func(provider string) bool {
		p := auth.CanonicalProvider(provider)
		if k := auth.DurableTokenEnv(p); k != "" && os.Getenv(k) != "" {
			return true
		}
		if k := auth.OAuthEnvKey(p); k != "" && os.Getenv(k) != "" {
			return true
		}
		if len(omp.ProvidersWithCreds([]string{p}, nil)) > 0 {
			return true
		}
		return false
	}
}
