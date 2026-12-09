package omp

import (
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
)

// EnvSpec selects what the omp child may inherit. The parent environment is
// never copied wholesale. Telegram and Slack secrets never go to the child;
// Aeon Next delivers those channels itself. The filter holds only while the
// child cannot read the engine's own environment: on Linux the engine hides
// it from /proc (secrets.HideEngineProcess), which root, such as a
// GitHub-hosted runner's sudo, still gets past.
type EnvSpec struct {
	// Providers, when non-nil, limits provider API keys to those providers.
	// A nil slice copies every known provider key present in the parent.
	Providers []string
	GitHub    bool
	// BlockRepoCredentials is a fail-closed mode for read-only investigations.
	// It suppresses every GitHub/GitLab credential even when a provider, grant,
	// or skill secret would otherwise forward one. Public unauthenticated reads
	// can still proceed, but repository writes cannot authenticate. GITLAB_TOKEN
	// is withheld too, so a run whose model key is GITLAB_TOKEN (gitlab-duo) has
	// no model credential and fails closed.
	BlockRepoCredentials bool
	// Extra is an allowlist of additional env keys from skill.toml secrets=.
	// Channel secrets are still dropped even if listed.
	Extra []string
	// ModelKeys are the model-provider credentials in Extra that a
	// model_credentials grant lets through. Any other ModelCredential key in
	// Extra is dropped; the run's own provider keys (Providers) are unaffected.
	ModelKeys []string
	// Mask are extra plaintext values to redact from everything the run
	// writes or sends, never injected into the child. The runner puts every
	// value of the operator's daemon.env here, whatever the provider, since a
	// skill without the sandbox can read that file.
	Mask []string
	// NoOutbound is [security] outbound = "off": every key that lets the run
	// reach a third party on its own (OutboundKey) is withheld, the GH_GLOBAL
	// PAT no longer replaces the GitHub token, and a local run's GH_TOKEN is
	// only the operator's read-only token (ReadTokenEnv), never their gh login.
	NoOutbound bool
}

