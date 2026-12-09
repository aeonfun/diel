package doctor

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/pack"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// modelCatalog lists the omp model catalog. A var so tests inject a catalog
// instead of running omp.
var modelCatalog = auth.Models

// autoProviders lists the providers this machine has a login or key for, which
// [omp] provider = "auto" picks from. A var so tests stand in logins.
var autoProviders = func(cfg *config.File) []string {
	set := map[string]bool{}
	if subs, err := auth.List(cfg); err == nil {
		for _, s := range subs {
			set[auth.CanonicalProvider(s.Provider)] = true
		}
	}
	for _, p := range omp.ProvidersWithCreds(omp.ProviderIDs(), nil) {
		set[auth.CanonicalProvider(p)] = true
	}
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// runProviders are the providers a run here can land on: [omp] provider (each
// login when it is "auto") and the [cascade] order.
func runProviders(cfg *config.File) map[string]bool {
	set := map[string]bool{}
	if p := auth.CanonicalProvider(cfg.OMP.Provider); p != "" && p != "auto" {
		set[p] = true
	} else {
		for _, p := range autoProviders(cfg) {
			set[p] = true
		}
	}
	for _, p := range cfg.Cascade.Order {
		set[auth.CanonicalProvider(p)] = true
	}
	return set
}

// cyberAccess reads the codex cyber access programs per model. A var so tests
// inject them instead of reading the host's omp model cache.
var cyberAccess = auth.CyberPrograms

// modelFindings checks every model a run can be asked for against the catalog
// of the omp Aeon Next runs. A missing model is not a clean error: omp v18.6.3
// runs a near match in its place (claude-haiku-5-5 runs as claude-haiku-4-5),
// so a stale pin quietly changes the model, its price and its quality.
func modelFindings(cfg *config.File) []Finding {
	var pins []modelPin
	var skills []*skill.Skill
	for _, t := range []struct{ tier, val string }{
		{"top", cfg.Models.Top},
		{"standard", cfg.Models.Standard},
		{"small", cfg.Models.Small},
		{"scorer", cfg.Models.Scorer},
	} {
		if v := strings.TrimSpace(t.val); v != "" {
			pins = append(pins, modelPin{tier: t.tier, val: v, fix: "[models] " + t.tier})
		}
	}
	if list, err := skill.List(cfg.WorkspaceDir, cfg); err == nil {
		skills = list
		runs := runProviders(cfg)
		for _, s := range list {
			if v := strings.TrimSpace(s.Model); v != "" && !auth.IsTierKeyword(v) {
				pins = append(pins, modelPin{tier: "standard", val: v, fix: "[skills." + s.Name + "] model"})
			}
			for _, p := range sortedKeys(s.ModelHints) {
				// A hint only applies when a run lands on its provider; a pack
				// ships hints for several, and one for a provider this
				// instance never runs on is not a pin that can fail.
				if !runs[auth.CanonicalProvider(p)] {
					continue
				}
				pins = append(pins, modelPin{tier: s.Model, val: s.ModelHints[p], fix: "skills/" + s.Name + "/skill.toml model_hints." + p})
			}
		}
	}
	models, err := modelCatalog(cfg)
	out := checkModels(cfg, pins, models, err)
	out = append(out, cyberFindings(cfg, securitySkills(cfg, skills), models)...)
	recs, _ := ledger.New(cfg.WorkspaceDir).List()
	return append(out, modelSwapFindings(recs, time.Now().UTC())...)
}

// securitySkills are the skills that do security work: those installed from the
// security or crypto pack, and any that scan outside the workspace
// (external_scratch).
func securitySkills(cfg *config.File, list []*skill.Skill) []*skill.Skill {
	fromPack := map[string]bool{}
	if lock, err := pack.LoadLock(cfg.WorkspaceDir); err == nil {
		for _, e := range lock.Packs {
			if e.Name == "security" || e.Name == "crypto" {
				for _, n := range e.Skills {
					fromPack[n] = true
				}
			}
		}
	}
	var out []*skill.Skill
	for _, s := range list {
		if fromPack[s.Name] || s.Manifest.ExternalScratch {
			out = append(out, s)
		}
	}
	return out
}

// cyberFindings warns about a security skill that runs on an openai-codex
// model the account has no codex cyber access program for. Without the
// program (daybreak_blue) codex refuses the skill's work with
// code=cyber_policy, and a skill that asks for it anyway
// (cyber_access_program) is turned down with a 403, so every run fails. The
// default codex top and standard models do not list it.
func cyberFindings(cfg *config.File, list []*skill.Skill, models []auth.Model) []Finding {
	provider := auth.CanonicalProvider(cfg.OMP.Provider)
	type use struct {
		sk  *skill.Skill
		sel string
	}
	var uses []use
	for _, sk := range list {
		if sel := codexSelector(cfg, sk, provider); sel != "" {
			uses = append(uses, use{sk, sel})
		}
	}
	if len(uses) == 0 {
		return nil
	}
	access, err := cyberAccess(cfg)
	if err != nil || len(access) == 0 {
		reason := "the cache lists no codex models"
		if err != nil {
			reason = err.Error()
		}
		return []Finding{{"ok", fmt.Sprintf("codex cyber access of security skills' models not checked (%s); run a codex skill once so omp caches its catalog, then rerun doctor", reason)}}
	}
	var pool []auth.Model
	for _, m := range models {
		if m.Provider == "openai-codex" && slices.Contains(access[m.Selector], auth.CodexAccessProgram) {
			pool = append(pool, m)
		}
	}
	var out []Finding
	for _, u := range uses {
		progs, known := access[u.sel]
		if !known || slices.Contains(progs, auth.CodexAccessProgram) {
			continue
		}
		msg := fmt.Sprintf("skill %s runs on %s, which lists no %s cyber access for this codex account, so codex refuses its security work (code=cyber_policy, or 403 for its cyber_access_program) and every run fails", u.sk.Name, u.sel, auth.CodexAccessProgram)
		sel := u.sk.ModelHints["openai-codex"]
		if !slices.Contains(access[sel], auth.CodexAccessProgram) {
			sel = auth.PickSelector(pool, "openai-codex", u.sk.Model)
		}
		if sel != "" {
			msg += fmt.Sprintf(". Fix: [skills.%s] model = %q", u.sk.Name, sel)
		}
		out = append(out, Finding{"warn", msg})
	}
	return out
}

// codexSelector is the openai-codex model a skill's run asks for, or "" when
// the run does not go to openai-codex or its model is not a pinned or default
// codex id. It follows auth.ResolveRunModel and the runner: a tier runs on its
// [models] pin, else the provider default, and the skill's model hint for that
// provider replaces either.
func codexSelector(cfg *config.File, sk *skill.Skill, provider string) string {
	sel := cfg.ResolveModel(sk.Model)
	if auth.IsTierKeyword(sel) {
		sel = config.DefaultModel(provider, sk.Model)
	}
	sel = sk.HintedModel(auth.SelectorProvider(sel), sel)
	if auth.SelectorProvider(sel) != "openai-codex" {
		return ""
	}
	return sel
}

// modelSwapFindings reports recent runs where omp answered on a different model
// than the explicit one it was given, one line per asked/ran pair.
func modelSwapFindings(recs []*ledger.Record, now time.Time) []Finding {
	type swap struct {
		n    int
		last *ledger.Record
	}
	seen := map[string]*swap{}
	var order []string
	for _, r := range recs {
		if r == nil || r.ModelSwap == "" || now.Sub(r.CreatedAt) > 14*24*time.Hour {
			continue
		}
		sw := seen[r.ModelSwap]
		if sw == nil {
			sw = &swap{}
			seen[r.ModelSwap] = sw
			order = append(order, r.ModelSwap)
		}
		sw.n++
		if sw.last == nil || r.CreatedAt.After(sw.last.CreatedAt) {
			sw.last = r
		}
	}
	sort.Strings(order)
	var out []Finding
	for _, k := range order {
		sw := seen[k]
		out = append(out, Finding{"warn", fmt.Sprintf("%s in %d run(s) in the last 14 days (latest %s). Pin a model the omp catalog lists, or move the omp pin to a release that lists it", k, sw.n, sw.last.ID)})
	}
	return out
}

// modelPin is one configured model: the tier it stands for (for a suggested
// replacement), its value, and the aeon.toml key that sets it.
type modelPin struct {
	tier, val, fix string
}

func checkModels(cfg *config.File, pins []modelPin, models []auth.Model, catalogErr error) []Finding {
	var out []Finding
	provider := auth.CanonicalProvider(cfg.OMP.Provider)
	out = append(out, unpinnedTierFindings(cfg, provider)...)

	if s, w := effectiveScorer(cfg), cfg.ResolveModel("standard"); s != "" && (s == w || s == cfg.ResolveModel("top")) {
		fix := config.DefaultModel(pinProvider(s, provider), "scorer")
		msg := fmt.Sprintf("scorer model %s is also a worker model, so runs are graded by the model that wrote them and its blind spots go unscored", s)
		if fix != "" && fix != s {
			msg += fmt.Sprintf(". Fix: [models] scorer = %q", fix)
		}
		out = append(out, Finding{"warn", msg})
	}

	if catalogErr != nil || len(models) == 0 {
		if len(pins) > 0 {
			reason := "omp listed no models"
			if catalogErr != nil {
				reason = catalogErr.Error()
			}
			out = append(out, Finding{"ok", fmt.Sprintf("model ids not checked against the omp catalog (%s); run `aeon omp setup` and log in, then rerun doctor", reason)})
		}
		return out
	}
	byProvider := map[string]map[string]bool{}
	for _, m := range models {
		p := strings.ToLower(m.Provider)
		if byProvider[p] == nil {
			byProvider[p] = map[string]bool{}
		}
		byProvider[p][m.Selector] = true
	}
	checked := 0
	// Pins on a provider omp lists nothing for (often the same model_hints line
	// in many pack skills) collapse into one finding per provider.
	unlisted := map[string][]modelPin{}
	var unlistedOrder []string
	for _, pin := range pins {
		if !strings.Contains(pin.val, "/") {
			msg := fmt.Sprintf("%s = %q is a bare model id; omp resolves it against whichever provider it picks, so it can run a different model than intended", pin.fix, pin.val)
			if sel := auth.PickSelector(models, provider, pin.val); sel != "" {
				msg += fmt.Sprintf(". Fix: %s = %q", pin.fix, sel)
			} else {
				msg += ". Use a provider-qualified id (provider/model)"
			}
			out = append(out, Finding{"warn", msg})
			continue
		}
		p := auth.SelectorProvider(pin.val)
		if omp.DeclaresProvider(p) {
			continue
		}
		listed, ok := byProvider[p]
		if !ok {
			if unlisted[p] == nil {
				unlistedOrder = append(unlistedOrder, p)
			}
			unlisted[p] = append(unlisted[p], pin)
			continue
		}
		if listed[pin.val] {
			checked++
			continue
		}
		msg := fmt.Sprintf("%s = %q is not in the omp %s catalog for %s; omp runs a near match or fails", pin.fix, pin.val, omp.PinnedVersion, p)
		if pin.val == config.DefaultModel(p, pin.tier) {
			msg += " (it is the current default, newer than the pinned omp; it runs as listed once the omp pin moves)"
		}
		if sel := suggestModel(models, p, pin.tier); sel != "" {
			msg += fmt.Sprintf(". Fix: %s = %q", pin.fix, sel)
		}
		out = append(out, Finding{"warn", msg})
	}
	for _, p := range unlistedOrder {
		ps := unlisted[p]
		what := fmt.Sprintf("%s = %q", ps[0].fix, ps[0].val)
		if len(ps) > 1 {
			keys := make([]string, 0, len(ps))
			for _, pin := range ps {
				k := pin.fix
				if n, ok := strings.CutSuffix(strings.TrimPrefix(k, "skills/"), "/skill.toml model_hints."+p); ok {
					k = n + " model_hints"
				}
				keys = append(keys, k)
			}
			what = fmt.Sprintf("%d pins (%s)", len(ps), strings.Join(keys, ", "))
		}
		out = append(out, Finding{"warn", fmt.Sprintf("%s: omp lists no %s models (not logged in, or not an omp provider id), so the id cannot be checked and a run on it fails. Run `aeon auth login %s`, or pin a provider you are logged in to", what, p, p)})
	}
	if checked > 0 {
		out = append(out, Finding{"ok", fmt.Sprintf("%d model pin(s) found in the omp catalog", checked)})
	}
	return out
}

// unpinnedTierFindings reports the [models] tiers left empty. An empty tier runs
// on config.DefaultModels for the run's provider, which is only predictable when
// [omp] provider names one the table covers.
func unpinnedTierFindings(cfg *config.File, provider string) []Finding {
	var unpinned []string
	for _, t := range []struct{ tier, val string }{
		{"small", cfg.Models.Small},
		{"standard", cfg.Models.Standard},
		{"top", cfg.Models.Top},
	} {
		if strings.TrimSpace(t.val) == "" {
			unpinned = append(unpinned, t.tier)
		}
	}
	if len(unpinned) == 0 {
		return nil
	}
	list := strings.Join(unpinned, ", ")
	if _, ok := config.DefaultModels[provider]; ok {
		var uses []string
		for _, t := range unpinned {
			uses = append(uses, t+"="+config.DefaultModel(provider, t))
		}
		return []Finding{{"ok", fmt.Sprintf("model tiers %s use the %s defaults: %s", list, provider, strings.Join(uses, " "))}}
	}
	example := fmt.Sprintf("standard = %q", config.DefaultModel("anthropic", "standard"))
	if provider == "auto" {
		// With one login or none, auto has nothing to choose between: a run
		// uses the defaults of the provider signed in.
		switch ps := autoProviders(cfg); len(ps) {
		case 0:
			return []Finding{{"ok", "model tiers " + list + " use the defaults of the provider you sign in to ([omp] provider = \"auto\")"}}
		case 1:
			return []Finding{{"ok", "model tiers " + list + " use the " + ps[0] + " defaults, your only login ([omp] provider = \"auto\")"}}
		default:
			return []Finding{{"warn", "model tiers unpinned (" + list + ") with [omp] provider = \"auto\" and logins to " + strings.Join(ps, ", ") + "; which one a run uses can change as logins change. Set [omp] provider to one of them, or pin provider-qualified ids in [models], e.g. " + example}}
		}
	}
	return []Finding{{"warn", "model tiers unpinned (" + list + ") and provider " + provider + " has no default; omp matches a bare tier name loosely and can silently pick a retired default or return empty text. Pin provider-qualified ids in [models], e.g. " + example + "."}}
}

// effectiveScorer is the scorer pin a run uses: [models].scorer, else
// [models].small, else "" (the provider default, never a worker pin).
func effectiveScorer(cfg *config.File) string {
	if s := cfg.ResolveModel("scorer"); !auth.IsTierKeyword(s) {
		return s
	}
	return ""
}

func pinProvider(sel, fallback string) string {
	if p := auth.SelectorProvider(sel); p != "" {
		return p
	}
	return fallback
}

// suggestModel is the replacement doctor prints for a pin the catalog lacks:
// the provider's default for the tier when the catalog lists it, else the
// closest catalog match for the tier.
func suggestModel(models []auth.Model, provider, tier string) string {
	if d := auth.DefaultFor(models, provider, tier); d != "" {
		return d
	}
	return auth.PickSelector(models, provider, tier)
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
