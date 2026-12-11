package skill

import (
	"slices"
	"testing"
)

// SecretEnv never hands a run a reserved env name (#516), set or not, and
// never reports one as a missing required secret. A plain skill secret and
// the GitHub tokens a grant decides on still pass.
func TestSecretEnvSkipsReservedNames(t *testing.T) {
	reserved := []string{
		"PATH", "HOME", "USER", "SHELL", "TMPDIR", "PWD", "IFS", "BASH_ENV", "ENV",
		"NODE_OPTIONS", "PYTHONPATH", "PYTHONSTARTUP", "PERL5OPT", "RUBYOPT",
		"TELEGRAM_BOT_TOKEN", "SLACK_WEBHOOK_URL",
		"GITHUB_ACTIONS", "RUNNER_TEMP", "ACTIONS_RUNTIME_TOKEN",
		"DIEL_JOB_DEADLINE", "DIEL_WORKSPACE",
		"GIT_DIR", "GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0",
		"INPUT_TOKEN", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES",
	}
	for _, k := range []string{"RUNNER_TEMP", "DIEL_JOB_DEADLINE", "GIT_DIR", "LD_PRELOAD", "NODE_OPTIONS"} {
		t.Setenv(k, "placeholder-"+k)
	}
	t.Setenv("FAKE_API_KEY", "placeholder-fake")
	t.Setenv("GH_TOKEN", "placeholder-gh")
	t.Setenv("GITHUB_TOKEN", "placeholder-github")
	t.Setenv("GITHUB_ENTERPRISE_TOKEN", "placeholder-ghe")
	extra, missing := SecretEnv(append([]string{"FAKE_API_KEY", "GH_TOKEN?", "GITHUB_TOKEN?", "GITHUB_ENTERPRISE_TOKEN?"}, reserved...))
	for _, n := range reserved {
		if slices.Contains(extra, n) || slices.Contains(missing, n) {
			t.Errorf("SecretEnv returned reserved %s: extra=%v missing=%v", n, extra, missing)
		}
	}
	if want := []string{"FAKE_API_KEY", "GH_TOKEN", "GITHUB_TOKEN", "GITHUB_ENTERPRISE_TOKEN"}; !slices.Equal(extra, want) {
		t.Fatalf("extra = %v, want %v", extra, want)
	}
	if len(missing) != 0 {
		t.Fatalf("missing = %v", missing)
	}
	// It is no name rule: the operator still names engine secrets.
	if !ValidSecretName("DIEL_UPDATE_TOKEN") {
		t.Fatal("DIEL_UPDATE_TOKEN must stay a valid secret name")
	}
}
