package doctor

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/aeonfun/diel/internal/auth"
	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/gitpub"
	"github.com/aeonfun/diel/internal/secrets"
	"github.com/aeonfun/diel/internal/setup"
	"github.com/aeonfun/diel/internal/skill"
)

// repoSecretNames lists the repo's secret names for secretFindings; tests
// replace it. It returns nil when the repo cannot be checked.
var repoSecretNames = func(repo string) map[string]bool {
	if _, err := exec.LookPath("gh"); err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	names, err := secrets.GHRepoSecrets(ctx, repo)
	if err != nil {
		return nil
	}
	return names
}

// sourcePrivate says whether the engine source repo is private (known false
// when gh cannot tell); tests replace it.
var sourcePrivate = func(repo string) (private, known bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	return secrets.RepoPrivate(ctx, repo)
}

// localLogins lists the providers this machine logs in to without the login's
// env var (secrets.LoggedIn); tests replace it.
var localLogins = secrets.LoggedIn

// secretFindings checks the secrets the enabled skills, channels and login
// need where they run (secrets.Required): set on this machine for a local
// run, on the repo and mapped by the workflow for an Actions run. A skill
// secret the workflow does not map is dropped silently on Actions when it is
// optional, so that is warned about too. The repo is read with `gh` (names
// only) when it is on PATH and origin is on GitHub.
func secretFindings(cfg *config.File, list []*skill.Skill) []Finding {
	repo := gitpub.OriginRepo(cfg.WorkspaceDir)
	items := secrets.RequiredFor(cfg, list, repo, time.Now().UTC())
	if len(items) == 0 {
		return nil
	}
	onActions := os.Getenv("GITHUB_ACTIONS") == "true"
	var out []Finding
	if !onActions {
		// pass keeps this machine and the repo in step, so a workspace with no
		// GitHub origin and no pass store set up has nothing to keep in step.
		if f, ok := passFinding(cfg); ok && (repo != "" || secrets.Prefix(cfg) != "") {
			out = append(out, f)
		}
		var loggedIn map[string]bool
		if secrets.LoginUnsetHere(cfg.WorkspaceDir, items) {
			loggedIn = localLogins(cfg)
		}
		for _, it := range items {
			// Channel keys have their own check above.
			if !it.Local || it.Optional || it.Kind == secrets.KindChannel || secrets.LocalSource(cfg.WorkspaceDir, it) != "" {
				continue
			}
			if it.Kind == secrets.KindLogin {
				// The omp vault (or a durable token) logs a local run in;
				// the repo secret is checked below for Actions.
				if loggedIn[auth.CanonicalProvider(it.Note)] {
					continue
				}
				out = append(out, Finding{"warn", fmt.Sprintf("model login %s is not signed in on this machine (no omp login, no %s), so a local run cannot start; run `diel auth login %s`", it.Note, it.Name, it.Note)})
				continue
			}
			out = append(out, Finding{"warn", fmt.Sprintf("secret %s (needed by %s) is unset on this machine, so a local run of it skips; store it with `diel secrets set %s` (value on stdin; it goes to pass, daemon.env and the repo)", it.Name, it.By(), it.Name)})
		}
	}
	var wf *secrets.Workflow
	if raw, err := os.ReadFile(secrets.WorkflowPath(cfg.WorkspaceDir)); err == nil {
		wf = secrets.ParseWorkflow(raw)
	}
	var names map[string]bool
	if !onActions && setup.ValidRepoSlug(repo) && strings.Contains(gitpub.OriginURL(cfg.WorkspaceDir), "github.com") {
		names = repoSecretNames(repo)
	}
	src := strings.TrimSpace(cfg.Actions.SourceRepo)
	if names != nil && setup.ValidRepoSlug(src) && slices.ContainsFunc(items, func(it secrets.Item) bool { return it.Name == secrets.SourceToken }) {
		private, known := sourcePrivate(src)
		items = secrets.ApplySourceVisibility(items, src, private, known)
	}
	var undelivered, missing []string
	for _, it := range items {
		if !it.Actions {
			continue
		}
		if it.Name == "GH_GLOBAL" && it.Kind == secrets.KindSkill {
			delivered := wf == nil || wf.Delivers(it)
			onRepo := names == nil || names[secrets.CrossRepoSecret]
			if !delivered || !onRepo {
				out = append(out, Finding{"warn", fmt.Sprintf("skill %s holds a repository grant and asks for a GitHub token, but on Actions it gets only github.token, which only reads this repo: %s is %s. Work on other repos (advisories, PRs, reads of private repos) fails there. Store a PAT that cannot push to this repository (a machine account's, or a fine-grained token that leaves this repository out; the %s job refuses the tick otherwise), then `diel secrets push %s`", it.By(), secrets.CrossRepoSecret, ghGlobalGap(delivered, onRepo), secrets.CrossRepoCheckJob, secrets.CrossRepoSecret)})
			}
			continue
		}
		if wf != nil && it.Kind == secrets.KindSkill && !wf.Delivers(it) {
			undelivered = append(undelivered, it.Name)
		}
		if names != nil && !it.Optional && !anyOf(names, wf.RepoSecrets(it)) {
			if it.Name == secrets.SourceToken {
				out = append(out, Finding{"warn", fmt.Sprintf("the engine source repo %s is private and repo %s has no %s (or %s), so the Actions build cannot check it out; %s. Store it in pass, then `diel secrets push %s --from pass`", src, repo, secrets.SourceToken, strings.Join(secrets.SourceFallbacks, " or "), secrets.SourceHint(src), secrets.SourceToken)})
				continue
			}
			missing = append(missing, it.Secret)
		}
	}
	if names != nil && cfg.Maintenance.AllowPRs && cfg.Channels.Telegram.Enabled && !names[secrets.ApprovalBotSecret] && slices.ContainsFunc(items, func(it secrets.Item) bool { return it.Actions }) {
		out = append(out, Finding{"warn", fmt.Sprintf("repo %s has no %s, so the self-evolution pull requests the prs job opens are not merged from Telegram on Actions: merge or close them on GitHub. To approve from Telegram, create a second bot for approvals only, start a chat with it, and `diel secrets push %s`", repo, secrets.ApprovalBotSecret, secrets.ApprovalBotSecret)})
	}
	if len(undelivered) > 0 {
		out = append(out, Finding{"warn", fmt.Sprintf("the workflow's Run skill step does not map %s, which enabled skills list in secrets, so Actions runs never get them; run `diel secrets workflow` and commit .github/workflows/diel.yml", strings.Join(undelivered, ", "))})
	}
	if len(missing) > 0 {
		out = append(out, Finding{"warn", fmt.Sprintf("repo %s has no secret %s, which an Actions run needs; push them from this machine with `diel secrets push --missing` (see `diel secrets status`)", repo, strings.Join(missing, ", "))})
	}
	return out
}

