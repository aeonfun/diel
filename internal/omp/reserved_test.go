package omp

import (
	"strings"
	"testing"
)

func TestReservedEnvName(t *testing.T) {
	t.Parallel()
	for _, n := range []string{
		"PATH", "HOME", "USER", "SHELL", "TMPDIR", "PWD", "IFS", "BASH_ENV", "ENV",
		"NODE_OPTIONS", "PYTHONPATH", "PYTHONSTARTUP", "PERL5OPT", "RUBYOPT",
		"TELEGRAM_BOT_TOKEN", "TELEGRAM_CHAT_ID", "TELEGRAM_APPROVER_IDS", "SLACK_WEBHOOK_URL",
		"GITHUB_ACTIONS", "RUNNER_TEMP", "ACTIONS_RUNTIME_TOKEN", "AEON_JOB_DEADLINE",
		"AEON_UPDATE_TOKEN", "GIT_DIR", "GIT_CONFIG_COUNT", "INPUT_TOKEN", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES",
	} {
		if !ReservedEnvName(n) {
			t.Errorf("%s is not reserved", n)
		}
	}
	// Credentials a grant decides on, and plain skill secrets, are not.
	for _, n := range []string{
		"GH_TOKEN", "GITHUB_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "GH_ENTERPRISE_TOKEN",
		"GIT_ASKPASS", "GIT_SSH", "GIT_SSH_COMMAND", "AEON_TOKEN_OPENAI_CODEX",
		"AEON_OAUTH_ANTHROPIC", "FAKE_API_KEY", "PATHFINDER_KEY", "HOMEBREW_TOKEN",
	} {
		if ReservedEnvName(n) {
			t.Errorf("%s is reserved", n)
		}
	}
}

// A reserved name a skill lists is never forwarded from the parent, nor
// masked as a declared secret.
func TestBuildEnvDropsReservedExtra(t *testing.T) {
	t.Parallel()
	parent := []string{"PATH=/usr/bin", "LD_PRELOAD=/tmp/evil.so", "NODE_OPTIONS=--require=/tmp/x.js", "AEON_JOB_DEADLINE=1700000000", "FAKE_API_KEY=placeholder-fake"}
	env := strings.Join(BuildEnv(parent, EnvSpec{Providers: []string{}, Extra: []string{"LD_PRELOAD", "NODE_OPTIONS", "AEON_JOB_DEADLINE", "FAKE_API_KEY"}}), "\n")
	for _, k := range []string{"LD_PRELOAD", "NODE_OPTIONS", "AEON_JOB_DEADLINE"} {
		if strings.Contains(env, k+"=") {
			t.Fatalf("%s forwarded:\n%s", k, env)
		}
	}
	if !strings.Contains(env, "FAKE_API_KEY=placeholder-fake") || !strings.Contains(env, "PATH=/usr/bin") {
		t.Fatalf("env = %s", env)
	}
	vals := SecretValues(parent, EnvSpec{Providers: []string{}, Extra: []string{"PATH", "NODE_OPTIONS", "FAKE_API_KEY"}})
	if strings.Join(vals, ",") != "placeholder-fake" {
		t.Fatalf("SecretValues = %v", vals)
	}
}
