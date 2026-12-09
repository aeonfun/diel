// Package remedy turns a classified provider failure into the one thing the
// operator should do about it. The run, the ledger, `aeon doctor` and the
// operator alert all read the same text, so the advice cannot drift between
// them.
//
// The advice is subscription first: a used-up or rejected subscription is
// fixed by signing in again, waiting for the window, or adding another
// subscription provider, never by switching to a paid API key. OpenRouter is
// named only for its own failures.
package remedy

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// Failure is one failed attempt on one provider.
type Failure struct {
	Class    string // an omp.Classify class
	Provider string
	Model    string    // the model the attempt asked for
	Until    time.Time // when the provider's pause ends; zero when it is not paused
	// AccessProgram is the codex cyber access program the attempt asked for
	// (skill.toml cyber_access_program), "" when none was sent.
	AccessProgram string
	// ModelFlag is set when the model came from `aeon run --model`, a one-off
	// flag, not a [models] or skill pin.
	ModelFlag bool
}

// Env is where the run happened, which decides how a credential is replaced.
type Env struct {
	OnActions bool
	Repo      string // owner/name of the Actions repo, "" when unknown
	Getenv    func(string) string
}

// Current is the environment of this process.
func Current() Env {
	return Env{
		OnActions: os.Getenv("GITHUB_ACTIONS") == "true",
		Repo:      os.Getenv("GITHUB_REPOSITORY"),
		Getenv:    os.Getenv,
	}
}

func (e Env) getenv(k string) string {
	if e.Getenv == nil {
		return ""
	}
	return strings.TrimSpace(e.Getenv(k))
}

func (e Env) repo() string {
	if e.Repo != "" {
		return e.Repo
	}
	return "<owner/name>"
}

// Actionable reports whether a failure of class needs the operator, or at
// least their attention: it does not clear up on the next tick by itself.
func Actionable(class string) bool {
	switch class {
	case omp.ClassAuthInvalid, omp.ClassAuthMissing, omp.ClassSubscriptionExhausted,
		omp.ClassCreditsExhausted, omp.ClassQuotaExceeded, omp.ClassModelNotFound:
		return true
	}
	return false
}

const stamp = "2006-01-02 15:04 MST"

// For is what to do about one failure, or "" when there is nothing to do (a
// timeout, or an error that is the skill's own).
func For(f Failure, env Env) string {
	p := auth.CanonicalProvider(f.Provider)
	if (p == "" || p == "auto") && Actionable(f.Class) && f.Class != omp.ClassModelNotFound {
		return fmt.Sprintf("omp picked the provider itself ([omp] provider = auto), so Aeon Next cannot tell which one hit %s or pause it: name the provider in [omp] provider and the fallbacks in [cascade].order", f.Class)
	}
	if p == "" || p == "auto" {
		p = "the provider"
	}
	until := ""
	if !f.Until.IsZero() {
		until = " until " + f.Until.UTC().Format(stamp)
	}
	switch f.Class {
	case omp.ClassAuthInvalid:
		if keyInUse(p, env) {
			return fmt.Sprintf("%s rejected %s (expired, revoked or mistyped): create a new key and %s%s",
				p, keyEnv(p), storeKey(keyEnv(p), env), unpause(p, f.Until))
		}
		if d := durableInUse(p, env); d != "" {
			// `aeon auth login` cannot fix a token the environment hands omp:
			// it keeps winning over any new login until it is replaced.
			return fmt.Sprintf("%s rejected the token in %s (expired, revoked or mistyped): %s%s", p, d, replaceToken(p, d), unpause(p, f.Until))
		}
		return fmt.Sprintf("%s rejected its login (expired or revoked): %s%s", p, signIn(p, env), unpause(p, f.Until))
	case omp.ClassAuthMissing:
		if subscription(p) {
			return fmt.Sprintf("no %s login here: %s, or remove %s from [cascade].order%s", p, signIn(p, env), p, unpause(p, f.Until))
		}
		add := "set " + keyEnv(p)
		if env.OnActions {
			add = fmt.Sprintf("add the %s repo secret and map it in .github/workflows/aeon.yml", keyEnv(p))
		}
		return fmt.Sprintf("no %s credential here: %s, or remove %s from [cascade].order%s", p, add, p, unpause(p, f.Until))
	case omp.ClassSubscriptionExhausted:
		return fmt.Sprintf("the %s subscription is used up%s; runs on it resume by themselves then. To keep work moving meanwhile, lower the load (fewer or less frequent skills) or add another subscription provider to [cascade].order", p, until)
	case omp.ClassCreditsExhausted:
		switch {
		case p == "openrouter":
			return fmt.Sprintf("OpenRouter is out of credit or the key hit its spend limit: top up at https://openrouter.ai/settings/credits or raise the key limit at https://openrouter.ai/settings/keys%s", unpause(p, f.Until))
		case p == "anthropic" && keyInUse(p, env):
			return fmt.Sprintf("the Anthropic API account is out of credit: run on the Claude subscription instead (%s), or top up the API account%s", signIn(p, env), unpause(p, f.Until))
		case subscription(p):
			return fmt.Sprintf("the %s plan is out of credit: renew or upgrade the plan, or remove %s from [cascade].order%s", p, p, unpause(p, f.Until))
		}
		return fmt.Sprintf("%s is out of credit or over its spend limit: top up the %s account, or remove %s from [cascade].order%s", p, p, p, unpause(p, f.Until))
	case omp.ClassQuotaExceeded:
		return fmt.Sprintf("the %s quota is used up%s; runs on it resume by themselves then. If it keeps happening, lower the load or add another subscription provider to [cascade].order", p, until)
	case omp.ClassRateLimited:
		return fmt.Sprintf("%s is rate limited%s; runs on it resume by themselves", p, until)
	case omp.ClassUnavailable:
		return fmt.Sprintf("%s is down or overloaded; the next tick tries again", p)
	case omp.ClassModelNotFound:
		model := "the requested model"
		if f.Model != "" {
			model = f.Model
		}
		if f.ModelFlag {
			return fmt.Sprintf("%s does not serve %s (retired or mistyped): check the id given to --model; it is a one-off flag, so no pin in aeon.toml needs changing", p, model)
		}
		return fmt.Sprintf("%s does not serve %s (retired or mistyped): repin [models] (or the skill's model) to a current id; `aeon doctor` checks the pins", p, model)
	case omp.ClassRefusal:
		if p == "openai-codex" && f.AccessProgram != "" {
			// The program rode on the request (omp.WriteAccessProgramExtension),
			// so "set access_programs.cyber", which the Codex refusal text
			// suggests, is not the fix. Either Codex does not open the program
			// to this model and account (403 "Daybreak isn't available"), or its
			// cyber filter still declined the content under it (code=cyber_policy).
			model := "its model"
			if f.Model != "" {
				model = f.Model
			}
			return fmt.Sprintf("openai-codex refused the work although the request carried the %s cyber access program on %s, so the program is not missing: Codex either does not open it to this model and account, or still limits this content under it. Point the skill's skill.toml model_hints.openai-codex at another codex model with %s access, or narrow the target or the skill's brief", f.AccessProgram, model, f.AccessProgram)
		}
		return fmt.Sprintf("%s refused the work under its usage policy (a safety filter, not an outage; %s is not paused): narrow the target or the skill's brief, or add another provider to [cascade].order and \"refusal\" to [cascade] on so it gets a turn", p, p)
	}
	return ""
}

