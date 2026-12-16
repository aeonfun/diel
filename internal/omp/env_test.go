package omp

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// ChildEnv is ChildEnvWithCleanup for tests that only read the env: the
// per-run dirs are removed before it returns.
func ChildEnv(req Request) []string {
	env, cleanup, err := ChildEnvWithCleanup(req)
	if err != nil {
		return nil
	}
	cleanup()
	return env
}

func TestBuildEnvOmitsGitHubWithoutGrant(t *testing.T) {
	t.Parallel()
	parent := []string{
		"PATH=/usr/bin",
		"HOME=/tmp",
		"GH_TOKEN=secret-gh",
		"GITHUB_TOKEN=secret-gh",
		"OPENROUTER_API_KEY=or-key",
		"TELEGRAM_BOT_TOKEN=tg-secret",
		"SLACK_WEBHOOK_URL=https://hooks.example/x",
		"AWS_SECRET_ACCESS_KEY=aws-secret",
	}
	env := BuildEnv(parent, EnvSpec{Providers: []string{"openrouter"}})
	m := envMap(env)
	if m["GH_TOKEN"] != "" || m["GITHUB_TOKEN"] != "" {
		t.Fatalf("github token leaked: %v", env)
	}
	if m["TELEGRAM_BOT_TOKEN"] != "" || m["SLACK_WEBHOOK_URL"] != "" {
		t.Fatalf("channel secret leaked: %v", env)
	}
	if m["AWS_SECRET_ACCESS_KEY"] != "" {
		t.Fatalf("unrelated secret leaked: %v", env)
	}
	if m["OPENROUTER_API_KEY"] != "or-key" {
		t.Fatalf("provider key missing: %v", env)
	}
	if m["PATH"] != "/usr/bin" || m["HOME"] != "/tmp" {
		t.Fatalf("base env missing: %v", env)
	}
}

func TestBuildEnvPassesGitHubWhenGranted(t *testing.T) {
	t.Parallel()
	parent := []string{"PATH=/bin", "GH_TOKEN=secret-gh", "OPENAI_CODEX_OAUTH_TOKEN=oa"}
	env := BuildEnv(parent, EnvSpec{Providers: []string{"openai-codex"}, GitHub: true})
	m := envMap(env)
	if m["GH_TOKEN"] != "secret-gh" {
		t.Fatalf("granted github token missing: %v", env)
	}
	if m["OPENAI_CODEX_OAUTH_TOKEN"] != "oa" {
		t.Fatalf("codex token missing: %v", env)
	}
}

func TestBuildEnvRepositoryWriteNeedsGrant(t *testing.T) {
	t.Parallel()
	parent := []string{"PATH=/bin", "GH_TOKEN=secret-gh", "OPENROUTER_API_KEY=or"}
	env := BuildEnv(parent, EnvSpec{Providers: []string{"openrouter"}, GitHub: false})
	if envMap(env)["GH_TOKEN"] != "" {
		t.Fatal("repository_write without grant must not receive GH_TOKEN")
	}
}

func TestBuildEnvPassesDeclaredSecrets(t *testing.T) {
	t.Parallel()
	parent := []string{
		"PATH=/bin",
		"POSTHOG_API_KEY=phx",
		"TWITTER_API_KEY=tw",
		"TELEGRAM_BOT_TOKEN=tg",
		"TELEGRAM_APPROVER_IDS=12345",
		"AWS_SECRET_ACCESS_KEY=aws",
	}
	env := BuildEnv(parent, EnvSpec{
		Providers: []string{"openrouter"},
		Extra:     []string{"POSTHOG_API_KEY", "TWITTER_API_KEY", "TELEGRAM_BOT_TOKEN", "TELEGRAM_APPROVER_IDS"},
	})
	m := envMap(env)
	if m["POSTHOG_API_KEY"] != "phx" || m["TWITTER_API_KEY"] != "tw" {
		t.Fatalf("declared secrets missing: %v", env)
	}
	if m["TELEGRAM_BOT_TOKEN"] != "" || m["TELEGRAM_APPROVER_IDS"] != "" {
		t.Fatal("telegram leaked via Extra")
	}
	if m["AWS_SECRET_ACCESS_KEY"] != "" {
		t.Fatal("undeclared secret leaked")
	}
}

