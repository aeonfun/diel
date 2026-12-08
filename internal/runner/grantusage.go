package runner

import (
	"slices"
	"time"

	"github.com/aeonfun/aeon-next/internal/capability"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// toolGrantNames returns the grants that authorize the write-capable tools on a
// run's approved surface, each grant once. It resolves a tool's capability and
// target the same way enforceToolCaps and CapGranted do, so the grant counted
// is the grant that let the tool through. Repository capabilities are left out:
// githubGranted already counts the repository grant when it forwards the token.
func toolGrantNames(cfg *config.File, approved []string, exec string, now time.Time) []string {
	capByServer := map[string]string{}
	for _, s := range cfg.Tools.Servers {
		if s.Capability != "" {
			capByServer[s.Name] = s.Capability
		}
	}
	seenCap := map[string]bool{}
	seen := map[string]bool{}
	var names []string
	for _, t := range approved {
		need := capability.Required(t, capByServer[toolServer(cfg, t)])
		if need == "" || !capability.IsWrite(need) || seenCap[need] ||
			need == "repository_read" || need == "repository_write" {
			continue
		}
		seenCap[need] = true
		targets := cfg.CapTargets(need, "")
		if len(targets) == 0 {
			targets = []string{""}
		}
		for _, tgt := range targets {
			name := cfg.FindGrant(config.GrantWant{Cap: need, Runtime: exec, Provider: cfg.OMP.Provider, Target: tgt}, now)
			if name != "" && !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	return names
}

// chargeToolGrants counts one action against max_daily_actions for every grant
// that put a write-capable tool (computer_use, deploy, publish, payment, sign,
// refund, onchain_transfer, account_settings) on this run's surface, so those
// caps bound runs the way the notification and repository grants already do.
// A grant that also authorizes the run's repository access is skipped here,
// since githubGranted counts it, so one run never costs a grant two actions.
func chargeToolGrants(cfg *config.File, sk *skill.Skill, approved []string, exec string, now time.Time) {
	names := toolGrantNames(cfg, approved, exec, now)
	if len(names) == 0 {
		return
	}
	repo := githubGrantName(cfg, sk, now)
	for _, name := range names {
		if name == repo {
			continue
		}
		_ = config.IncrDaily(cfg.WorkspaceDir, name, now)
	}
}

// chargeModelGrants counts one action for each model_credentials grant that
// forwarded a credential to this run, skipping a grant the repository or tool
// charges count, so one run never costs a grant two actions. It runs before
// chargeToolGrants, while those grants still resolve below their daily cap.
func chargeModelGrants(cfg *config.File, sk *skill.Skill, grants, approved []string, exec string, now time.Time) {
	if len(grants) == 0 {
		return
	}
	counted := toolGrantNames(cfg, approved, exec, now)
	counted = append(counted, githubGrantName(cfg, sk, now))
	for _, name := range grants {
		if slices.Contains(counted, name) {
			continue
		}
		_ = config.IncrDaily(cfg.WorkspaceDir, name, now)
	}
}
