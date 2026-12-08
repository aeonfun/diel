package doctor

import (
	"testing"

	"github.com/aeonfun/aeon-next/internal/skill"
)

// doctor names the skill and each reserved env name it lists in secrets
// (#516); a plain secret, a granted GitHub token and a disabled skill are not
// flagged.
func TestReservedSecretFindings(t *testing.T) {
	list := []*skill.Skill{
		{Name: "bad", Enabled: true, Secrets: []string{"FAKE_API_KEY", "PATH", "RUNNER_TEMP?", "AEON_JOB_DEADLINE", "GH_TOKEN?"}},
		{Name: "fine", Enabled: true, Secrets: []string{"FAKE_API_KEY", "GITHUB_ENTERPRISE_TOKEN?"}},
		{Name: "off", Enabled: false, Secrets: []string{"LD_PRELOAD"}},
	}
	f := reservedSecretFindings(list)
	if len(f) != 1 || !has(f, "warn", "skill bad") || !has(f, "warn", "PATH, RUNNER_TEMP, AEON_JOB_DEADLINE") {
		t.Fatalf("expected one warning naming bad and its reserved names:\n%s", msgs(f))
	}
	if has(f, "warn", "FAKE_API_KEY") || has(f, "warn", "GH_TOKEN") || has(f, "warn", "LD_PRELOAD") {
		t.Fatalf("flagged a name that is not reserved or a disabled skill:\n%s", msgs(f))
	}
}
