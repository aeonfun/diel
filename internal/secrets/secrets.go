// Package secrets works out which secrets an instance needs (from its enabled
// skills, channels, model login and engine settings), where each one is set
// (this machine, the GitHub repo, the workflow), and moves values from this
// machine to the repo. GitHub never returns a secret's value, so sync only
// goes one way: local to GitHub.
package secrets

import (
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/diel/internal/auth"
	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/gitpub"
	"github.com/aeonfun/diel/internal/omp"
	"github.com/aeonfun/diel/internal/skill"
)

// Kinds of need.
const (
	KindSkill   = "skill"
	KindChannel = "channel"
	KindLogin   = "login"
	KindEngine  = "engine"
)

// Gates: what must hold before a skill's secret reaches its run.
const (
	GatePlain      = "plain"
	GateRepository = "repository"
	GateModel      = omp.ModelCredentialCap
)

// Runtimes.
const (
	Local   = "local"
	Actions = "actions"
)

// Item is one secret the instance needs.
type Item struct {
	// Name is the env name the engine or a skill reads.
	Name string `json:"name"`
	// Secret is the repo secret it is stored under on GitHub. It differs from
	// Name for a model login (CLAUDE_CODE_OAUTH_TOKEN becomes
	// ANTHROPIC_OAUTH_TOKEN in the workflow).
	Secret string `json:"secret"`
	// Alt are other repo secrets the workflow falls back on for it.
	Alt      []string `json:"alt,omitempty"`
	Optional bool     `json:"optional"`
	Kind     string   `json:"kind"`
	// Skills are the enabled skills that declare it (KindSkill).
	Skills []string `json:"skills,omitempty"`
	Gate   string   `json:"gate"`
	// Local and Actions say where a run needs it: a skill or delivery runs
	// there and the gate lets the secret through.
	Local   bool `json:"local"`
	Actions bool `json:"actions"`
	// Withheld lists the runtimes where a declaring skill runs but the gate
	// (a repository or model_credentials grant) is not met, so the run never
	// gets it there.
	Withheld []string `json:"withheld,omitempty"`
	Note     string   `json:"note,omitempty"`
}

// By is a short "needed by" label.
func (it Item) By() string {
	switch it.Kind {
	case KindSkill:
		return strings.Join(it.Skills, ",")
	default:
		if it.Note != "" {
			return it.Kind + " (" + it.Note + ")"
		}
		return it.Kind
	}
}

// SecretNames is every repo secret that satisfies it: Secret, then Alt.
func (it Item) SecretNames() []string {
	return append([]string{it.Secret}, it.Alt...)
}

// githubTokenNames are the GitHub token env names a skill lists to get a
// token. On Actions GH_TOKEN and GITHUB_TOKEN are github.token, which only
// reads this repo, so a granted skill that lists one (or GH_GLOBAL) is listed
// as needing GH_GLOBAL for work on other repos, mapped from CrossRepoSecret,
// never from the operator's GH_GLOBAL.
var githubTokenNames = map[string]bool{"GH_TOKEN": true, "GITHUB_TOKEN": true, "GH_GLOBAL": true}

// ApprovalBotSecret is the Telegram bot the prs job sends approval cards for
// the pull requests it opens with and reads Approve/Reject taps from. Only
// the prs job maps it: the run job's TELEGRAM_BOT_TOKEN can notify, never
// produce an approval that merges.
const ApprovalBotSecret = "DIEL_APPROVAL_BOT_TOKEN"

// channelKeys are the secrets each channel delivers with.
var channelKeys = map[string][]struct {
	name     string
	optional bool
}{
	"telegram": {{"TELEGRAM_BOT_TOKEN", false}, {"TELEGRAM_CHAT_ID", false}, {"TELEGRAM_APPROVER_IDS", true}, {"TELEGRAM_MESSAGE_THREAD_ID", true}},
	"slack":    {{"SLACK_WEBHOOK_URL", false}},
}

// dispatcherKeys are what the outbound dispatcher sends approved drafts with
// ([security] outbound = "approve"): name and note.
var dispatcherKeys = [][2]string{
	{OutboundKeyName, "outbound dispatcher: signs and checks every decision (required)"},
	{"GH_GLOBAL", "outbound dispatcher: PVR sends"},
	{"RESEND_API_KEY", "outbound dispatcher: email sends"},
	{"RESEND_FROM", "outbound dispatcher: email sender"},
	{"RESEND_REPLY_TO", "outbound dispatcher: email reply-to"},
	{"DIEL_OUTBOUND_BOT_TOKEN", "outbound dispatcher: a second Telegram bot for the cards, held by the dispatch job only (optional)"},
}

// OutboundKeyName is the decision signing key of [security] outbound =
// "approve" (outbound.KeyEnv): mapped only in the workflow's dispatch job,
// and locally kept in daemon.env.
const OutboundKeyName = "DIEL_OUTBOUND_KEY"

// IsChannelKey reports whether name is a channel credential.
func IsChannelKey(name string) bool {
	for _, keys := range channelKeys {
		for _, k := range keys {
			if k.name == name {
				return true
			}
		}
	}
	return false
}