func TestBuildEnvBlockRepoCredentialsOverridesEveryForwardingPath(t *testing.T) {
	t.Parallel()
	parent := []string{
		"PATH=/bin",
		"GH_TOKEN=github-token",
		"GITHUB_TOKEN=github-actions-token",
		"GH_ENTERPRISE_TOKEN=enterprise-token",
		"GH_GLOBAL=global-token",
		"GITLAB_TOKEN=gitlab-token",
		"OPENROUTER_API_KEY=model-token",
	}
	env := BuildEnv(parent, EnvSpec{
		Providers:            []string{"gitlab-duo", "openrouter"},
		GitHub:               true,
		Extra:                []string{"GH_TOKEN", "GH_GLOBAL", "GITLAB_TOKEN", "OPENROUTER_API_KEY"},
		BlockRepoCredentials: true,
	})
	m := envMap(env)
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GH_GLOBAL", "GITLAB_TOKEN"} {
		if m[name] != "" {
			t.Errorf("%s leaked into a repo-credential-blocked child", name)
		}
	}
	if m["OPENROUTER_API_KEY"] != "model-token" {
		t.Fatal("blocking repository credentials must not remove the model credential")
	}
	for _, value := range SecretValues(parent, EnvSpec{
		Providers:            []string{"gitlab-duo", "openrouter"},
		GitHub:               true,
		Extra:                []string{"GH_TOKEN", "GH_GLOBAL", "GITLAB_TOKEN", "OPENROUTER_API_KEY"},
		BlockRepoCredentials: true,
	}) {
		if value == "github-token" || value == "github-actions-token" || value == "enterprise-token" || value == "global-token" || value == "gitlab-token" {
			t.Fatalf("repository credential %q remained in the child secret set", value)
		}
	}
}

// TestBuildEnvBlocksBrowserUseConfigKeys: a skill cannot forward the
// browser-use config keys through secrets (BROWSER_USE_CONFIG_PATH would outrank
// the runner's pinned allowlist config), while the runner's own pinned
// BROWSER_USE_CONFIG_DIR still reaches the child through ExtraEnv.
func TestBuildEnvBlocksBrowserUseConfigKeys(t *testing.T) {
	parent := []string{
		"PATH=/bin",
		"BROWSER_USE_CONFIG_PATH=/tmp/open.json",
		"BROWSER_USE_CONFIG_DIR=/tmp/open",
	}
	spec := EnvSpec{Extra: []string{"BROWSER_USE_CONFIG_PATH", "BROWSER_USE_CONFIG_DIR"}}
	m := envMap(BuildEnv(parent, spec))
	if m["BROWSER_USE_CONFIG_PATH"] != "" || m["BROWSER_USE_CONFIG_DIR"] != "" {
		t.Fatalf("browser-use config key forwarded via Extra: %v", m)
	}

	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BROWSER_USE_CONFIG_DIR", "/tmp/open")
	t.Setenv("BROWSER_USE_CONFIG_PATH", "/tmp/open.json")
	env := ChildEnv(Request{EnvSpec: spec, ExtraEnv: []string{"BROWSER_USE_CONFIG_DIR=/tmp/pinned"}})
	var dirs []string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "BROWSER_USE_CONFIG_DIR="); ok {
			dirs = append(dirs, v)
		}
		if strings.HasPrefix(kv, "BROWSER_USE_CONFIG_PATH=") {
			t.Fatalf("BROWSER_USE_CONFIG_PATH reached the child: %v", env)
		}
	}
	if len(dirs) != 1 || dirs[0] != "/tmp/pinned" {
		t.Fatalf("child BROWSER_USE_CONFIG_DIR = %v, want only the runner's pin", dirs)
	}
}

// TestBuildEnvBlocksEnvGitConfig: env-only git config can carry a credential
// header for the engine's own git, so a skill cannot forward any GIT_CONFIG_*
// key through secrets, and none reaches the child by default.
func TestBuildEnvBlocksEnvGitConfig(t *testing.T) {
	t.Parallel()
	parent := []string{
		"PATH=/bin",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.https://github.com/.extraheader",
		"GIT_CONFIG_VALUE_0=AUTHORIZATION: basic c2VjcmV0LXRva2Vu",
		"GIT_CONFIG_PARAMETERS='http.extraheader'='x'",
	}
	keys := []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0", "GIT_CONFIG_PARAMETERS"}
	for _, spec := range []EnvSpec{{}, {GitHub: true, Extra: keys}} {
		for _, kv := range BuildEnv(parent, spec) {
			if strings.HasPrefix(kv, "GIT_CONFIG_") {
				t.Fatalf("env git config reached the child (spec %+v): %s", spec, kv)
			}
		}
		for _, v := range SecretValues(parent, spec) {
			if strings.Contains(v, "basic") {
				t.Fatalf("blocked key counted as an injected secret: %q", v)
			}
		}
	}
}