// providerEnv maps an omp provider id (the ids `omp auth-broker list` prints,
// which are the canonical values CanonicalProvider resolves to) to the env keys
// omp reads for it. It is an allowlist: BuildEnv forwards only the keys present
// here AND set in the parent, so adding a provider never leaks an unset var. A
// pure /login (OAuth) provider stores its grant in the profile vault and needs
// no env; its entry lists the API-key fallback and any durable-token bearer omp
// also accepts. Keep this aligned with omp's login catalog.
//
// It lists only the keys omp itself reads for that provider id, so a key in the
// environment makes that provider usable: auth status, auto and doctor read it
// that way. Checked against the pinned omp v18.8.3 (packages/ai
// env-api-key.ts: a provider's catalog envVars, or its auth rule's env), and by
// running each login with a fake key: openai-codex reads only
// OPENAI_CODEX_OAUTH_TOKEN (OPENAI_API_KEY is omp's separate openai
// provider), cursor only CURSOR_ACCESS_TOKEN, zai only ZAI_API_KEY, while
// kimi-code, zai-coding-plan and google-gemini-cli read no env at all.
// xai-oauth does read XAI_API_KEY.
var providerEnv = map[string][]string{
	// Subscription / OAuth logins. The durable-token env (…_OAUTH_TOKEN /
	// …_ACCESS_TOKEN) is the refresh-free bearer for stateless CI runners.
	"anthropic":             {"ANTHROPIC_API_KEY", "ANTHROPIC_OAUTH_TOKEN"},
	"openai-codex":          {"OPENAI_CODEX_OAUTH_TOKEN"},
	"openai-codex-device":   {"OPENAI_CODEX_OAUTH_TOKEN"},
	"xai-oauth":             {"XAI_API_KEY", "XAI_OAUTH_TOKEN"},
	"xai":                   {"XAI_API_KEY"},
	"cursor":                {"CURSOR_ACCESS_TOKEN"},
	"zai":                   {"ZAI_API_KEY"},
	"zai-coding-plan":       {}, // OAuth vault only
	"zhipu-coding-plan":     {"ZHIPU_API_KEY"},
	"qwen-portal":           {"QWEN_PORTAL_API_KEY", "QWEN_OAUTH_TOKEN"},
	"kimi-code":             {}, // OAuth vault only; KIMI_API_KEY is moonshot's
	"google-gemini-cli":     {}, // OAuth vault only; GEMINI_API_KEY is omp's google
	"github-copilot":        {}, // OAuth vault only
	"google-antigravity":    {}, // OAuth vault only
	"muse-code":             {}, // OAuth vault only
	"devin":                 {"DEVIN_API_KEY"},
	"gitlab-duo":            {"GITLAB_TOKEN"},
	"gitlab-duo-agent":      {"GITLAB_TOKEN"},
	"alibaba-coding-plan":   {"ALIBABA_CODING_PLAN_API_KEY"},
	"alibaba-token-plan":    {"ALIBABA_TOKEN_PLAN_API_KEY"},
	"aiand":                 {"AIAND_API_KEY"},
	"abliteration":          {"ABLITERATION_API_KEY"},
	"umans":                 {"UMANS_AI_CODING_PLAN_API_KEY"},
	"sakana":                {"SAKANA_API_KEY"},
	"minimax-code":          {"MINIMAX_CODE_API_KEY"},
	"minimax-code-cn":       {"MINIMAX_CODE_CN_API_KEY"},
	"xiaomi":                {"XIAOMI_API_KEY"},
	"xiaomi-token-plan-sgp": {"XIAOMI_TOKEN_PLAN_SGP_API_KEY"},
	"xiaomi-token-plan-ams": {"XIAOMI_TOKEN_PLAN_AMS_API_KEY"},
	"xiaomi-token-plan-cn":  {"XIAOMI_TOKEN_PLAN_CN_API_KEY"},
	"firepass":              {"FIREPASS_API_KEY"},
	"cline-pass":            {"CLINE_API_KEY"},
	"commandcode":           {"COMMANDCODE_API_KEY", "COMMAND_CODE_API_KEY"},
	"charm-hyper":           {"CHARM_HYPER_API_KEY", "HYPER_API_KEY"},
	// API-key providers.
	"openrouter":            {"OPENROUTER_API_KEY"},
	"bankr":                 {bankrKeyEnv},
	"mistral":               {"MISTRAL_API_KEY"},
	"deepseek":              {"DEEPSEEK_API_KEY"},
	"moonshot":              {"MOONSHOT_API_KEY", "KIMI_API_KEY"},
	"meta":                  {"META_API_KEY"},
	"cerebras":              {"CEREBRAS_API_KEY"},
	"baseten":               {"BASETEN_API_KEY"},
	"fireworks":             {"FIREWORKS_API_KEY"},
	"together":              {"TOGETHER_API_KEY"},
	"nvidia":                {"NVIDIA_API_KEY"},
	"novita":                {"NOVITA_API_KEY"},
	"deepinfra":             {"DEEPINFRA_API_KEY"},
	"huggingface":           {"HF_TOKEN", "HUGGINGFACE_HUB_TOKEN"},
	"perplexity":            {"PERPLEXITY_API_KEY"},
	"qianfan":               {"QIANFAN_API_KEY"},
	"venice":                {"VENICE_API_KEY"},
	"siliconflow":           {"SILICONFLOW_API_KEY"},
	"siliconflow-cn":        {"SILICONFLOW_CN_API_KEY"},
	"synthetic":             {"SYNTHETIC_API_KEY"},
	"nanogpt":               {"NANO_GPT_API_KEY"},
	"wafer-serverless":      {"WAFER_SERVERLESS_API_KEY"},
	"coreweave":             {"COREWEAVE_API_KEY"},
	"vercel-ai-gateway":     {"AI_GATEWAY_API_KEY"},
	"cloudflare-ai-gateway": {"CLOUDFLARE_AI_GATEWAY_API_KEY"},
	"litellm":               {"LITELLM_API_KEY"},
	"ai-gateway":            {"AI_GATEWAY_API_KEY"},
}

// selectorEnv holds omp providers whose id Aeon Next's alias table maps to
// another provider (openai -> openai-codex, google -> google-gemini-cli,
// minimax -> minimax-code), with the key omp reads for each. They are never
// signed in by an env key (auth status and auto read providerEnv only), but a
// run whose model names one, such as --model openai/gpt-5.5, still gets its
// key: the runner passes the selector's own provider id (RunProviders).
var selectorEnv = map[string][]string{
	"openai":  {"OPENAI_API_KEY"},
	"google":  {"GEMINI_API_KEY"},
	"minimax": {"MINIMAX_API_KEY"},
}