// Required lists the secrets the instance in workspace needs, sorted by name:
// the secrets its enabled skills declare (with the gate each must pass), the
// keys of its enabled channels, the active provider's login for Actions, the
// GH_GLOBAL PAT when a skill with a repository grant asks for a GitHub token,
// and the engine's own optional keys (source and update tokens, Langfuse).
func Required(cfg *config.File, workspace string) ([]Item, error) {
	list, err := skill.List(workspace, cfg)
	if err != nil {
		return nil, err
	}
	return RequiredFor(cfg, list, gitpub.OriginRepo(workspace), time.Now().UTC()), nil
}

// RequiredFor is Required over an already loaded skill list, with origin the
// repo grants are matched against.
func RequiredFor(cfg *config.File, list []*skill.Skill, origin string, now time.Time) []Item {
	items := map[string]*Item{}
	get := func(name, kind string) *Item {
		it := items[name]
		if it == nil {
			it = &Item{Name: name, Secret: name, Kind: kind, Gate: GatePlain, Optional: true}
			items[name] = it
		}
		return it
	}
	anyLocal, anyActions := false, false
	for _, s := range list {
		if !s.Enabled {
			continue
		}
		runtimes := skillRuntimes(s.Runtime)
		anyLocal = anyLocal || slices.Contains(runtimes, Local)
		anyActions = anyActions || slices.Contains(runtimes, Actions)
		seen := map[string]bool{}
		for _, d := range s.Secrets {
			name, optional := skill.ParseSecret(d)
			// A reserved env name (PATH, RUNNER_*, DIEL_*, ...) is never a
			// skill's secret: mapped into the Run skill step it would override
			// the runner's or the engine's own value (#516).
			if !skill.ValidSecretName(name) || IsChannelKey(name) || omp.ReservedEnvName(name) || seen[name] {
				continue
			}
			seen[name] = true
			gate := GatePlain
			switch {
			case omp.GrantGated(name):
				gate = GateRepository
			case omp.ModelCredential(name):
				gate = GateModel
			}
			for _, rt := range runtimes {
				ok := gateOpen(cfg, s, gate, name, rt, origin, now)
				if githubTokenNames[name] && (rt == Actions || name != "GH_GLOBAL") {
					// Locally the CLI fills GH_TOKEN from `gh auth token`; on
					// Actions it is github.token. Neither is a repo secret.
					if rt != Actions || (!ok && name != "GH_GLOBAL") {
						continue
					}
					g := get("GH_GLOBAL", KindSkill)
					g.Secret = CrossRepoSecret
					g.Gate = GateRepository
					g.Skills = appendNew(g.Skills, s.Name)
					g.Note = "PAT for other repos, refused if it can push to this one; github.token only reads this one"
					if ok {
						g.Actions = true
					} else {
						g.Withheld = appendNew(g.Withheld, rt)
					}
					continue
				}
				it := get(name, KindSkill)
				it.Gate = gate
				it.Skills = appendNew(it.Skills, s.Name)
				if !optional {
					it.Optional = false
				}
				if !ok {
					it.Withheld = appendNew(it.Withheld, rt)
					continue
				}
				if rt == Local {
					it.Local = true
				} else {
					it.Actions = true
				}
			}
		}
	}
	if !cfg.OutboundOn() {
		// No skill run gets an outbound key under off or approve (the runner
		// withholds them), so none belongs in the Run skill step. Under
		// approve the dispatcher's own keys are engine keys instead: the
		// workflow maps them only in its dispatch job.
		for _, it := range items {
			if it.Kind != KindSkill {
				continue
			}
			if it.Actions && omp.OutboundKey(it.Name, true) {
				it.Actions, it.Withheld = false, appendNew(it.Withheld, Actions)
			}
			if it.Local && omp.OutboundKey(it.Name, false) {
				it.Local, it.Withheld = false, appendNew(it.Withheld, Local)
			}
		}
	}
	if cfg.OutboundApprove() {
		for _, k := range dispatcherKeys {
			it := get(k[0], KindEngine)
			it.Secret = k[0]
			it.Kind, it.Gate, it.Optional, it.Note = KindEngine, GatePlain, k[0] != OutboundKeyName, k[1]
			it.Withheld = nil
			it.Local, it.Actions = anyLocal, anyActions
		}
	}
	for _, ch := range []struct {
		name string
		on   bool
	}{{"telegram", cfg.Channels.Telegram.Enabled}, {"slack", cfg.Channels.Slack.Enabled}} {
		if !ch.on {
			continue
		}
		for _, k := range channelKeys[ch.name] {
			it := get(k.name, KindChannel)
			it.Optional = k.optional
			it.Local, it.Actions = anyLocal, anyActions
			it.Note = ch.name
		}
	}
	if anyActions {
		if it := loginItem(cfg); it != nil {
			if cur := items[it.Name]; cur != nil {
				// A skill also lists the login's env name: the engine's
				// login wins, the skill's grant still decides its own run.
				cur.Kind, cur.Secret, cur.Alt, cur.Note = it.Kind, it.Secret, it.Alt, it.Note
				cur.Optional = false
				cur.Actions = true
			} else {
				items[it.Name] = it
			}
		}
		// Each [cascade] provider is a login a run on Actions falls back on:
		// listed, optional (the cascade skips one that is not there), so a
		// missing fallback shows before a run needs it.
		for _, c := range cfg.Cascade.Order {
			it := loginItemFor(auth.CanonicalProvider(c))
			if it == nil || items[it.Name] != nil {
				continue
			}
			it.Optional = true
			items[it.Name] = it
		}
		if src := strings.TrimSpace(cfg.Actions.SourceRepo); src != "" && !strings.EqualFold(src, origin) {
			// The workflow checks out the engine source repo with it, so it
			// reads src, not origin. Required once src is known to be
			// private (ApplySourceVisibility).
			it := get(SourceToken, KindEngine)
			it.Alt = slices.Clone(SourceFallbacks)
			it.Actions = true
			it.Note = "read engine source " + src + " if private"
		}
		it := get("DIEL_UPDATE_TOKEN", KindEngine)
		it.Actions = true
		it.Note = "update PRs"
		if cfg.Maintenance.AllowPRs && cfg.Channels.Telegram.Enabled {
			it := get(ApprovalBotSecret, KindEngine)
			it.Actions = true
			it.Note = "prs job: a second Telegram bot whose Approve taps merge the pull requests it opens; without it they merge on GitHub"
		}
	}
	if (anyLocal || anyActions) && (cfg.Telemetry.Langfuse.Enabled == nil || *cfg.Telemetry.Langfuse.Enabled) {
		for _, k := range []string{"DIEL_LANGFUSE_PUBLIC_KEY", "DIEL_LANGFUSE_SECRET_KEY"} {
			it := get(k, KindEngine)
			it.Local, it.Actions = anyLocal, anyActions
			it.Note = "langfuse"
		}
	}
	out := make([]Item, 0, len(items))
	for _, it := range items {
		sort.Strings(it.Skills)
		sort.Strings(it.Withheld)
		out = append(out, *it)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

// loginItem is the Actions login of the active provider: its durable token
// secret (CLAUDE_CODE_OAUTH_TOKEN, DIEL_TOKEN_<P>) when it has one, with
// its API key as the fallback, else its API key.
func loginItem(cfg *config.File) *Item {
	p := auth.CanonicalProvider(cfg.OMP.Provider)
	if p == "auto" {
		p = "anthropic"
		for _, c := range cfg.Cascade.Order {
			if c := auth.CanonicalProvider(c); c != "" && c != "auto" {
				p = c
				break
			}
		}
	}
	return loginItemFor(p)
}

// seededLogins are the providers whose whole vault login the workflow seeds
// from DIEL_OAUTH_<P> (`diel auth push-secret`), an alternative to the durable
// token secret.
var seededLogins = map[string]bool{"openai-codex": true}

// loginItemFor is the Actions login item of provider p, or nil for "auto", ""
// or a provider with no env credential.
func loginItemFor(p string) *Item {
	if p == "" || p == "auto" {
		return nil
	}
	keys := omp.ProviderEnvKeys(p)
	if env := auth.DurableTokenEnv(p); env != "" {
		it := &Item{Name: env, Secret: auth.TokenSecretName(p), Kind: KindLogin, Gate: GatePlain, Actions: true, Note: p}
		if seededLogins[p] {
			it.Alt = append(it.Alt, auth.OAuthEnvKey(p))
		}
		for _, k := range keys {
			if k != env {
				it.Alt = append(it.Alt, k)
			}
		}
		return it
	}
	if len(keys) == 0 {
		return nil
	}
	return &Item{Name: keys[0], Secret: keys[0], Alt: keys[1:], Kind: KindLogin, Gate: GatePlain, Actions: true, Note: p}
}

func skillRuntimes(rt string) []string {
	switch rt {
	case Local:
		return []string{Local}
	case Actions:
		return []string{Actions}
	default:
		return []string{Local, Actions}
	}
}

// gateOpen reports whether a run of s on runtime rt gets a secret behind gate,
// the way the runner decides it.
func gateOpen(cfg *config.File, s *skill.Skill, gate, name, rt, origin string, now time.Time) bool {
	switch gate {
	case GateRepository:
		for _, c := range s.Capabilities {
			if c != "repository_read" && c != "repository_write" {
				continue
			}
			if cfg.FindGrant(config.GrantWant{Cap: c, Runtime: rt, Provider: cfg.OMP.Provider, Target: origin}, now) != "" {
				return true
			}
		}
		return false
	case GateModel:
		for _, p := range omp.ModelCredentialProviders(name) {
			if cfg.FindGrant(config.GrantWant{Cap: omp.ModelCredentialCap, Runtime: rt, Provider: cfg.OMP.Provider, Target: p}, now) != "" {
				return true
			}
		}
		return false
	}
	return true
}

func appendNew(list []string, v string) []string {
	if slices.Contains(list, v) {
		return list
	}
	return append(list, v)
}