func TestSecretValuesReturnsInjectedCredentials(t *testing.T) {
	t.Parallel()
	parent := []string{
		"PATH=/bin",
		"HOME=/tmp",
		"OPENROUTER_API_KEY=sk-or-abcdefghij",
		"TWITTER_API_KEY=tw-longenoughvalue",
		"GH_TOKEN=ghp_shortishtoken12345",
		"TELEGRAM_BOT_TOKEN=tg-should-not-appear",
		"TELEGRAM_CHAT_ID=12345",
		"AWS_SECRET_ACCESS_KEY=aws-not-declared",
	}
	vals := SecretValues(parent, EnvSpec{
		Providers: []string{"openrouter"},
		GitHub:    true,
		Extra:     []string{"TWITTER_API_KEY", "TELEGRAM_BOT_TOKEN"},
	})
	has := func(v string) bool {
		for _, x := range vals {
			if x == v {
				return true
			}
		}
		return false
	}
	if !has("sk-or-abcdefghij") || !has("tw-longenoughvalue") || !has("ghp_shortishtoken12345") {
		t.Fatalf("injected credential missing from SecretValues: %v", vals)
	}
	if has("tg-should-not-appear") {
		t.Fatalf("channel token must never be returned: %v", vals)
	}
	if has("aws-not-declared") {
		t.Fatalf("undeclared secret must not be returned: %v", vals)
	}
	// PATH/HOME are base env, never secrets; the chat id is under 8 bytes.
	if has("/bin") || has("/tmp") || has("12345") {
		t.Fatalf("non-secret value leaked into SecretValues: %v", vals)
	}
}

// A skill-declared secret is masked from MinDeclaredSecret bytes: a short SMTP
// password is still the operator's credential. Anything else stays at 8, and
// 1 to 3 bytes are never masked.
func TestSecretValuesMasksShortDeclaredSecrets(t *testing.T) {
	t.Parallel()
	parent := []string{
		"SMTP_PASS=pw42x",
		"SMTP_USER=abc",
		"OPENROUTER_API_KEY=sk-or-1",
		"GH_TOKEN=ghp_1",
	}
	spec := EnvSpec{Providers: []string{"openrouter"}, GitHub: true, Extra: []string{"SMTP_PASS", "SMTP_USER"}}
	vals := SecretValues(parent, spec)
	if !slices.Contains(vals, "pw42x") {
		t.Fatalf("short declared secret not masked: %v", vals)
	}
	for _, v := range []string{"abc", "sk-or-1", "ghp_1"} {
		if slices.Contains(vals, v) {
			t.Fatalf("%q should stay below the floor: %v", v, vals)
		}
	}
	red := RedactionValues(parent, spec)
	if !slices.Contains(red, "pw42x") {
		t.Fatalf("RedactionValues dropped the short declared secret: %v", red)
	}
	if got := RedactString(red, "login with pw42x now"); strings.Contains(got, "pw42x") {
		t.Fatalf("short declared secret survived redaction: %q", got)
	}
}