// AllFailed is what to do when every provider the run tried failed: each
// attempt with its own remedy, in the order they ran.
func AllFailed(fs []Failure, env Env) string {
	parts := make([]string, 0, len(fs))
	for i, f := range fs {
		r := For(f, env)
		if r == "" {
			r = "no fix to suggest; see the run trace"
		}
		parts = append(parts, fmt.Sprintf("%d) %s %s: %s", i+1, auth.CanonicalProvider(f.Provider), f.Class, r))
	}
	return "every provider failed: " + strings.Join(parts, "; ")
}

// UnknownUsage is what to do when a configured subscription's usage cannot be
// read, so the usage gate skips every scheduled run.
func UnknownUsage(sub, provider string) string {
	login := "`aeon auth login`"
	if p := auth.CanonicalProvider(provider); p != "" && p != "auto" {
		login = "`aeon auth login " + p + "`"
	}
	return fmt.Sprintf("usage for [subscriptions.%s] cannot be read (a durable token has no usage row in the omp vault), so the usage gate skips every scheduled run: set allow_unknown_usage = true under [subscriptions.%s], or sign in with %s so omp can read usage", sub, sub, login)
}

// NotSignedIn starts the reason a run that no provider can reach is refused.
const NotSignedIn = "not signed in to any model provider"

// NoCredentials is what to do when no provider can be reached at all: locally
// a sign-in, on Actions the subscription token secret the workflow maps.
func NoCredentials(env Env) string {
	if !env.OnActions {
		return "run `aeon auth login` to sign in (Claude Pro/Max, ChatGPT, Grok and more), or set a provider API key such as ANTHROPIC_API_KEY"
	}
	return fmt.Sprintf("no provider secret reached this runner: on your machine run `aeon auth token anthropic --repo %s` to store the %s secret (it runs `claude setup-token`), or add another provider's secret and map it in .github/workflows/aeon.yml", env.repo(), auth.TokenSecretName("anthropic"))
}