// SelectorOnlyProvider reports whether id is an omp provider a model selector
// can name whose id Aeon Next's aliases map elsewhere (selectorEnv).
func SelectorOnlyProvider(id string) bool {
	_, ok := selectorEnv[strings.ToLower(strings.TrimSpace(id))]
	return ok
}

// SelectorProviderIDs lists the selector-only provider ids, unordered.
func SelectorProviderIDs() []string {
	out := make([]string, 0, len(selectorEnv))
	for id := range selectorEnv {
		out = append(out, id)
	}
	return out
}

// SelectorEnvKeys lists the env keys omp reads for a selector-only provider
// (openai, google, minimax), or nil for any other id.
func SelectorEnvKeys(id string) []string {
	return append([]string(nil), selectorEnv[strings.ToLower(strings.TrimSpace(id))]...)
}

var baseEnvKeys = []string{
	"PATH", "HOME", "USER", "LOGNAME", "SHELL",
	"TMPDIR", "TMP", "TEMP",
	"LANG", "LC_ALL", "LC_CTYPE", "LC_MESSAGES", "TERM",
	"XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME",
	"SSL_CERT_FILE", "SSL_CERT_DIR",
	"PI_NATIVES_DIR",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY",
	"http_proxy", "https_proxy", "no_proxy",
	"CI", "GITHUB_ACTIONS", "GITHUB_REPOSITORY", "GITHUB_SERVER_URL", "GITHUB_SHA", "GITHUB_REF",
	"GITHUB_RUN_ID", "RUNNER_TEMP", "RUNNER_OS", "RUNNER_ARCH",
}

var githubEnvKeys = []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_HOST", "GH_ENTERPRISE_TOKEN"}

var repoCredentialKeys = map[string]bool{
	"GH_TOKEN":            true,
	"GITHUB_TOKEN":        true,
	"GH_ENTERPRISE_TOKEN": true,
	"GH_GLOBAL":           true,
	"GITLAB_TOKEN":        true,
}

// IsRepoCredential reports whether name is a repository or git-host credential
// that BlockRepoCredentials withholds from a run.
func IsRepoCredential(name string) bool {
	return repoCredentialKeys[strings.TrimSpace(name)]
}

// BlockedRepoCredentialValues returns the values of the repository credentials
// in parent. A BlockRepoCredentials run is never given them, but a run that
// reached one another way must still have it masked from its output.
func BlockedRepoCredentialValues(parent []string) []string {
	m := envMap(parent)
	var out []string
	for _, k := range slices.Sorted(maps.Keys(repoCredentialKeys)) {
		v := strings.TrimSpace(m[k])
		if len(v) >= minSecret && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// GitHubTokenPresent reports whether the parent environment carries a GitHub
// credential that BuildEnv could forward to a granted run: GH_TOKEN,
// GITHUB_TOKEN, GH_ENTERPRISE_TOKEN, or the GH_GLOBAL skill PAT. A repository
// grant only authorizes forwarding one of these to the child; it does not mint
// one, so a granted run with none of these set reaches omp with no GitHub access.
func GitHubTokenPresent(parent []string) bool {
	m := envMap(parent)
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GH_GLOBAL"} {
		if strings.TrimSpace(m[k]) != "" {
			return true
		}
	}
	return false
}

// blockedExtra are keys a skill cannot forward through its secrets list. The
// browser-use config keys are the runner's alone: it pins BROWSER_USE_CONFIG_DIR
// (via Request.ExtraEnv, which this list does not filter) to the allowlist config
// it wrote, and BROWSER_USE_CONFIG_PATH would outrank that pin. The Langfuse
// keys are the engine's trace export credential: they read every trace in the
// project, so a skill never gets them.
var blockedExtra = map[string]bool{
	"TELEGRAM_BOT_TOKEN":       true,
	"TELEGRAM_CHAT_ID":         true,
	"TELEGRAM_APPROVER_IDS":    true,
	"SLACK_WEBHOOK_URL":        true,
	"BROWSER_USE_CONFIG_PATH":  true,
	"BROWSER_USE_CONFIG_DIR":   true,
	"AEON_LANGFUSE_PUBLIC_KEY": true,
	"AEON_LANGFUSE_SECRET_KEY": true,
	"AEON_LANGFUSE_HOST":       true,
	ReadTokenEnv:               true,
	// The outbound decision signing key: no skill run ever holds it.
	"AEON_OUTBOUND_KEY": true,
}

// extraBlocked reports whether a skill's secrets list may not forward k. The
// GIT_CONFIG_* family (COUNT/KEY_n/VALUE_n, PARAMETERS) is env-only git
// config: a workflow step may carry a credential header in it for the engine's
// own git, and forwarding it would hand the skill that credential without a
// repository grant. Every other reserved env name (ReservedEnvName) is dropped
// too.
func extraBlocked(k string) bool {
	return k == "" || blockedExtra[k] || strings.HasPrefix(k, "GIT_CONFIG_") || ReservedEnvName(k)
}

// reservedEnvNames are env names the shell, an interpreter or a channel reads
// for itself. reservedEnvPrefixes are the families GitHub and the runner set
// (GITHUB_*, RUNNER_*, ACTIONS_*, INPUT_*), the engine's own (AEON_*, such
// as AEON_JOB_DEADLINE and AEON_WORKSPACE), git's (GIT_DIR,
// GIT_CONFIG_*) and the dynamic loader's (LD_*, DYLD_*).
var reservedEnvNames = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "SHELL": true, "TMPDIR": true,
	"PWD": true, "IFS": true, "BASH_ENV": true, "ENV": true,
	"NODE_OPTIONS": true, "PYTHONPATH": true, "PYTHONSTARTUP": true,
	"PERL5OPT": true, "RUBYOPT": true,
	"TELEGRAM_BOT_TOKEN": true, "TELEGRAM_CHAT_ID": true,
	"TELEGRAM_APPROVER_IDS": true, "SLACK_WEBHOOK_URL": true,
}

