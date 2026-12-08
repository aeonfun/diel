package due

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scaffold"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// Owner resolves which executor ("actions" or "local") owns the instance's
// scheduled work: it runs the skills that may run anywhere, drains the outbox
// items no executor stamped, and polls Telegram approvals. The same instance
// repo can tick on Actions and on a laptop daemon at once, and nothing claims a
// slot across machines, so exactly one of them must schedule a skill. why says
// where the answer came from, for doctor and status.
//
// [scheduler] owner wins. Unset, a tick on Actions is the owner (its workflow is
// what is running), and elsewhere the owner is Actions when the repository root
// holds the scaffolded workflow and origin is on GitHub, else this machine, so a
// laptop-only instance keeps running its schedule. Both machines must reach the
// same answer, so every form of a GitHub origin counts (gitpub.IsGitHubRemote:
// www, ssh.github.com, ghe.com, an ssh config alias); a self-hosted GitHub
// Enterprise Server origin cannot be recognized and needs the owner set, which
// doctor warns about. An ssh alias origin whose `ssh -G` did not answer in
// time is unknown, not "not GitHub": with the workflow present it is assumed
// to be GitHub, since the workflow is there to be ticked by Actions and a
// slow ssh must not make the laptop schedule alongside it (#555).
func Owner(cfg *config.File) (owner, why string) {
	if o := cfg.Scheduler.Owner; o != "" {
		return o, "[scheduler] owner"
	}
	if ledger.CurrentExecutor() == "actions" {
		return "actions", "default: this tick runs on GitHub Actions"
	}
	wf := filepath.Join(scaffold.RepoRoot(cfg.WorkspaceDir), ".github", "workflows", "aeon.yml")
	if _, err := os.Stat(wf); err == nil {
		origin := gitpub.OriginURL(cfg.WorkspaceDir)
		github, known := gitpub.GitHubRemoteKnown(origin)
		if github {
			return "actions", "default: the Actions workflow is present and origin is on GitHub"
		}
		if !known {
			return "actions", fmt.Sprintf("default: workflow present; ssh -G for %s did not answer, assuming GitHub", gitpub.RemoteHost(origin))
		}
	}
	return "local", "default: no Actions workflow with a GitHub origin"
}

// OwnsSchedule reports whether this process runs on the executor that owns
// scheduled work.
func OwnsSchedule(cfg *config.File) bool {
	owner, _ := Owner(cfg)
	return owner == ledger.CurrentExecutor()
}

// RunsOn reports whether executor exec schedules s: a skill pinned to a
// runtime only there, any other only on owner. A run asked for by hand is not
// filtered; the runner's runtime gate still refuses a pinned skill elsewhere.
func RunsOn(s *skill.Skill, exec, owner string) bool {
	switch s.Runtime {
	case "local", "actions":
		return s.Runtime == exec
	}
	return exec == owner
}
