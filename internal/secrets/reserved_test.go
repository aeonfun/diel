package secrets

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/skill"
)

// reservedSamples are one env name per reserved exact name and prefix (#516).
var reservedSamples = []string{
	"PATH", "HOME", "USER", "SHELL", "TMPDIR", "PWD", "IFS", "BASH_ENV", "ENV",
	"NODE_OPTIONS", "PYTHONPATH", "PYTHONSTARTUP", "PERL5OPT", "RUBYOPT",
	"TELEGRAM_BOT_TOKEN", "TELEGRAM_CHAT_ID", "TELEGRAM_APPROVER_IDS", "SLACK_WEBHOOK_URL",
	"GITHUB_ACTIONS", "RUNNER_TEMP", "ACTIONS_RUNTIME_TOKEN",
	"AEON_JOB_DEADLINE", "AEON_WORKSPACE", "AEON_UPDATE_TOKEN",
	"GIT_DIR", "GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0",
	"INPUT_TOKEN", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES",
}

// A skill.toml that lists env names the shell, the runner, git or the engine
// reads gets none of them mapped into the Run skill step: unset, each would be
// an empty value overriding the real one (an empty PATH breaks the step, an
// empty AEON_JOB_DEADLINE disables the tick budget). Its own secret is
// still mapped (#516).
func TestReservedNamesNeverReachTheWorkflow(t *testing.T) {
	cfg := testCfg(t, "")
	list := []*skill.Skill{sk("bad", "actions", nil, append([]string{"FAKE_API_KEY"}, reservedSamples...)...)}
	items := RequiredFor(cfg, list, "acme/inst", time.Now().UTC())
	for _, it := range items {
		if it.Kind == KindSkill && slices.Contains(it.Skills, "bad") && it.Name != "FAKE_API_KEY" {
			t.Errorf("RequiredFor lists reserved %s as the skill's secret: %+v", it.Name, it)
		}
	}
	if got := BlockNames(items, ParseWorkflow(templateWorkflow(t))); !slices.Equal(got, []string{"FAKE_API_KEY"}) {
		t.Fatalf("workflow block maps %v, want [FAKE_API_KEY]", got)
	}

	// BlockNames drops a reserved name even when a caller builds the item.
	forged := []Item{
		{Name: "FAKE_API_KEY", Secret: "FAKE_API_KEY", Kind: KindSkill, Actions: true},
		{Name: "PATH", Secret: "PATH", Kind: KindSkill, Actions: true},
		{Name: "AEON_JOB_DEADLINE", Secret: "AEON_JOB_DEADLINE", Kind: KindSkill, Actions: true},
	}
	if got := BlockNames(forged, nil); !slices.Equal(got, []string{"FAKE_API_KEY"}) {
		t.Fatalf("BlockNames(forged) = %v", got)
	}
	out, names, _, err := Sync(templateWorkflow(t), cfg, items)
	if err != nil {
		t.Fatal(err)
	}
	_, block, _ := strings.Cut(string(out), BlockBegin)
	block, _, _ = strings.Cut(block, BlockEnd)
	for _, n := range reservedSamples {
		if slices.Contains(names, n) || strings.Contains(block, n+":") {
			t.Fatalf("synced workflow block maps %s:\n%s", n, block)
		}
	}
	if !strings.Contains(block, "FAKE_API_KEY: ${{ secrets.FAKE_API_KEY }}") {
		t.Fatalf("block lacks FAKE_API_KEY:\n%s", block)
	}
}

// The GitHub tokens a grant decides on keep today's handling: GH_TOKEN and
// GITHUB_TOKEN become the GH_GLOBAL PAT for a granted skill, the enterprise
// token is a repository-gated skill secret.
func TestReservedPrefixesKeepGrantedGitHubTokens(t *testing.T) {
	cfg := testCfg(t, `
[security]
outbound = "on"
[grants.repo]
capabilities = ["repository_read"]
`)
	list := []*skill.Skill{sk("scan", "actions", []string{"repository_read"}, "GH_TOKEN?", "GITHUB_TOKEN?", "GITHUB_ENTERPRISE_TOKEN?")}
	items := byName(RequiredFor(cfg, list, "acme/inst", time.Now().UTC()))
	if it := items["GH_GLOBAL"]; !it.Actions || it.Gate != GateRepository {
		t.Fatalf("GH_GLOBAL = %+v", it)
	}
	if it := items["GITHUB_ENTERPRISE_TOKEN"]; !it.Actions || it.Gate != GateRepository {
		t.Fatalf("GITHUB_ENTERPRISE_TOKEN = %+v", it)
	}
	if _, ok := items["GITHUB_TOKEN"]; ok {
		t.Fatal("GITHUB_TOKEN is github.token, never a repo secret")
	}
}