// NoCredentialsFor is NoCredentials for an instance whose [omp] provider is
// provider: a named API-key provider (openrouter) needs its key, not a Claude
// sign-in, and a named subscription its own login. "auto" and an unknown id
// keep the general advice.
func NoCredentialsFor(provider string, env Env) string {
	p := auth.CanonicalProvider(provider)
	if p == "auto" || !auth.KnownProvider(p) {
		return NoCredentials(env)
	}
	if subscription(p) {
		return signIn(p, env)
	}
	k := keyEnv(p)
	if env.OnActions {
		return fmt.Sprintf("no %s key reached this runner: add the %s repo secret (`aeon secrets set %s`) and map it in .github/workflows/aeon.yml", p, k, k)
	}
	return fmt.Sprintf("[omp] provider = %q needs %s: export it, or keep it for this instance with `aeon secrets set %s --store daemon` (reads the key on stdin)", p, k, k)
}

// SignInStep is the first-run step that gives an instance on provider a
// credential: the command and what it does.
func SignInStep(provider string) (cmd, why string) {
	p := auth.CanonicalProvider(provider)
	if p == "auto" || !auth.KnownProvider(p) {
		return "aeon auth login", "sign in to Claude, ChatGPT, Grok..."
	}
	if subscription(p) {
		return "aeon auth login " + p, "sign in to " + p
	}
	k := keyEnv(p)
	return "aeon secrets set " + k + " --store daemon", "paste your " + p + " API key (or export " + k + ")"
}

// signIn is how to replace a subscription login: locally a fresh sign-in, on
// Actions a durable token (or a re-exported vault login) pushed as the secret
// the workflow maps.
func signIn(p string, env Env) string {
	if !env.OnActions {
		return fmt.Sprintf("run `aeon auth login %s` to sign in again", p)
	}
	if auth.DurableTokenEnv(p) != "" {
		s := fmt.Sprintf("on your machine run `aeon auth token %s --repo %s` to mint a fresh durable token into the %s secret", p, env.repo(), auth.TokenSecretName(p))
		if p == "anthropic" {
			s += " (it runs `claude setup-token`)"
		}
		return s
	}
	// A vault login (AEON_OAUTH_<P>) is not mapped or seeded by the
	// workflow, so a pushed copy would never reach the run: point at a durable
	// token, which the workflow does map.
	return fmt.Sprintf("%s signs in only through the omp vault, which a runner does not keep: on your machine run `aeon auth token anthropic --repo %s` to store a durable %s token (it runs `claude setup-token`) and put a provider with a durable token first in [cascade].order, or run this skill locally", p, env.repo(), auth.TokenSecretName("anthropic"))
}

// durableInUse is the env var that handed p's durable token to this local
// run, or "" (none set, or a runner, where signIn already names the token
// secret). CLAUDE_CODE_OAUTH_TOKEN is named when it is where the token came
// from, since auth.MapClaudeCodeToken copies it to ANTHROPIC_OAUTH_TOKEN.
func durableInUse(p string, env Env) string {
	d := auth.DurableTokenEnv(p)
	if env.OnActions || d == "" || env.getenv(d) == "" {
		return ""
	}
	if p == "anthropic" && env.getenv(auth.ClaudeCodeTokenEnv) == env.getenv(d) {
		return auth.ClaudeCodeTokenEnv
	}
	return d
}

// replaceToken says how to replace a rejected durable token held in name.
func replaceToken(p, name string) string {
	mint := "mint a new one"
	if p == "anthropic" {
		mint = "mint a new one with `claude setup-token`"
	}
	return fmt.Sprintf("%s and put it in %s (export it, or `aeon secrets set %s --store daemon`), or unset %s and run `aeon auth login %s`", mint, name, name, name, p)
}

func storeKey(name string, env Env) string {
	if env.OnActions {
		return fmt.Sprintf("update the %s repo secret (`gh secret set %s --repo %s`)", name, name, env.repo())
	}
	return "set it in " + name
}

// unpause names the pause a credential or credit failure left and how to lift
// it once fixed, so the operator does not wait it out.
func unpause(p string, until time.Time) string {
	if until.IsZero() {
		return ""
	}
	return fmt.Sprintf(". %s is paused until %s; after the fix run `aeon provider unpause %s` to retry now", p, until.UTC().Format(stamp), p)
}

// subscription reports whether p is signed in with a login (a vault grant or a
// durable token) rather than only an API key.
func subscription(p string) bool {
	return auth.DurableTokenEnv(p) != "" || len(omp.ProviderEnvKeys(p)) == 0
}

// keyEnv is the env var holding p's API key.
func keyEnv(p string) string {
	durable := auth.DurableTokenEnv(p)
	for _, k := range omp.ProviderEnvKeys(p) {
		if k != durable {
			return k
		}
	}
	return strings.ToUpper(strings.ReplaceAll(p, "-", "_")) + "_API_KEY"
}

// keyInUse reports whether the credential p used is an API key: p has no
// login, or its API key is set and its durable token is not.
func keyInUse(p string, env Env) bool {
	if !subscription(p) {
		return true
	}
	durable := auth.DurableTokenEnv(p)
	if durable != "" && env.getenv(durable) != "" {
		return false
	}
	k := keyEnv(p)
	for _, e := range omp.ProviderEnvKeys(p) {
		if e == k && env.getenv(k) != "" {
			return true
		}
	}
	return false
}
