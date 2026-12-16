package secrets

import (
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/diel/internal/skill"
)

// No config puts a repo-writing or engine secret into the run job: every
// outbound mode crossed with every repository grant, for skills that list the
// GitHub token names and the engine's own secrets. A skill granted repository
// access on Actions gets GH_GLOBAL only from CrossRepoSecret.
func TestRunJobNeverNamesEngineSecrets(t *testing.T) {
	list := []*skill.Skill{
		sk("writer", "actions", []string{"repository_write"}, "GH_TOKEN", "GITHUB_TOKEN?"),
		sk("reader", "any", []string{"repository_read"}, "GH_GLOBAL?"),
		sk("greedy", "actions", []string{"repository_write", "repository_read"},
			"GH_OPERATOR_TOKEN?", "DIEL_UPDATE_TOKEN?", "DIEL_SOURCE_TOKEN?", "DIEL_APPROVAL_BOT_TOKEN?",
			"DIEL_OUTBOUND_KEY?", "DIEL_OUTBOUND_BOT_TOKEN?", "GH_GLOBAL?"),
	}
	grants := map[string]string{
		"none":  "",
		"read":  "[grants.r]\ncapabilities = [\"repository_read\"]\n",
		"write": "[grants.w]\ncapabilities = [\"repository_write\"]\n",
		"both":  "[grants.b]\ncapabilities = [\"repository_read\", \"repository_write\"]\n",
	}
	raw := templateWorkflow(t)
	for _, mode := range []string{"off", "approve", "on"} {
		for g, grant := range grants {
			cfg := testCfg(t, "[scheduler]\nowner = \"actions\"\n[security]\noutbound = \""+mode+"\"\n"+grant)
			items := RequiredFor(cfg, list, "acme/inst", time.Now().UTC())
			out, names, _, err := SyncParts(raw, cfg, items)
			if err != nil {
				t.Fatalf("%s/%s: %v", mode, g, err)
			}
			if bad := RunJobEngineSecrets(out); len(bad) > 0 {
				t.Fatalf("%s/%s: the run job names %v (block %v)", mode, g, bad, names)
			}
			for _, n := range names {
				if n == "GH_OPERATOR_TOKEN" || strings.HasPrefix(n, "DIEL_") {
					t.Fatalf("%s/%s: block maps %s", mode, g, n)
				}
			}
			if p := RunJobSecretsProblem(out); p != "" {
				t.Fatalf("%s/%s: %s", mode, g, p)
			}
			lines := strings.Split(string(out), "\n")
			s, e := jobLines(lines, RunJob)
			if run := strings.Join(lines[s:e], "\n"); strings.Contains(run, "secrets.GH_GLOBAL") {
				t.Fatalf("%s/%s: run job reads secrets.GH_GLOBAL", mode, g)
			}
			if mode == "on" && g != "none" && !strings.Contains(string(out), "GH_GLOBAL: ${{ secrets."+CrossRepoSecret+" }}") {
				t.Fatalf("%s/%s: a granted skill's GitHub token is not mapped from %s", mode, g, CrossRepoSecret)
			}
		}
	}
}

// A workflow whose run job names GH_GLOBAL or the operator PAT (an older
// block, a hand edit) is flagged, and a sync removes those lines.
func TestStripRunJobEngineSecrets(t *testing.T) {
	raw := string(templateWorkflow(t))
	raw = strings.Replace(raw, "          # diel:skill-secrets begin\n",
		"          GH_OPERATOR_TOKEN: ${{ secrets.GH_OPERATOR_TOKEN }}\n          # diel:skill-secrets begin\n          GH_GLOBAL: ${{ secrets.GH_GLOBAL }}\n", 1)
	if got := RunJobEngineSecrets([]byte(raw)); strings.Join(got, ",") != "GH_GLOBAL,GH_OPERATOR_TOKEN" {
		t.Fatalf("RunJobEngineSecrets = %v", got)
	}
	if RunJobSecretsProblem([]byte(raw)) == "" {
		t.Fatal("no problem reported")
	}
	cfg := testCfg(t, "")
	out, _, ch, err := SyncParts([]byte(raw), cfg, nil)
	if err != nil || !ch.EngineSecrets && !ch.Secrets {
		t.Fatalf("sync: %+v %v", ch, err)
	}
	if got := RunJobEngineSecrets(out); len(got) > 0 {
		t.Fatalf("after sync the run job still names %v", got)
	}
	if !strings.Contains(string(out), "GH_GLOBAL: ${{ secrets.GH_GLOBAL }}") {
		t.Fatal("the dispatch job's GH_GLOBAL was removed too")
	}
}