func ghGlobalGap(delivered, onRepo bool) string {
	switch {
	case !delivered && !onRepo:
		return "not a repo secret and not mapped by the workflow"
	case !delivered:
		return "not mapped by the workflow (run `diel secrets workflow`)"
	default:
		return "not a repo secret"
	}
}

func anyOf(set map[string]bool, names []string) bool {
	for _, n := range names {
		if set[n] {
			return true
		}
	}
	return false
}

// passFinding warns when pass is not this instance's secret store, or when
// a pass change would not reach the repo on its own.
func passFinding(cfg *config.File) (Finding, bool) {
	fix := "run `diel secrets init`"
	switch {
	case secrets.Prefix(cfg) == "":
		return Finding{"warn", "secrets are not kept in pass, so nothing keeps this machine and the repo in step; " + fix + " (pass becomes the store and every change reaches the repo)"}, true
	case secrets.PassProblem() != "":
		return Finding{"warn", secrets.PassProblem() + ", so [secrets] pass_prefix has no store; " + fix}, true
	case !secrets.HookInstalled(secrets.PassStoreDir()) || !secrets.Registered(cfg.WorkspaceDir):
		return Finding{"warn", "pass changes under " + secrets.Prefix(cfg) + " do not reach the repo on their own (no pass hook for this workspace); " + fix + ", or send them with `diel secrets sync`"}, true
	}
	return Finding{}, false
}