var reservedEnvPrefixes = []string{"GITHUB_", "RUNNER_", "ACTIONS_", "AEON_", "GIT_", "INPUT_", "LD_", "DYLD_"}

// ReservedEnvName reports whether name is an env name a skill's secrets list
// may not claim (#516). Mapped into a run or into the workflow's Run skill
// step it would override what the shell, the runner, git or the engine reads,
// and a repo secret that is not set maps as an empty value: an empty PATH
// breaks the step, an empty AEON_JOB_DEADLINE turns off the tick budget.
// A credential a grant already decides on stays a skill secret: GH_TOKEN,
// GITHUB_TOKEN, GITHUB_ENTERPRISE_TOKEN and git's askpass and ssh helpers
// (GrantGated), and the AEON_OAUTH_* and AEON_TOKEN_* model logins
// (ModelCredential). It is not a name rule: the operator still stores and
// pushes the engine's own secrets, such as AEON_UPDATE_TOKEN, by name.
func ReservedEnvName(name string) bool {
	name = strings.TrimSpace(name)
	if GrantGated(name) || ModelCredential(name) {
		return false
	}
	if reservedEnvNames[name] {
		return true
	}
	for _, p := range reservedEnvPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// sshAgentKey is the operator's ssh-agent socket. omp's `read ssh://host/...`
// and any git or ssh in a skill's shell would sign with every key loaded in
// it, so it reaches the child only as a declared secret of a run that holds a
// repository grant, never from the base env.
const sshAgentKey = "SSH_AUTH_SOCK"

// grantGatedKeys reach the child only when the run holds a repository grant,
// whether the base env or a skill's secrets list asks for them. Off Actions
// the CLI fills GH_TOKEN and GH_GLOBAL from `gh auth token` for every command,
// so a manifest listing `GH_TOKEN?` would otherwise get the operator's full gh
// token with no grant. GH_CONFIG_DIR points gh at the operator's stored login,
// and the askpass and ssh command keys name a helper that hands git a
// credential or a key, so they are gated the same way. GitLab's are
// repository credentials too: GITLAB_TOKEN (glab, the pack skills' REST
// reads), GITLAB_ACCESS_TOKEN (glab), GITLAB_PRIVATE_TOKEN (python-gitlab),
// GITLAB_OAUTH_TOKEN, CI_JOB_TOKEN, and GLAB_CONFIG_DIR, glab's stored login.
var grantGatedKeys = map[string]bool{
	"GITLAB_TOKEN":            true,
	"GITLAB_ACCESS_TOKEN":     true,
	"GITLAB_PRIVATE_TOKEN":    true,
	"GITLAB_OAUTH_TOKEN":      true,
	"CI_JOB_TOKEN":            true,
	"GLAB_CONFIG_DIR":         true,
	"GH_GLOBAL":               true,
	"GITHUB_ENTERPRISE_TOKEN": true,
	"GH_CONFIG_DIR":           true,
	"GIT_ASKPASS":             true,
	"SSH_ASKPASS":             true,
	"GIT_SSH":                 true,
	"GIT_SSH_COMMAND":         true,
	sshAgentKey:               true,
}

func init() {
	for _, k := range githubEnvKeys {
		grantGatedKeys[k] = true
	}
}

// GrantGated reports whether k is a GitHub, GitLab, git or ssh credential key that a
// run receives only with a repository grant. The runner and doctor use it to
// name a secrets entry that was or would be withheld.
func GrantGated(k string) bool {
	return grantGatedKeys[strings.TrimSpace(k)]
}

// ReadTokenEnv names the GitHub token a local run gets as GH_TOKEN when
// outbound is off: a fine-grained, read-only PAT the operator exports for the
// engine. Without it a local run with a repository grant gets no GitHub token
// and reads public data keyless. A skill cannot list it in secrets; the
// engine maps it.
const ReadTokenEnv = "AEON_GH_READ_TOKEN"

// outboundKeys reach a third party on the run's behalf wherever it runs: the
// cross-repo GitHub PAT, enterprise and GitLab tokens that can file issues or
// merge requests, and the email transports. outboundPrefixes cover the
// Resend and SMTP families (RESEND_API_KEY, SMTP_URL, SMTP_PASS, ...).
var outboundKeys = map[string]bool{
	"GH_GLOBAL":               true,
	"GH_ENTERPRISE_TOKEN":     true,
	"GITHUB_ENTERPRISE_TOKEN": true,
	"GITLAB_TOKEN":            true,
	"GITLAB_ACCESS_TOKEN":     true,
	"GITLAB_PRIVATE_TOKEN":    true,
	"GITLAB_OAUTH_TOKEN":      true,
	"CI_JOB_TOKEN":            true,
	"GLAB_CONFIG_DIR":         true,
	"SENDGRID_API_KEY":        true,
	"POSTMARK_API_TOKEN":      true,
}

var outboundPrefixes = []string{"RESEND_", "SMTP_"}

// localOutboundKeys are outbound only off Actions. There GH_TOKEN and
// GITHUB_TOKEN are the operator's own gh login (EnsureLocalGitHubToken fills
// them from `gh auth token`), and the askpass, ssh and gh config keys hand git
// or gh the operator's credentials. On Actions GH_TOKEN is the job's
// github.token, which can write only to the instance's own repository.
var localOutboundKeys = map[string]bool{
	"GH_TOKEN":        true,
	"GITHUB_TOKEN":    true,
	"GH_CONFIG_DIR":   true,
	"GIT_ASKPASS":     true,
	"SSH_ASKPASS":     true,
	"GIT_SSH":         true,
	"GIT_SSH_COMMAND": true,
	sshAgentKey:       true,
}

// OutboundKey reports whether k lets a run reach a third party on its own, so
// that [security] outbound = "off" withholds it. actions is whether the run is
// on GitHub Actions.
func OutboundKey(k string, actions bool) bool {
	k = strings.TrimSpace(k)
	if outboundKeys[k] || (!actions && localOutboundKeys[k]) {
		return true
	}
	for _, p := range outboundPrefixes {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

// OutboundWithheld names the keys BuildEnv would have handed this run but
// withholds because outbound is off, sorted: a key it drops, or a GitHub token
// it replaces (named GH_GLOBAL when the PAT is where the value came from). It
// is nil when outbound is on.
func OutboundWithheld(parent []string, spec EnvSpec) []string {
	if !spec.NoOutbound {
		return nil
	}
	open := spec
	open.NoOutbound = false
	got := envMap(BuildEnv(parent, spec))
	pat := strings.TrimSpace(envMap(parent)["GH_GLOBAL"])
	var out []string
	for k, v := range envMap(BuildEnv(parent, open)) {
		if g, ok := got[k]; ok && g == v {
			continue
		}
		if pat != "" && strings.TrimSpace(v) == pat {
			k = "GH_GLOBAL"
		}
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// ModelCredentialCap is the grant capability that lets a skill's secrets list
// forward a model-provider credential.
const ModelCredentialCap = "model_credentials"

// modelCredentialPrefixes name whole families of model-provider credentials:
// the API keys and OAuth tokens of Anthropic, OpenAI and xAI, and Aeon Next's
// own CI seeds (AEON_OAUTH_<PROVIDER> holds a whole vault login,
// AEON_TOKEN_<PROVIDER> a durable token).
var modelCredentialPrefixes = []string{"ANTHROPIC_", "OPENAI_", "XAI_", "AEON_OAUTH_", "AEON_TOKEN_"}

// modelCredentialFamily maps a prefix family or a fixed key to the provider ids
// a model_credentials grant names for it. CLAUDE_CODE_OAUTH_TOKEN is the
// Claude subscription setup-token the workflows map into ANTHROPIC_OAUTH_TOKEN.
// The fixed keys after it are provider keys omp does not read for a run of the
// login they name (providerEnv), still model credentials a grant on that login
// lets through, as before the table was aligned with omp.
var modelCredentialFamily = map[string][]string{
	"ANTHROPIC_":                {"anthropic"},
	"CLAUDE_CODE_OAUTH_TOKEN":   {"anthropic"},
	"OPENAI_":                   {"openai-codex", "openai-codex-device"},
	"XAI_":                      {"xai", "xai-oauth"},
	"CURSOR_API_KEY":            {"cursor"},
	"ZAI_API_KEY":               {"zai-coding-plan"},
	"ZAI_OAUTH_TOKEN":           {"zai", "zai-coding-plan", "zhipu-coding-plan"},
	"KIMI_API_KEY":              {"kimi-code"},
	"MOONSHOT_API_KEY":          {"kimi-code"},
	"GEMINI_API_KEY":            {"google-gemini-cli"},
	"GOOGLE_API_KEY":            {"google-gemini-cli"},
	"GOOGLE_CLOUD_API_KEY":      {"google-gemini-cli"},
	"MINIMAX_API_KEY":           {"minimax-code", "minimax-code-cn"},
	"VERCEL_AI_GATEWAY_API_KEY": {"vercel-ai-gateway"},
}

// notModelCredential are provider-table keys that are first a repository
// credential: GITLAB_TOKEN is the GitLab API token pack skills read GitLab
// repos with (gated on a repository grant, see grantGatedKeys), and gitlab-duo
// only happens to accept it too.
var notModelCredential = map[string]bool{"GITLAB_TOKEN": true}

// ModelCredential reports whether k is a model-provider credential: an
// ANTHROPIC_*, OPENAI_*, XAI_*, AEON_OAUTH_* or AEON_TOKEN_* key,
// CLAUDE_CODE_OAUTH_TOKEN, or any key in the provider table. A skill's
// secrets list forwards one only with a model_credentials grant; the run's own
// provider keys reach omp regardless, as the engine's credential.
func ModelCredential(k string) bool {
	k = strings.TrimSpace(k)
	if k == "" || notModelCredential[k] {
		return false
	}
	if _, ok := modelCredentialFamily[k]; ok {
		return true
	}
	for _, p := range modelCredentialPrefixes {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	for _, table := range []map[string][]string{providerEnv, selectorEnv} {
		for _, keys := range table {
			if slices.Contains(keys, k) {
				return true
			}
		}
	}
	return false
}

// ModelCredentialProviders returns the provider ids a model_credentials grant
// may name to let k through, sorted, or nil when k is not a model credential.
// AEON_OAUTH_OPENAI_CODEX and AEON_TOKEN_OPENAI_CODEX map to
// openai-codex.
func ModelCredentialProviders(k string) []string {
	k = strings.TrimSpace(k)
	if !ModelCredential(k) {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	addID := func(ids ...string) {
		for _, id := range ids {
			if id != "" && !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	addID(modelCredentialFamily[k]...)
	for prefix, ids := range modelCredentialFamily {
		if strings.HasSuffix(prefix, "_") && strings.HasPrefix(k, prefix) {
			addID(ids...)
		}
	}
	for _, prefix := range []string{"AEON_OAUTH_", "AEON_TOKEN_"} {
		if rest, ok := strings.CutPrefix(k, prefix); ok {
			addID(strings.ToLower(strings.ReplaceAll(rest, "_", "-")))
		}
	}
	for _, table := range []map[string][]string{providerEnv, selectorEnv} {
		for id, keys := range table {
			if slices.Contains(keys, k) {
				addID(id)
			}
		}
	}
	sort.Strings(out)
	return out
}

// fixedEnv is set on every omp child whatever the parent holds. PI_AUTO_QA=0
// stops omp's auto-QA tool-issue reporter, which queues reports of the run's
// tool calls and can push them to a remote endpoint. OTEL_SDK_DISABLED stops
// omp exporting traces of the run to an OTLP endpoint the parent env names.
//
// OMP_MCP_REQUIRE_READY=1 makes omp exit non-zero, before the first turn, when
// a mounted MCP server is still starting or failed, rather than run the skill
// without that server's tools (omp v18.8.3 modes/print-mode.ts). A run with no
// MCP server is unaffected. Python imports must not create incidental cache
// files outside the skill's write scope; explicit writes still get checked.
var fixedEnv = [][2]string{
	{"PI_AUTO_QA", "0"},
	{"OTEL_SDK_DISABLED", "true"},
	{"OMP_MCP_REQUIRE_READY", "1"},
	{"PYTHONDONTWRITEBYTECODE", "1"},
}

// HelperEnv is the env for a helper the engine starts outside a run (sqlite3
// reading a vault, ps, `omp --version`): the base keys only. A helper can run
// while a skill does, and on Linux a skill's shell can read the environment of
// any process of the same user that is not the hidden engine, so a helper
// never carries the engine's credentials.
func HelperEnv() []string {
	return BuildEnv(os.Environ(), EnvSpec{Providers: []string{}})
}

func BuildEnv(parent []string, spec EnvSpec) []string {
	m := envMap(parent)
	seen := map[string]bool{}
	var out []string
	add := func(k string) {
		if spec.BlockRepoCredentials && repoCredentialKeys[k] {
			return
		}
		if seen[k] {
			return
		}
		v, ok := m[k]
		if !ok {
			return
		}
		seen[k] = true
		out = append(out, k+"="+v)
	}
	replace := func(k, v string) {
		if v == "" {
			return
		}
		if seen[k] {
			prefix := k + "="
			for i, p := range out {
				if strings.HasPrefix(p, prefix) {
					out[i] = prefix + v
					return
				}
			}
		}
		seen[k] = true
		out = append(out, k+"="+v)
	}
	for _, k := range baseEnvKeys {
		add(k)
	}
	// An Actions runner sets RUNNER_TEMP but no TMPDIR, so a skill's
	// `$TMPDIR/x.json` became /x.json and failed.
	if strings.TrimSpace(m["TMPDIR"]) == "" {
		tmp := strings.TrimSpace(m["RUNNER_TEMP"])
		if tmp == "" {
			tmp = os.TempDir()
		}
		replace("TMPDIR", tmp)
	}
	for _, k := range providerKeys(spec.Providers) {
		// With no provider resolved every provider's keys are copied, which
		// would hand GITLAB_TOKEN (gitlab-duo's key, but first a repository
		// credential) to a run with no repository grant. A run on gitlab-duo
		// names it in Providers and still gets it.
		if spec.Providers == nil && GrantGated(k) && !spec.GitHub {
			continue
		}
		add(k)
	}
	if spec.GitHub && !spec.BlockRepoCredentials {
		for _, k := range githubEnvKeys {
			add(k)
		}
	}
	for _, k := range spec.Extra {
		k = strings.TrimSpace(k)
		if extraBlocked(k) || (GrantGated(k) && !spec.GitHub) ||
			(ModelCredential(k) && !slices.Contains(spec.ModelKeys, k)) {
			continue
		}
		add(k)
	}
	// A skill PAT (GH_GLOBAL) wins over github.token so gh can see other repos.
	if spec.GitHub && !spec.NoOutbound && !spec.BlockRepoCredentials {
		if v := strings.TrimSpace(m["GH_GLOBAL"]); v != "" {
			replace("GH_TOKEN", v)
			replace("GITHUB_TOKEN", v)
		}
	}
	if spec.NoOutbound {
		actions := m["GITHUB_ACTIONS"] == "true"
		// The run's own model provider key is the engine's credential, even
		// when it shares a name with an outbound one (gitlab-duo's GITLAB_TOKEN).
		own := map[string]bool{}
		if spec.Providers != nil {
			for _, k := range providerKeys(spec.Providers) {
				own[k] = true
			}
		}
		// A workflow that set GH_TOKEN to the PAT itself is not github.token.
		pat := strings.TrimSpace(m["GH_GLOBAL"])
		out = slices.DeleteFunc(out, func(p string) bool {
			k, v, _ := strings.Cut(p, "=")
			drop := !own[k] && (OutboundKey(k, actions) ||
				(pat != "" && (k == "GH_TOKEN" || k == "GITHUB_TOKEN") && strings.TrimSpace(v) == pat))
			if drop {
				delete(seen, k)
			}
			return drop
		})
		if !actions {
			if spec.GitHub {
				replace("GH_TOKEN", strings.TrimSpace(m[ReadTokenEnv]))
			}
			// The system git config is where a macOS credential helper
			// (osxkeychain) hands git the operator's stored login.
			replace("GIT_CONFIG_NOSYSTEM", "1")
		}
	}
	for _, kv := range fixedEnv {
		replace(kv[0], kv[1])
	}
	return out
}

// minSecret is the shortest value masked as a credential. MinDeclaredSecret is
// the floor for a value a skill's secrets list names: a short API key or
// password is still a secret, while 1 to 3 bytes would blank ordinary text.
const (
	minSecret         = 8
	MinDeclaredSecret = 4
)

// SecretValues returns the plaintext values of the credential-bearing env keys
// that BuildEnv injects into the child for this spec (provider keys, the GitHub
// token/PAT, and skill-declared extras). Base keys like PATH/HOME are never
// included. Values shorter than 8 bytes are dropped so a short non-secret (a
// chat id, "true") never triggers over-redaction, except a skill-declared
// secret (Extra), which is the operator's own credential by name and is kept
// from MinDeclaredSecret bytes. The runner uses these to mask any value a skill
// echoes into its output before it is committed or sent.
func SecretValues(parent []string, spec EnvSpec) []string {
	m := envMap(parent)
	var keys []string
	keys = append(keys, providerKeys(spec.Providers)...)
	if spec.GitHub && !spec.BlockRepoCredentials {
		keys = append(keys, githubEnvKeys...)
		keys = append(keys, "GH_GLOBAL", ReadTokenEnv)
	}
	declared := map[string]bool{}
	for _, k := range spec.Extra {
		k = strings.TrimSpace(k)
		if extraBlocked(k) {
			continue
		}
		declared[k] = true
		keys = append(keys, k)
	}
	seen := map[string]bool{}
	var out []string
	for _, k := range keys {
		if spec.BlockRepoCredentials && repoCredentialKeys[k] {
			continue
		}
		v := strings.TrimSpace(m[k])
		min := minSecret
		if declared[k] {
			min = MinDeclaredSecret
		}
		if len(v) < min || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// ProviderIDs lists every provider id this table knows, unordered.
func ProviderIDs() []string {
	out := make([]string, 0, len(providerEnv))
	for id := range providerEnv {
		out = append(out, id)
	}
	return out
}

// ProviderEnvKeys lists the env keys omp reads a provider's credential from,
// API key first, or nil for a provider that is only a vault login.
func ProviderEnvKeys(provider string) []string {
	return append([]string(nil), providerEnv[provider]...)
}

func providerKeys(providers []string) []string {
	if providers == nil {
		var keys []string
		for _, table := range []map[string][]string{providerEnv, selectorEnv} {
			for _, ks := range table {
				keys = append(keys, ks...)
			}
		}
		return keys
	}
	var keys []string
	for _, p := range providers {
		keys = append(keys, providerEnv[p]...)
		keys = append(keys, selectorEnv[p]...)
	}
	return keys
}

func envMap(pairs []string) map[string]string {
	m := map[string]string{}
	for _, p := range pairs {
		k, v, ok := strings.Cut(p, "=")
		if !ok || k == "" {
			continue
		}
		m[k] = v
	}
	return m
}

// HasProviderKey reports whether any key omp reads for a model provider is
// set, a selector-only key too: an instance whose only key is OPENAI_API_KEY,
// GEMINI_API_KEY or MINIMAX_API_KEY runs a model pinned as openai/...,
// google/... or minimax/... on it. auto and auth status still read providerEnv
// only (ProvidersWithCreds), so such a key never makes auto pick a login.
func HasProviderKey() bool {
	for _, table := range []map[string][]string{providerEnv, selectorEnv} {
		for _, keys := range table {
			for _, k := range keys {
				if os.Getenv(k) != "" {
					return true
				}
			}
		}
	}
	return false
}

// ProvidersWithCreds returns the env-detectable providers whose credential
// (API key or durable OAuth token env) is present in the environment, checked
// in the given order (callers pass canonical omp ids; auth canonicalizes). OAuth-vault-only providers are never env-detectable and
// are skipped: they need a profile login, which stateless runners do not have.
func ProvidersWithCreds(order []string, getenv func(string) string) []string {
	if getenv == nil {
		getenv = os.Getenv
	}
	var out []string
	for _, p := range order {
		for _, k := range providerEnv[p] {
			if getenv(k) != "" {
				out = append(out, p)
				break
			}
		}
	}
	return out
}