func TestGitHubTokenPresent(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		parent []string
		want   bool
	}{
		{"none", []string{"PATH=/bin", "HOME=/tmp"}, false},
		{"GH_TOKEN", []string{"GH_TOKEN=x"}, true},
		{"GITHUB_TOKEN", []string{"GITHUB_TOKEN=x"}, true},
		{"GH_GLOBAL pat", []string{"GH_GLOBAL=pat"}, true},
		{"GH_ENTERPRISE_TOKEN", []string{"GH_ENTERPRISE_TOKEN=x"}, true},
		{"empty value", []string{"GH_TOKEN="}, false},
		{"whitespace value", []string{"GH_TOKEN=   "}, false},
		{"GH_HOST is not a credential", []string{"GH_HOST=example.com"}, false},
	}
	for _, c := range cases {
		if got := GitHubTokenPresent(c.parent); got != c.want {
			t.Errorf("%s: GitHubTokenPresent = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestBuildEnvGHGlobalOverridesToken(t *testing.T) {
	t.Parallel()
	parent := []string{
		"PATH=/bin",
		"GH_TOKEN=github-token",
		"GITHUB_TOKEN=github-token",
		"GH_GLOBAL=pat-global",
	}
	env := BuildEnv(parent, EnvSpec{
		GitHub: true,
		Extra:  []string{"GH_GLOBAL"},
	})
	m := envMap(env)
	if m["GH_GLOBAL"] != "pat-global" {
		t.Fatalf("GH_GLOBAL missing: %v", env)
	}
	if m["GH_TOKEN"] != "pat-global" || m["GITHUB_TOKEN"] != "pat-global" {
		t.Fatalf("GH_GLOBAL should win for gh: %v", env)
	}
}

func TestPrependPath(t *testing.T) {
	t.Parallel()
	sep := string(os.PathListSeparator)
	got := prependPath([]string{"HOME=/h", "PATH=/usr/bin" + sep + "/bin"}, "/staged")
	want := "PATH=/staged" + sep + "/usr/bin" + sep + "/bin"
	found := ""
	for _, e := range got {
		if len(e) >= 5 && e[:5] == "PATH=" {
			found = e
		}
	}
	if found != want {
		t.Fatalf("prependPath = %q, want %q", found, want)
	}
	// No PATH entry: prependPath must add one.
	got = prependPath([]string{"HOME=/h"}, "/staged")
	if got[len(got)-1] != "PATH=/staged" {
		t.Fatalf("prependPath added %q, want PATH=/staged", got[len(got)-1])
	}
}

func TestProvidersWithCreds(t *testing.T) {
	t.Parallel()
	env := map[string]string{"ZAI_API_KEY": "k", "OPENROUTER_API_KEY": "k"}
	got := ProvidersWithCreds(
		[]string{"anthropic", "zai", "openrouter", "github-copilot"},
		func(k string) string { return env[k] },
	)
	want := []string{"zai", "openrouter"}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
}

// TestBuildEnvBlocksLangfuseKeys: the engine's Langfuse export keys read every
// trace in the project, so a skill cannot list them as secrets, and omp never
// gets them from the base env either.
func TestBuildEnvBlocksLangfuseKeys(t *testing.T) {
	t.Parallel()
	parent := []string{
		"PATH=/bin",
		"DIEL_LANGFUSE_PUBLIC_KEY=pk-lf-x",
		"DIEL_LANGFUSE_SECRET_KEY=sk-lf-x",
		"DIEL_LANGFUSE_HOST=https://us.cloud.langfuse.com",
	}
	m := envMap(BuildEnv(parent, EnvSpec{
		Providers: []string{"anthropic"},
		Extra:     []string{"DIEL_LANGFUSE_PUBLIC_KEY", "DIEL_LANGFUSE_SECRET_KEY", "DIEL_LANGFUSE_HOST"},
	}))
	for _, k := range []string{"DIEL_LANGFUSE_PUBLIC_KEY", "DIEL_LANGFUSE_SECRET_KEY", "DIEL_LANGFUSE_HOST"} {
		if m[k] != "" {
			t.Fatalf("%s reached omp", k)
		}
	}
}

// The run's repo identity reaches every skill on Actions: seo-generator builds
// a draft link from GITHUB_SERVER_URL and GITHUB_REPOSITORY, and only the
// second was forwarded, so a GitHub Enterprise instance linked to github.com.
func TestBuildEnvPassesRepoIdentity(t *testing.T) {
	t.Parallel()
	parent := []string{"PATH=/bin", "GITHUB_REPOSITORY=o/r", "GITHUB_SERVER_URL=https://ghe.example"}
	m := envMap(BuildEnv(parent, EnvSpec{}))
	if m["GITHUB_REPOSITORY"] != "o/r" || m["GITHUB_SERVER_URL"] != "https://ghe.example" {
		t.Fatalf("repo identity missing: %v", m)
	}
}

// An Actions runner has RUNNER_TEMP and no TMPDIR: a skill writing
// $TMPDIR/t.json must not land on /t.json.
func TestBuildEnvAlwaysSetsTMPDIR(t *testing.T) {
	t.Parallel()
	if m := envMap(BuildEnv([]string{"PATH=/bin", "RUNNER_TEMP=/home/runner/work/_temp"}, EnvSpec{})); m["TMPDIR"] != "/home/runner/work/_temp" {
		t.Fatalf("TMPDIR = %q, want RUNNER_TEMP", m["TMPDIR"])
	}
	if m := envMap(BuildEnv([]string{"PATH=/bin", "TMPDIR="}, EnvSpec{})); m["TMPDIR"] != os.TempDir() {
		t.Fatalf("TMPDIR = %q, want %q", m["TMPDIR"], os.TempDir())
	}
	if m := envMap(BuildEnv([]string{"TMPDIR=/var/t", "RUNNER_TEMP=/r"}, EnvSpec{})); m["TMPDIR"] != "/var/t" {
		t.Fatalf("a set TMPDIR was replaced: %q", m["TMPDIR"])
	}
}

// TestBuildEnvGitHubCredsNeedGrant: a skill's secrets list cannot carry a
// GitHub token, the operator's gh config, or a git/ssh credential helper into
// a run that holds no repository grant. The grant is the only route.
func TestBuildEnvGitHubCredsNeedGrant(t *testing.T) {
	t.Parallel()
	parent := []string{
		"PATH=/bin",
		"GH_TOKEN=x-token-value",
		"GITHUB_TOKEN=x-token-value",
		"GH_GLOBAL=y-global-pat",
		"GH_ENTERPRISE_TOKEN=e-token-value",
		"GITHUB_ENTERPRISE_TOKEN=e-token-value",
		"GH_CONFIG_DIR=/Users/op/.config/gh",
		"GIT_ASKPASS=/usr/local/bin/askpass",
		"SSH_ASKPASS=/usr/local/bin/askpass",
		"GIT_SSH_COMMAND=ssh -i /Users/op/.ssh/id",
		"GIT_SSH=/usr/bin/ssh",
		"SSH_AUTH_SOCK=/tmp/agent.sock",
		"POSTHOG_API_KEY=ph",
	}
	var keys []string
	for _, kv := range parent[1:] {
		k, _, _ := strings.Cut(kv, "=")
		keys = append(keys, k)
	}
	m := envMap(BuildEnv(parent, EnvSpec{GitHub: false, Extra: keys}))
	for _, k := range keys {
		if k == "POSTHOG_API_KEY" {
			if m[k] != "ph" {
				t.Fatalf("ordinary secret dropped: %v", m)
			}
			continue
		}
		if _, ok := m[k]; ok {
			t.Errorf("%s reached an ungranted run through secrets", k)
		}
		if !GrantGated(k) {
			t.Errorf("GrantGated(%s) = false", k)
		}
	}
	if GrantGated("POSTHOG_API_KEY") {
		t.Error("GrantGated(POSTHOG_API_KEY) = true")
	}
	granted := envMap(BuildEnv(parent, EnvSpec{GitHub: true, Extra: keys}))
	for _, k := range []string{"GH_TOKEN", "GH_GLOBAL", "GIT_ASKPASS", "SSH_AUTH_SOCK"} {
		if granted[k] == "" {
			t.Errorf("granted run lost %s: %v", k, granted)
		}
	}
}

// TestBuildEnvModelCredentialsNeedGrant: a model-provider credential a skill
// lists in secrets reaches omp only when ModelKeys (a model_credentials grant)
// names it. The run's own provider key still arrives as the engine's
// credential, and ordinary secrets are untouched.
func TestBuildEnvModelCredentialsNeedGrant(t *testing.T) {
	t.Parallel()
	parent := []string{
		"PATH=/bin",
		"ANTHROPIC_OAUTH_TOKEN=engine-anthropic",
		"CLAUDE_CODE_OAUTH_TOKEN=cc-setup-token",
		"ANTHROPIC_API_KEY=sk-ant-key",
		"OPENROUTER_API_KEY=or-key-value",
		"OPENAI_API_KEY=oa-key-value",
		"XAI_API_KEY=xai-key-value",
		"GOOGLE_API_KEY=goog-key-value",
		"DIEL_OAUTH_ANTHROPIC=vault-blob",
		"DIEL_TOKEN_ZAI=zai-durable",
		"GITLAB_TOKEN=gl-token-value",
		"POSTHOG_API_KEY=ph",
	}
	var keys []string
	for _, kv := range parent[1:] {
		k, _, _ := strings.Cut(kv, "=")
		keys = append(keys, k)
	}
	m := envMap(BuildEnv(parent, EnvSpec{Providers: []string{"anthropic"}, Extra: keys}))
	if m["ANTHROPIC_OAUTH_TOKEN"] != "engine-anthropic" {
		t.Fatalf("the engine's own provider credential was dropped: %v", m)
	}
	for _, k := range []string{"CLAUDE_CODE_OAUTH_TOKEN", "OPENROUTER_API_KEY", "OPENAI_API_KEY", "XAI_API_KEY", "GOOGLE_API_KEY", "DIEL_OAUTH_ANTHROPIC", "DIEL_TOKEN_ZAI"} {
		if _, ok := m[k]; ok {
			t.Errorf("%s reached an ungranted run through secrets", k)
		}
		if !ModelCredential(k) {
			t.Errorf("ModelCredential(%s) = false", k)
		}
	}
	if m["POSTHOG_API_KEY"] == "" {
		t.Errorf("ordinary secret POSTHOG_API_KEY dropped: %v", m)
	}
	for _, k := range []string{"POSTHOG_API_KEY", "GITLAB_TOKEN"} {
		if ModelCredential(k) {
			t.Errorf("ModelCredential(%s) = true", k)
		}
	}
	// ANTHROPIC_API_KEY is the anthropic provider's own key, so it arrives as
	// the engine's credential whatever the grant says.
	if m["ANTHROPIC_API_KEY"] != "sk-ant-key" {
		t.Errorf("engine key ANTHROPIC_API_KEY dropped: %v", m)
	}

	granted := envMap(BuildEnv(parent, EnvSpec{Providers: []string{"openai-codex"}, Extra: keys, ModelKeys: []string{"OPENROUTER_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"}}))
	for _, k := range []string{"OPENROUTER_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"} {
		if granted[k] == "" {
			t.Errorf("granted run lost %s: %v", k, granted)
		}
	}
	// OPENAI_API_KEY is omp's openai provider's key, not codex's: a codex run
	// gets it only when the grant names it.
	for _, k := range []string{"ANTHROPIC_OAUTH_TOKEN", "XAI_API_KEY", "DIEL_OAUTH_ANTHROPIC", "OPENAI_API_KEY"} {
		if _, ok := granted[k]; ok {
			t.Errorf("%s reached a run whose grant does not name it", k)
		}
	}
}

func TestModelCredentialProviders(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"CLAUDE_CODE_OAUTH_TOKEN": "anthropic",
		"ANTHROPIC_OAUTH_TOKEN":   "anthropic",
		"OPENROUTER_API_KEY":      "openrouter",
		"OPENAI_API_KEY":          "openai,openai-codex,openai-codex-device",
		"XAI_API_KEY":             "xai,xai-oauth",
		"DIEL_OAUTH_OPENAI_CODEX": "openai-codex",
		"DIEL_TOKEN_ZAI":          "zai",
		"GOOGLE_API_KEY":          "google-gemini-cli",
		"GEMINI_API_KEY":          "google,google-gemini-cli",
		"CURSOR_API_KEY":          "cursor",
		"KIMI_API_KEY":            "kimi-code,moonshot",
		"MOONSHOT_API_KEY":        "kimi-code,moonshot",
		"GITLAB_TOKEN":            "",
		"POSTHOG_API_KEY":         "",
		// A grant names the vendor: the key of omp's own provider for it and
		// the login of the same vendor both let it through.
		"ZAI_API_KEY":               "zai,zai-coding-plan",
		"MINIMAX_API_KEY":           "minimax,minimax-code,minimax-code-cn",
		"AI_GATEWAY_API_KEY":        "ai-gateway,vercel-ai-gateway",
		"VERCEL_AI_GATEWAY_API_KEY": "vercel-ai-gateway",
	}
	for k, want := range cases {
		if got := strings.Join(ModelCredentialProviders(k), ","); got != want {
			t.Errorf("ModelCredentialProviders(%s) = %q, want %q", k, got, want)
		}
	}
}

// TestBuildEnvGitLabCredsNeedGrant: GitLab tokens and glab's stored login are
// repository credentials. A skill's secrets list forwards them only to a run
// that holds a repository grant, like the GitHub keys, while a run whose own
// provider is gitlab-duo still gets GITLAB_TOKEN as the engine's credential.
func TestBuildEnvGitLabCredsNeedGrant(t *testing.T) {
	t.Parallel()
	parent := []string{
		"PATH=/bin",
		"GITLAB_TOKEN=glpat-token-value",
		"GITLAB_ACCESS_TOKEN=glpat-access-value",
		"GITLAB_PRIVATE_TOKEN=glpat-private-value",
		"GITLAB_OAUTH_TOKEN=gl-oauth-value",
		"CI_JOB_TOKEN=ci-job-token-value",
		"GLAB_CONFIG_DIR=/Users/op/.config/glab-cli",
		"POSTHOG_API_KEY=ph",
	}
	var keys []string
	for _, kv := range parent[1:] {
		k, _, _ := strings.Cut(kv, "=")
		keys = append(keys, k)
	}
	m := envMap(BuildEnv(parent, EnvSpec{Providers: []string{"openrouter"}, Extra: keys}))
	for _, k := range keys {
		if k == "POSTHOG_API_KEY" {
			if m[k] != "ph" {
				t.Fatalf("ordinary secret dropped: %v", m)
			}
			continue
		}
		if _, ok := m[k]; ok {
			t.Errorf("%s reached an ungranted run through secrets", k)
		}
		if !GrantGated(k) {
			t.Errorf("GrantGated(%s) = false", k)
		}
	}
	granted := envMap(BuildEnv(parent, EnvSpec{Providers: []string{"openrouter"}, GitHub: true, Extra: keys}))
	for _, k := range keys {
		if granted[k] == "" {
			t.Errorf("granted run lost %s: %v", k, granted)
		}
	}
	engine := envMap(BuildEnv(parent, EnvSpec{Providers: []string{"gitlab-duo"}}))
	if engine["GITLAB_TOKEN"] != "glpat-token-value" {
		t.Errorf("a gitlab-duo run lost its own provider key: %v", engine)
	}
	// With no provider resolved every provider key is copied, but not
	// GITLAB_TOKEN without a grant.
	if _, ok := envMap(BuildEnv(parent, EnvSpec{}))["GITLAB_TOKEN"]; ok {
		t.Error("GITLAB_TOKEN reached an ungranted run with no provider resolved")
	}
	if envMap(BuildEnv(parent, EnvSpec{GitHub: true}))["GITLAB_TOKEN"] == "" {
		t.Error("a granted run with no provider resolved lost GITLAB_TOKEN")
	}
}

func TestBlockedRepoCredentialValuesCoverEveryRepoKey(t *testing.T) {
	t.Parallel()
	parent := []string{
		"GH_TOKEN=github-value-1234",
		"GITLAB_TOKEN=gitlab-value-1234",
		"GH_GLOBAL=global-value-1234",
		"OPENROUTER_API_KEY=model-value-1234",
	}
	got := BlockedRepoCredentialValues(parent)
	for _, want := range []string{"github-value-1234", "gitlab-value-1234", "global-value-1234"} {
		if !slices.Contains(got, want) {
			t.Fatalf("blocked repo credential %q missing from %v", want, got)
		}
	}
	if slices.Contains(got, "model-value-1234") {
		t.Fatal("a model credential was treated as a repo credential")
	}
}

// TestProviderKeysAreTheOnesOmpReads: a key in the environment signs in only
// the providers whose omp login reads it (omp v18.8.3). OPENAI_API_KEY is omp's
// openai provider's key, not a ChatGPT (openai-codex) login, so it neither
// counts as one nor reaches a codex run; a run whose model names openai/...
// still gets it.
func TestProviderKeysAreTheOnesOmpReads(t *testing.T) {
	t.Parallel()
	env := map[string]string{"OPENAI_API_KEY": "sk-x", "CURSOR_API_KEY": "c", "KIMI_API_KEY": "k", "XAI_API_KEY": "x", "OPENROUTER_API_KEY": "or"}
	got := ProvidersWithCreds([]string{"openai-codex", "openai-codex-device", "cursor", "kimi-code", "xai-oauth", "openrouter", "moonshot"}, func(k string) string { return env[k] })
	if want := "xai-oauth,openrouter,moonshot"; strings.Join(got, ",") != want {
		t.Fatalf("ProvidersWithCreds = %v, want %s", got, want)
	}
	parent := []string{"PATH=/bin", "OPENAI_API_KEY=sk-x"}
	if v := envMap(BuildEnv(parent, EnvSpec{Providers: []string{"openai-codex"}}))["OPENAI_API_KEY"]; v != "" {
		t.Fatalf("a codex run got OPENAI_API_KEY")
	}
	if v := envMap(BuildEnv(parent, EnvSpec{Providers: []string{"openai"}}))["OPENAI_API_KEY"]; v != "sk-x" {
		t.Fatalf("an openai/... run lost OPENAI_API_KEY")
	}
}
