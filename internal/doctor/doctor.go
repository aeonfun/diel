package doctor

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aeonfun/diel/internal/auth"
	"github.com/aeonfun/diel/internal/capability"
	"github.com/aeonfun/diel/internal/computeruse"
	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/configtrust"
	"github.com/aeonfun/diel/internal/daemon"
	"github.com/aeonfun/diel/internal/due"
	"github.com/aeonfun/diel/internal/gitpub"
	"github.com/aeonfun/diel/internal/gitsafe"
	"github.com/aeonfun/diel/internal/ledger"
	"github.com/aeonfun/diel/internal/omp"
	"github.com/aeonfun/diel/internal/outbound"
	"github.com/aeonfun/diel/internal/providerpause"
	"github.com/aeonfun/diel/internal/remedy"
	"github.com/aeonfun/diel/internal/retrieval"
	"github.com/aeonfun/diel/internal/sandbox"
	"github.com/aeonfun/diel/internal/scaffold"
	"github.com/aeonfun/diel/internal/scope"
	"github.com/aeonfun/diel/internal/secrets"
	"github.com/aeonfun/diel/internal/setup"
	"github.com/aeonfun/diel/internal/skill"
	"github.com/aeonfun/diel/internal/tickwatch"
	"github.com/aeonfun/diel/internal/toolchain"
	"github.com/robfig/cron/v3"
)

type Finding struct {
	Level string
	Msg   string
}

// hasAuth reports whether any model provider can be reached. A var so tests
// stand in a login instead of reading this machine's.
var hasAuth = auth.HasAuth

// hasLogin reports whether one provider has a key or login a run can use. A
// var so tests stand in logins.
var hasLogin = auth.HasLogin

// disabledLogin is why omp disabled the profile's login for a provider ("" =
// none disabled). A var so tests stand it in.
var disabledLogin = auth.DisabledLogin

// scheduledOnActions reports whether this is a machine whose workspace's
// schedule runs on Actions and none of it here: its runs use the repo's
// secrets, so a missing login here only stops a run by hand on this machine.
// An enabled skill pinned to runtime = "local" is still scheduled here
// (due.RunsOn), so then it is false.
func scheduledOnActions(cfg *config.File) bool {
	if ledger.CurrentExecutor() != "local" {
		return false
	}
	owner, _ := due.Owner(cfg)
	if owner != "actions" {
		return false
	}
	list, err := skill.List(cfg.WorkspaceDir, cfg)
	if err != nil {
		return false
	}
	for _, s := range list {
		if s.Enabled && due.RunsOn(s, "local", owner) {
			return false
		}
	}
	return true
}

// credentialFindings is doctor's first check: is there a key or login for
// the provider every run goes to. An error (every run is refused) on the
// machine that runs the schedule; a note on a machine whose schedule runs on
// Actions, where only a run by hand here needs it.
func credentialFindings(cfg *config.File) []Finding {
	level, why := "error", ", so every run is refused: "
	if scheduledOnActions(cfg) {
		level, why = "note", " on this machine; the schedule runs on GitHub Actions with the repo's secrets, so this only stops a run by hand here: "
	}
	if !hasAuth(cfg) {
		return []Finding{{level, remedy.NotSignedIn + why + remedy.NoCredentialsFor(cfg.OMP.Provider, remedy.Current())}}
	}
	p := auth.CanonicalProvider(cfg.OMP.Provider)
	if p == "" || p == "auto" || !auth.KnownProvider(p) || hasLogin(cfg, p) {
		return nil
	}
	// A login to another provider does not help: every run goes to the one
	// [omp] provider names. The login is looked up under [omp] profile (a
	// migrated MiniAeon workspace keeps "miniaeon"), so say which, and
	// whether omp holds one there it disabled.
	what := "no " + p + " key or login (omp profile " + strconv.Quote(auth.Profile(cfg))
	if cause := disabledLogin(cfg, p); cause != "" {
		what += ": its " + p + " login there was disabled by omp, " + cause
	}
	return []Finding{{level, what + ")" + why + remedy.NoCredentialsFor(p, remedy.Current())}}
}

func Run(cfg *config.File) []Finding {
	var out []Finding
	ws := cfg.WorkspaceDir
	// First, since it is the one thing that stops every run.
	out = append(out, credentialFindings(cfg)...)
	out = append(out, sqliteFindings(omp.HasSQLite(), omp.SQLiteInstall)...)
	need := []string{"diel.toml", "AGENTS.md", "STRATEGY.md", "skills/heartbeat/SKILL.md"}
	for _, p := range need {
		if _, err := os.Stat(filepath.Join(ws, p)); err != nil {
			out = append(out, Finding{"warn", "missing " + p})
		}
	}
	// GitHub only runs a workflow committed at the repository root, which is not
	// the workspace when Diel is deployed in a subdirectory. Check it there,
	// not under the workspace, so a subdir deploy is not warned for a file that
	// is correctly at the root.
	wf := filepath.Join(scaffold.RepoRoot(ws), ".github", "workflows", "diel.yml")
	if _, err := os.Stat(wf); err != nil {
		out = append(out, Finding{"warn", "missing .github/workflows/diel.yml"})
	}
	out = append(out, actionsInstanceFindings(cfg, wf)...)
	out = append(out, protectedFolderFindings(ws, runtime.GOOS)...)
	if b, err := os.ReadFile(filepath.Join(ws, "STRATEGY.md")); err == nil && len(strings.TrimSpace(string(b))) < 20 {
		out = append(out, Finding{"warn", "STRATEGY.md is still a stub; write priorities before enabling more skills"})
	}
	// Report which omp a run resolves and at what version, not merely that one
	// exists. Diel's behaviour is version-specific (v18.1.11 silently drops
	// a headlessly-configured MCP server, #189/#194) and the run records the
	// version only after it has already used it, so an unreported mismatch is
	// invisible until it produces a wrong result.
	r := omp.Inspect(cfg.OMP.Binary)
	configuredBinary := strings.TrimSpace(cfg.OMP.Binary)
	if configuredBinary != "" && r.Path != "" && (filepath.IsAbs(configuredBinary) || strings.ContainsAny(configuredBinary, `/\\`)) && filepath.Clean(configuredBinary) != filepath.Clean(r.Path) {
		out = append(out, Finding{"warn", fmt.Sprintf("configured omp binary path %s is not used; Diel resolves %s from %s first. Set %s to choose a binary deliberately.", configuredBinary, r.Path, r.Source, omp.PathEnv)})
	}
	switch {
	case r.Path == "":
		out = append(out, Finding{"error", "omp binary not on PATH; run `diel omp setup` to fetch the pinned " + omp.PinnedVersion})
	case r.Err != nil:
		out = append(out, Finding{"warn", fmt.Sprintf("omp at %s did not report a version (%v); Diel is pinned to %s", r.Path, r.Err, r.Pinned)})
	case !r.Matches:
		out = append(out, Finding{"warn", fmt.Sprintf("omp %s resolved from %s (%s) but Diel is pinned to %s; behaviour differs between omp versions, so a run can fail or silently misbehave in ways this version was never tested against. Run `diel omp setup` to use the pinned build, or set %s deliberately.", r.Version, r.Source, r.Path, r.Pinned, omp.PathEnv)})
	default:
		out = append(out, Finding{"ok", fmt.Sprintf("omp %s (%s), matches the pin", r.Version, r.Source)})
	}
	out = append(out, modelFindings(cfg)...)
	if cfg.Heartbeat.Enabled && !cfg.Skill("monolith").Enabled {
		out = append(out, Finding{"warn", "[heartbeat] is enabled but the monolith skill it runs is disabled, so the loop never ticks; set [skills.monolith] enabled = true"})
	}
	out = append(out, disabledDelegateFindings(cfg)...)
	if cfg.Channels.Telegram.Enabled && os.Getenv("TELEGRAM_BOT_TOKEN") == "" {
		out = append(out, Finding{"warn", "telegram enabled but TELEGRAM_BOT_TOKEN is unset"})
	}
	if cfg.Channels.Slack.Enabled && os.Getenv("SLACK_WEBHOOK_URL") == "" {
		out = append(out, Finding{"warn", "slack enabled but SLACK_WEBHOOK_URL is unset"})
	}
	if cfg.FindGrant(config.GrantWant{Cap: "sends_notifications"}, time.Now().UTC()) == "" &&
		(cfg.Channels.Telegram.Enabled || cfg.Channels.Slack.Enabled) {
		out = append(out, Finding{"warn", "channels enabled but sends_notifications grant is missing"})
	}
	if (cfg.FindGrant(config.GrantWant{Cap: "repository_read"}, time.Now().UTC()) != "" ||
		cfg.FindGrant(config.GrantWant{Cap: "repository_write"}, time.Now().UTC()) != "") &&
		os.Getenv("GH_TOKEN") == "" && os.Getenv("GITHUB_TOKEN") == "" && os.Getenv("GH_GLOBAL") == "" {
		out = append(out, Finding{"warn", "github grant present but no GH_TOKEN/GITHUB_TOKEN/GH_GLOBAL in env; a grant authorizes an explicitly supplied token, it does not read your local gh keychain. Run: export GH_TOKEN=$(gh auth token), or set GH_GLOBAL."})
	}
	// omp loads these from the workspace as in-process custom tools or as a
	// replacement system prompt in every run, so the runner refuses to start
	// any skill while one exists.
	if found := omp.ForeignProjectCode(ws); len(found) > 0 {
		out = append(out, Finding{"error", "workspace holds files omp loads as custom tools or a replacement system prompt in every run: " + strings.Join(found, ", ") + ". Every skill run is refused until they are removed."})
	}
	if cfg.Path != "" {
		if raw, err := os.ReadFile(cfg.Path); err == nil {
			if keys, err := config.UnknownKeys(raw); err == nil && len(keys) > 0 {
				out = append(out, Finding{"warn", "diel.toml has unknown key(s) that no setting reads, so they are ignored: " + strings.Join(keys, ", ") + ". Fix the spelling or remove them."})
			}
		}
	}
	// A tool server with no declared capability leans entirely on name-prefix
	// inference for grant gating; an unrecognized prefix resolves to no capability
	// and the tool is treated as read-only, so a write-capable server (deploy,
	// sign, payment, ...) would be exposed ungated. Declaring the capability makes
	// the grant requirement explicit rather than best-effort.
	for _, s := range cfg.Tools.Servers {
		if strings.TrimSpace(s.Capability) == "" {
			out = append(out, Finding{"warn", fmt.Sprintf("tool server %q declares no capability; grant gating falls back to name-prefix inference and an unrecognized name is treated as read-only. Set tools.servers.capability so a write-capable server is grant-gated.", s.Name)})
		}
	}
	list, err := skill.List(ws, cfg)
	if err != nil {
		out = append(out, Finding{"error", err.Error()})
		return out
	}
	out = append(out, skillLoadFindings(ws, cfg)...)
	out = append(out, badRecordFindings(ws)...)
	out = append(out, writableFindings(ws)...)
	out = append(out, circuitFindings(cfg, time.Now().UTC())...)
	out = append(out, skillManifestKeyFindings(ws)...)
	out = append(out, computerUseFindings(cfg, list)...)
	out = append(out, mcpServerRefFindings(cfg, list)...)
	out = append(out, mountCollisionFindings(cfg)...)
	out = append(out, verifyGoBuildFindings(cfg, list)...)
	out = append(out, reservedSecretFindings(list)...)
	out = append(out, secretGrantFindings(cfg, list)...)
	out = append(out, capabilityGrantFindings(cfg, list)...)
	out = append(out, grantOriginFindings(cfg, gitpub.OriginRepo(ws))...)
	out = append(out, modelGrantFindings(cfg, list)...)
	out = append(out, localModelCredentialFindings(cfg, list)...)
	out = append(out, secretFindings(cfg, list)...)
	out = append(out, sandboxStateFindings(cfg, list, runtime.GOOS)...)
	out = append(out, sandboxFindings(cfg, list, runtime.GOOS)...)
	out = append(out, outboundFindings(cfg, list, runtime.GOOS)...)
	out = append(out, daemonEnvFindings(cfg, list, runtime.GOOS)...)
	out = append(out, engineStateFindings(ws)...)
	out = append(out, gitAttrSourceFindings(gitsafe.AttrSourceSupported(), gitVersion())...)
	out = append(out, launchAgentFindings(cfg)...)
	out = append(out, toolchainFindings(list)...)
	out = append(out, scopeRefFindings(cfg, list)...)
	out = append(out, preferenceProfileFindings(ws, list)...)
	on := 0
	for _, s := range list {
		if s.Enabled {
			on++
		}
		if s.WriteScope != "none" && skill.ExtractDoNotSection(s.Body) == "" {
			out = append(out, Finding{"warn", fmt.Sprintf("skill %s has write_scope=%s but no '## Do not' section", s.Name, s.WriteScope)})
		}
		if s.Enabled {
			if err := due.ScheduleError(s); err != nil {
				fix := "fix its when condition"
				if s.When == "" {
					fix = fmt.Sprintf("set [skills.%s] schedule in diel.toml to a 5-field cron, e.g. schedule = \"0 8 * * *\" (08:00 every day) or \"0 */6 * * *\" (every 6 hours)", s.Name)
				}
				out = append(out, Finding{"error", fmt.Sprintf("skill %s has an invalid trigger (%v); run-due skips it, so it never runs. To fix, %s", s.Name, err, fix)})
			}
			// A critical skill only runs by hand with --confirm: its
			// schedule or `when` trigger is dead and each slot only records
			// a skip.
			if s.Risk == "critical" && (s.When != "" || (s.Schedule != "" && s.Schedule != "workflow_dispatch")) {
				out = append(out, Finding{"warn", fmt.Sprintf("skill %s is risk = \"critical\" and has a schedule or when trigger, which never starts it (each slot records a skip): remove [skills.%s] schedule and run it with diel run %s --confirm", s.Name, s.Name, s.Name)})
			}
		}
	}
	out = append(out, providerFindings(cfg.OMP.Provider)...)
	provider := cfg.OMP.Provider
	if c := auth.CanonicalProvider(provider); c != strings.ToLower(strings.TrimSpace(provider)) {
		provider += " (" + c + ")"
	}
	out = append(out, Finding{"ok", fmt.Sprintf("%d enabled skills, provider %s", on, provider)})
	// Retrieval: report how much memory the recall index can search. An empty
	// index is not an error (a fresh workspace has no memory yet), just a note
	// that `diel recall` will return nothing until skills write memory.
	if idx, err := retrieval.Index(retrieval.DefaultRoots(ws)...); err == nil {
		if n := idx.Len(); n == 0 {
			out = append(out, Finding{"ok", "retrieval index empty; recall returns nothing until skills write memory"})
		} else {
			out = append(out, Finding{"ok", fmt.Sprintf("retrieval index: %d docs searchable via diel recall", n)})
		}
	}
	// Only macOS has an install doctor can see; elsewhere cron or a systemd
	// timer ticks the scheduler, and "" says so.
	plist := ""
	if runtime.GOOS == "darwin" {
		plist = daemon.PlistPath(ws)
	}
	out = append(out, ownerFindings(cfg, ledger.CurrentExecutor(), plist)...)
	// Without a readable cron-state the due list would come from an empty
	// state, where most scheduled skills look due, so it is reported as
	// unknown instead. Schedule errors do not depend on the state and still show.
	var cron map[string]ledger.CronEntry
	cronErr := ledger.New(ws).CheckCron()
	if cronErr != nil {
		if errors.Is(cronErr, ledger.ErrCronUnparseable) {
			out = append(out, Finding{"warn", fmt.Sprintf("%v; run-due rebuilds it from the run records and keeps the unparseable copy under .diel/; the due list is unknown until then", cronErr)})
		} else {
			out = append(out, Finding{"warn", fmt.Sprintf("cannot read cron-state: %v; run-due fails and the due list is unknown until it is readable", cronErr)})
		}
	} else {
		cron, _ = ledger.New(ws).LoadCron()
	}
	names, err := due.Skills(cfg, list, cron, time.Now().UTC())
	switch {
	case err != nil:
		out = append(out, Finding{"error", fmt.Sprintf("schedule: %v; run-due exits before running any skill", err)})
	case cronErr != nil:
		// The due list is reported as unknown in the cron-state warning above.
	case len(names) == 0:
		out = append(out, Finding{"ok", "no skills due now"})
	default:
		out = append(out, Finding{"ok", "due now: " + strings.Join(names, ", ")})
	}
	out = append(out, tickFindings(cfg, time.Now(), gitpub.Git{})...)
	out = append(out, ownerTickFindings(cfg, time.Now(), operatorRuns)...)
	out = append(out, providerPauseFindings(cfg, time.Now())...)
	out = append(out, authFindings(cfg, time.Now())...)
	out = append(out, telegramFallbackFindings(cfg, time.Now())...)
	out = append(out, langfuseFindings(cfg, time.Now())...)
	out = append(out, updateFindings(cfg, time.Now())...)
	out = append(out, workspaceSyncFindings(ws)...)
	out = append(out, syncStateFindings(ws, time.Now())...)
	// A diel.toml edit made during a run is reverted and held, never applied
	// silently; it waits here until the operator applies or drops it.
	for _, w := range configtrust.HeldBrief(ws) {
		out = append(out, Finding{"warn", w})
	}
	return out
}

// workspaceSyncFindings warns when the daemon could not fast-forward this
// workspace after its last tick (it was dirty or had commits of its own).
func workspaceSyncFindings(ws string) []Finding {
	s, ok := daemon.LoadWorkspaceSync(ws)
	if !ok {
		return nil
	}
	if p := s.Problem(); p != "" {
		return []Finding{{"warn", p}}
	}
	return nil
}

// providerPauseFindings lists providers the engine has paused after a rate limit
// or an exhausted quota. A long pause (a monthly quota) needs the operator.
func providerPauseFindings(cfg *config.File, now time.Time) []Finding {
	var out []Finding
	active := providerpause.Active(cfg.WorkspaceDir, now)
	names := make([]string, 0, len(active))
	for p := range active {
		names = append(names, p)
	}
	sort.Strings(names)
	for _, p := range names {
		e := active[p]
		level := "ok"
		if e.Until.Sub(now) > 6*time.Hour || remedy.Actionable(e.Reason) && e.Reason != providerpause.QuotaExceeded && e.Reason != providerpause.SubscriptionExhausted {
			level = "warn"
		}
		msg := fmt.Sprintf("provider %s is paused (%s) until %s; runs on it are skipped or moved to a fallback until then", p, e.Reason, e.Until.Format("2006-01-02 15:04 MST"))
		if r := remedy.For(remedy.Failure{Class: e.Reason, Provider: p, Until: e.Until}, remedy.Current()); r != "" && remedy.Actionable(e.Reason) {
			msg += ". What to do: " + r
		}
		out = append(out, Finding{level, msg})
	}
	return out
}

// tickFindings reports the scheduler's recent delivery: a warning while no tick
// has arrived for longer than scheduler.tick_silence_minutes (the pinger or cron
// stopped), otherwise a one-line summary of what delivered the last three days.
// In an Actions job the history is the workflow's run list, read live; on an
// operator machine it is only this machine's own record, and the wording says
// so, since the scheduler may well be running somewhere else.
func tickFindings(cfg *config.File, now time.Time, lister gitpub.RunLister) []Finding {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ticks, live, err := tickwatch.History(ctx, lister, cfg.WorkspaceDir)
	if err != nil {
		return []Finding{{"warn", fmt.Sprintf("scheduler ticks: could not read the %s: %v", tickwatch.Origin(live), err)}}
	}
	// The workflow's own cron plan caps the silence threshold and is what
	// fired ticks are counted against. Only a live (Actions) history is
	// ticked by that plan; a local record is ticked by a daemon.
	var crons []string
	if live {
		if raw, err := os.ReadFile(secrets.WorkflowPath(cfg.WorkspaceDir)); err == nil {
			crons, _ = secrets.ScheduleLines(raw)
		}
	}
	return tickReport(cfg, now, ticks, live, crons)
}

// tickReport judges a tick history: an open gap past the silence limit, else
// the three-day summary and a dropped-cron warning against crons.
func tickReport(cfg *config.File, now time.Time, ticks []tickwatch.Tick, live bool, crons []string) []Finding {
	limit := tickwatch.Limit(ticks, tickwatch.Silence(cfg.Scheduler.TickSilenceMinutes), due.PlannedGap(crons, now))
	if last, silent, ok := tickwatch.OpenGap(ticks, now, limit); ok {
		at := last.At.Format("2006-01-02 15:04 MST")
		if live {
			return []Finding{{"warn", fmt.Sprintf("no scheduler tick for %s (last %s via %s, from the Actions run list); the pinger or cron has stopped delivering", silent.Round(time.Minute), at, last.Source)}}
		}
		return []Finding{{"warn", fmt.Sprintf("no scheduler tick for %s as of this machine's local record (last %s via %s); a daemon on this machine has stopped ticking, or the scheduler now runs elsewhere", silent.Round(time.Minute), at, last.Source)}}
	}
	sum := tickwatch.Summarize(ticks, now, tickwatch.SummaryWindow)
	if sum.Count == 0 {
		return nil
	}
	out := []Finding{{"ok", fmt.Sprintf("scheduler ticks, last 3 days (%s): %s", tickwatch.Origin(live), sum.Line())}}
	if f, ok := droppedCronFinding(ticks, crons, now); ok {
		out = append(out, f)
	}
	return out
}

// operatorRuns is the run list doctor reads on an operator machine: the env
// token when one is set, else the gh login. ok is false with neither.
var operatorRuns = func(ctx context.Context) (gitpub.RunLister, bool) {
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_GLOBAL"} {
		if strings.TrimSpace(os.Getenv(k)) != "" {
			return gitpub.Git{}, true
		}
	}
	out, err := exec.CommandContext(ctx, "gh", "auth", "token").Output()
	if err != nil || strings.TrimSpace(string(out)) == "" {
		return nil, false
	}
	return gitpub.TokenRuns{Token: strings.TrimSpace(string(out))}, true
}

// actionsDisabledFinding says plainly when GitHub Actions is turned off for
// repo: nothing runs there, scheduled or by hand, whatever its run list
// says. nil when it is on or cannot be read.
func actionsDisabledFinding(ctx context.Context, l gitpub.RunLister, repo string) []Finding {
	r, ok := l.(interface {
		ActionsEnabled(context.Context, string) (bool, error)
	})
	if !ok {
		return nil
	}
	if on, err := r.ActionsEnabled(ctx, repo); err != nil || on {
		return nil
	}
	return []Finding{{"warn", fmt.Sprintf("GitHub Actions is disabled for %s (Settings > Actions > General), so no scheduled tick, update check or dispatched run happens there: enable it, or set [scheduler] owner = \"local\" and run the schedule on this machine (`diel daemon install`)", repo)}}
}

// ownerTicksTimeout bounds the whole operator-machine run list read (gh auth
// token and every page): doctor must not hang on a slow or missing network.
var ownerTicksTimeout = 5 * time.Second

// recentTickWindow is how far back ownerTickFindings counts planned cron
// ticks against arrived ones, so a schedule GitHub never delivers is named
// within hours instead of after the three-day summary window.
const recentTickWindow = 6 * time.Hour

// ownerTickFindings is the tick check for an operator machine whose schedule
// Actions owns: tickFindings there only reads this machine's record, which an
// Actions tick never writes, so missing Actions ticks went unreported. With a
// token (env or gh login) it reads the workflow's run list from GitHub and
// judges it like an Actions job does, and warns when none of the cron ticks
// the workflow planned over the last few hours arrived. Without a token (no
// gh, not logged in), off a GitHub origin, or when GitHub cannot be reached
// within ownerTicksTimeout (offline), it says nothing.
func ownerTickFindings(cfg *config.File, now time.Time, lister func(context.Context) (gitpub.RunLister, bool)) []Finding {
	if tickwatch.OnActions() {
		return nil
	}
	if owner, _ := due.Owner(cfg); owner != "actions" {
		return nil
	}
	repo := gitpub.OriginRepo(cfg.WorkspaceDir)
	if strings.Count(repo, "/") != 1 || strings.Contains(repo, ":") {
		return nil
	}
	raw, err := os.ReadFile(secrets.WorkflowPath(cfg.WorkspaceDir))
	if err != nil {
		return nil
	}
	crons, _ := secrets.ScheduleLines(raw)
	ctx, cancel := context.WithTimeout(context.Background(), ownerTicksTimeout)
	defer cancel()
	l, ok := lister(ctx)
	if !ok {
		return nil
	}
	ticks, _, _, err := tickwatch.FetchRuns(ctx, l, tickwatch.Actions{Repo: repo, Workflow: filepath.Base(secrets.WorkflowPath(cfg.WorkspaceDir))}, tickwatch.SummaryWindow, 8)
	if err != nil {
		// Offline or timed out: a network failure is not a finding. An
		// answer GitHub gave (401, 404) still warns.
		var ue *url.Error
		if errors.As(err, &ue) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			return nil
		}
		if f := actionsDisabledFinding(ctx, l, repo); f != nil {
			return f
		}
		return []Finding{{"warn", fmt.Sprintf("Actions scheduler ticks: could not read the run list of %s: %v", repo, err)}}
	}
	// The run list of a repo with Actions off can still answer (an empty
	// list, or old runs), and a dispatch-only workflow plans no tick to miss:
	// ask GitHub whether Actions is on every time.
	if f := actionsDisabledFinding(ctx, l, repo); f != nil {
		return f
	}
	if planned := plannedTicks(crons, now.Add(-recentTickWindow), now); planned >= 3 {
		arrived := 0
		for _, t := range ticks {
			if now.Sub(t.At) <= recentTickWindow {
				arrived++
			}
		}
		if arrived == 0 {
			return []Finding{{"warn", fmt.Sprintf("no Actions tick arrived in the last %s, though the workflow plans %d (from the Actions run list of %s): GitHub is not firing the schedule; check the workflow is enabled on the default branch, or add a repository_dispatch diel-ping pinger", hoursText(recentTickWindow), planned, repo)}}
		}
	}
	return tickReport(cfg, now, ticks, true, crons)
}

// plannedTicks counts the cron ticks crons plan in (from, to].
func plannedTicks(crons []string, from, to time.Time) int {
	seen := map[time.Time]bool{}
	for _, c := range crons {
		sched, err := cron.ParseStandard(c)
		if err != nil {
			continue
		}
		for t := sched.Next(from.UTC()); !t.IsZero() && !t.After(to); t = sched.Next(t) {
			seen[t] = true
		}
	}
	return len(seen)
}

func hoursText(d time.Duration) string {
	return fmt.Sprintf("%dh", int(d.Hours()))
}

// droppedCronFinding warns when GitHub fired well under the cron ticks the
// workflow plans over the summary window: skills then run hours after their
// slot, and a threshold learned from the thinned cadence would not say so.
// Pinger ticks count too: a pinger that keeps the cadence makes dropped cron
// ticks harmless. It needs a history that reaches back over the whole window.
func droppedCronFinding(ticks []tickwatch.Tick, crons []string, now time.Time) (Finding, bool) {
	perDay := due.TicksPerDay(crons, now)
	if perDay == 0 || len(ticks) == 0 || ticks[0].At.After(now.Add(-tickwatch.SummaryWindow)) {
		return Finding{}, false
	}
	days := int(tickwatch.SummaryWindow / (24 * time.Hour))
	want, fired := perDay*days, 0
	for _, t := range ticks {
		if (t.Source == "schedule" || t.Source == "dispatch") && now.Sub(t.At) <= tickwatch.SummaryWindow {
			fired++
		}
	}
	if fired*100 >= want*60 {
		return Finding{}, false
	}
	return Finding{"warn", fmt.Sprintf("only %d scheduler ticks arrived for the %d cron ticks the workflow planned over the last %d days (%d%%): GitHub dropped the rest, so skills wait hours past their slot: tick hourly (`4 * * * *`) or add a repository_dispatch diel-ping pinger", fired, want, days, fired*100/want)}, true
}

// actionsInstanceFindings catches the two ways a GitHub instance silently does
// nothing: a state-only workspace with no source_repo (Actions cannot go build)
// and a workflow that never maps a Claude setup-token (subscription-only ticks
// skip forever). Local-only operators can ignore the source_repo warning.
func actionsInstanceFindings(cfg *config.File, workflowPath string) []Finding {
	var out []Finding
	if raw, err := os.ReadFile(workflowPath); err == nil {
		s := string(raw)
		if !strings.Contains(s, "CLAUDE_CODE_OAUTH_TOKEN") || !strings.Contains(s, "ANTHROPIC_OAUTH_TOKEN") {
			out = append(out, Finding{"warn", "workflow does not map CLAUDE_CODE_OAUTH_TOKEN to ANTHROPIC_OAUTH_TOKEN; a subscription-only GitHub instance will skip every tick"})
		}
		out = append(out, enginePinFindings(cfg, raw)...)
		out = append(out, runTokenFindings(cfg, raw, secrets.InstanceRepo(cfg.WorkspaceDir), time.Now())...)
		out = append(out, scheduleFindings(cfg, raw, time.Now())...)
	}
	if strings.TrimSpace(cfg.Actions.SourceRepo) != "" {
		return out
	}
	if _, err := os.Stat(filepath.Join(cfg.WorkspaceDir, "cmd", "diel")); err == nil {
		return out
	}
	// A workspace with no GitHub origin has no Actions tick to break yet; the
	// warning would only tell a local-only operator about a setup they skipped.
	if !isGitHubRemote(gitpub.OriginURL(cfg.WorkspaceDir)) {
		return out
	}
	out = append(out, Finding{"warn", "this workspace has no diel source (cmd/diel) and [actions].source_repo is empty; a GitHub Actions tick cannot go build. Run: diel source set <owner/diel>. Ignore if this instance only runs locally."})
	return out
}

func isGitHubRemote(u string) bool { return gitpub.IsGitHubRemote(u) }

// scheduleFindings checks the workflow's cron ticks. GitHub bills every tick
// (two jobs, a whole minute each) even when no skill is due: a managed
// schedule should match the enabled skills, and a hand-written one that
// ticks more than hourly is flagged.
func scheduleFindings(cfg *config.File, raw []byte, now time.Time) []Finding {
	crons, managed := secrets.ScheduleLines(raw)
	if !managed {
		if n := due.TicksPerDay(crons, now); n > 24 {
			return []Finding{{"warn", fmt.Sprintf("the workflow ticks %d times a day, and GitHub bills each tick (two jobs, a minute each) even when no skill is due. Put the cron lines between `%s` and `%s` and run `diel secrets workflow` to tick only near the enabled skills' slots", n, secrets.ScheduleBegin, secrets.ScheduleEnd)}}
		}
		return nil
	}
	want, err := secrets.WorkflowCrons(cfg)
	if err != nil || slices.Equal(crons, want) {
		return nil
	}
	return []Finding{{"warn", fmt.Sprintf("the workflow's schedule (%s) does not match the enabled skills' slots (%s), so a skill can wait for the next catch-up tick: run `diel secrets workflow` and push the workflow", strings.Join(crons, "; "), strings.Join(want, "; "))}}
}

// runTokenFindings checks the run job's token, where skills run: a workflow
// without the managed token block keeps whatever token it had (warned, louder
// when it can write), and an instance with [maintenance] allow_prs needs the
// prs job that opens the pull requests the run job stages.
func runTokenFindings(cfg *config.File, raw []byte, repo string, now time.Time) []Finding {
	var out []Finding
	if p := secrets.RunTokenProblem(raw); p != "" {
		out = append(out, Finding{"warn", p})
	}
	if p := secrets.PRsJobProblem(raw, cfg); p != "" {
		out = append(out, Finding{"warn", p})
	}
	if p := secrets.RunJobSecretsProblem(raw); p != "" {
		out = append(out, Finding{"error", p})
	}
	if p := secrets.ApprovalBotProblem(raw, cfg); p != "" {
		out = append(out, Finding{"warn", p})
	}
	return out
}

// enginePinFindings checks the engine the workflow builds against [actions]
// in diel.toml. The workflow's pin wins on Actions; a difference is either an
// [actions] edit not yet synced, or a skill run that pushed diel.toml to point
// the build (which holds the source and update tokens) at another engine.
func enginePinFindings(cfg *config.File, raw []byte) []Finding {
	want := setup.EnginePin(cfg.Actions.SourceRepo, cfg.Actions.SourceRef)
	pin, pinned := scaffold.WorkflowPin(raw)
	switch {
	case !pinned:
		if strings.Contains(string(raw), "source_repo") {
			return []Finding{{"warn", "the workflow builds whatever engine [actions] in diel.toml names, and a skill run can push diel.toml; run `diel update` to get the workflow that pins the engine"}}
		}
		return nil
	case pin == "":
		return []Finding{{"warn", "the workflow has no engine pin, so an Actions tick builds nothing: run `diel secrets workflow` and push the workflow"}}
	case pin != want:
		return []Finding{{"warn", setup.PinAdvice(pin, want)}}
	}
	return nil
}

// ownerFindings names the executor that owns scheduled work and what this one
// (exec) runs on schedule. A machine that is not the owner by default yet has
// the daemon installed (plist) is warned: if Actions never ticks this instance,
// nothing runs its schedule. The other way round, a laptop that owns by
// default only because its origin host is not recognized as GitHub (a
// self-hosted GitHub Enterprise Server, an ssh alias ssh -G cannot resolve)
// while the workflow is present is warned too: an Actions tick always owns, so
// both would run the schedule. An ssh alias origin whose `ssh -G` did not
// answer in time is warned on its own: the owner was assumed, not resolved.
func ownerFindings(cfg *config.File, exec, plist string) []Finding {
	owner, why := due.Owner(cfg)
	if f := unresolvedAliasFinding(cfg, exec, owner, why); f != nil {
		return f
	}
	if owner == exec {
		msg := fmt.Sprintf("scheduler owner: %s (%s); this machine runs the schedule", owner, why)
		if exec == "local" && cfg.Scheduler.Owner == "" {
			origin := gitpub.OriginURL(cfg.WorkspaceDir)
			_, wfErr := os.Stat(scaffold.WorkflowPath(cfg.WorkspaceDir))
			_, plistErr := os.Stat(plist)
			if host := gitpub.RemoteHost(origin); wfErr == nil && plistErr == nil && host != "" && !isGitHubRemote(origin) {
				return []Finding{{"warn", fmt.Sprintf("%s. The Actions workflow is present and the daemon is installed, but origin host %s is not recognized as GitHub: if Actions ticks this repo, set [scheduler] owner in diel.toml (\"actions\", or \"local\" to keep it here), otherwise this machine and Actions both run the schedule", msg, host)}}
			}
		}
		if exec == "local" && cfg.Scheduler.Owner == "local" {
			if plist == "" {
				return []Finding{{"ok", msg + "; make sure cron or a systemd timer runs `diel run-due` here (see `diel daemon install`)"}}
			}
			if _, err := os.Stat(plist); err != nil {
				return []Finding{{"warn", "scheduler owner is local (set in diel.toml) but no daemon is installed here, so no scheduled skill runs: Actions ticks skip them as another machine's. Run `diel daemon install`, or set [scheduler] owner = \"actions\" and push diel.toml (docs/actions.md, Moving the schedule)"}}
			}
		}
		return []Finding{{"ok", msg}}
	}
	msg := fmt.Sprintf("scheduler owner: %s (%s); this machine (%s) schedules only skills with runtime = %q, the rest still run by hand", owner, why, exec, exec)
	if exec == "local" && cfg.Scheduler.Owner == "" {
		if _, err := os.Stat(plist); err == nil {
			return []Finding{{"warn", msg + ". The daemon is installed here: if Actions does not tick this instance, set [scheduler] owner = \"local\""}}
		}
	}
	return []Finding{{"ok", msg}}
}

// unresolvedAliasFinding warns when this machine's default owner rests on an
// ssh alias origin whose `ssh -G` did not answer in time (#555): with the
// workflow present the owner is assumed to be Actions, which is right only if
// the alias points at GitHub. A set [scheduler] owner does not depend on ssh,
// so it is the fix.
func unresolvedAliasFinding(cfg *config.File, exec, owner, why string) []Finding {
	if exec != "local" || cfg.Scheduler.Owner != "" {
		return nil
	}
	if _, err := os.Stat(scaffold.WorkflowPath(cfg.WorkspaceDir)); err != nil {
		return nil
	}
	origin := gitpub.OriginURL(cfg.WorkspaceDir)
	if _, known := gitpub.GitHubRemoteKnown(origin); known {
		return nil
	}
	return []Finding{{"warn", fmt.Sprintf("scheduler owner: %s (%s), a guess since ssh could not resolve origin host %s in time: set [scheduler] owner in diel.toml (\"actions\" if Actions ticks this repo, \"local\" to keep it here) so the owner does not depend on ssh", owner, why, gitpub.RemoteHost(origin))}}
}

// toolchainFindings checks each enabled skill's declared external toolchain. An
// unknown tool has no staging recipe and will never install (a real misconfig);
// a known tool not yet on the host PATH is simply staged best-effort at run time.
func toolchainFindings(list []*skill.Skill) []Finding {
	var out []Finding
	for _, s := range list {
		if !s.Enabled || len(s.Manifest.Toolchain) == 0 {
			continue
		}
		var stage []string
		for _, t := range s.Manifest.Toolchain {
			if !toolchain.Known(t) {
				out = append(out, Finding{"warn", fmt.Sprintf("skill %s declares toolchain %q with no staging recipe; it will not be installed, so the arm using it stays skipped", s.Name, t)})
				continue
			}
			if !toolchain.Present(t) {
				stage = append(stage, t)
			}
		}
		if len(stage) > 0 {
			out = append(out, Finding{"ok", fmt.Sprintf("skill %s will stage %s at run time (best-effort; not on host PATH now)", s.Name, strings.Join(stage, ", "))})
		}
	}
	return out
}

// memRefRe matches a concrete memory/ or output/ path referenced in a SKILL.md
// body. It stops at the first character that cannot appear in a committed path,
// so a doc line like "writes to memory/pvr-log.json" yields memory/pvr-log.json.
// Angle-bracket placeholders (memory/<skill>) truncate at the '<', leaving a bare
// namespace that engineRefSkip / the two-segment guard then discard.
var memRefRe = regexp.MustCompile(`(?:memory|output)/[A-Za-z0-9._/-]+`)

// engineRefSkip lists path prefixes the engine itself writes (the run's event
// file, the log dir); a skill only reads or mentions them, so a doc reference is
// never a missing-grant signal even though the per-run scope covers just the
// live run id.
var engineRefSkip = []string{"memory/events/", "memory/logs"}

// writeVerbRe gates a reference to a write context. A SKILL.md mentions many
// memory/ paths it only reads ("Read `memory/MEMORY.md`", "the sub-goals in
// memory/intentions/"); only a path on a line that also states a write verb is a
// missing-grant candidate. This keeps the check from crying wolf on every shared
// file a skill consults, at the cost of missing a write phrased with no verb on
// the same line - acceptable, since the runtime revert is still the hard gate and
// this is an advisory preflight. The port failures it targets all read
// "append/record/mark/update memory/<ledger>" on one line.
// The verb set deliberately omits "log" (its noun form collides with the
// memory/logs ledger and phrases like "message + log") and leans on strong,
// rarely-nominal write verbs; a write phrased only as "log X" typically targets
// the engine-skipped memory/logs or co-occurs with another verb here.
var writeVerbRe = regexp.MustCompile(`(?i)\b(write|writes|wrote|writing|rewrite|rewrites|rewriting|overwrite|overwrites|overwriting|regenerate|regenerates|append|appends|appending|update|updates|updating|record|records|recording|save|saves|saving|persist|persists|commit|commits|store|stores|storing|mark|marks|marking|flush|flushes|track|tracks|tracking|bump|bumps|increment|increments|upsert|upserts|add|adds|adding|create|creates|creating)\b`)

// readCueRe matches a read preposition/verb sitting immediately before a path, so
// a reference like "read config from `memory/security-sync.md`" is treated as a
// read even when the line also carries a write verb bound to something else ("Diel
// appends ... run context ... read config from memory/..."). These cues never
// precede a write target, so the guard removes read false positives without
// masking a real write.
var readCueRe = regexp.MustCompile(`(?i)\b(from|read|reads|reading|consult|consults|inspect|inspects|load|loads|parse|parses|see|per)\W*$`)

// readNearRe finds a read verb a few words before a path ("read its row in
// memory/x", "take the top open item in memory/x"); readRef counts it only
// when no write verb sits between the two.
var readNearRe = regexp.MustCompile(`(?i)\b(read|reads|reading|take|takes|consult|consults|inspect|inspects|check|checks|load|loads|parse|parses)\b((?:\W+[\w-]+){0,6})\W*$`)

// negCueRe marks a path the line says is not written: "Do not write
// memory/x", "Nothing writes memory/x", "There is no memory/x".
var negCueRe = regexp.MustCompile(`(?i)(\b(do not|don't|never|nothing|no one)\s+(\w+\s+)?(write|writes|create|creates|edit|edits|touch|touches|modify|modifies)|\bthere is no)\W*$`)

// negAfterRe marks a path whose own sentence says it is only read: "memory/x
// is an array the operator maintains; this skill never writes it".
var negAfterRe = regexp.MustCompile(`(?i)^[^.]*\b(never writes it|never write it|is never written|read-only|read only|do not create)`)

// readRef reports whether the path at line[start:end] is a read, not this
// line's write target: a read cue just before it or a few words before it
// with no write verb between, or the line saying it is not written.
func readRef(line string, start, end int) bool {
	before := line[:start]
	if readCueRe.MatchString(before) || negCueRe.MatchString(before) || negAfterRe.MatchString(line[end:]) {
		return true
	}
	if m := readNearRe.FindStringSubmatchIndex(before); m != nil && !writeVerbRe.MatchString(before[m[3]:]) {
		return true
	}
	clause := before
	if b := clauseEndRe.FindAllStringIndex(before, -1); len(b) > 0 {
		clause = before[b[len(b)-1][1]:]
	}
	return dedupCueRe.MatchString(clause) && !writeVerbRe.MatchString(clause)
}

// clauseEndRe ends a clause ("Dedup before writing: skip ..."); dedupCueRe marks
// a clause that only checks a path before a write ("skip a site already
// present in memory/x"), so the write verb of the earlier clause is not its.
var (
	clauseEndRe = regexp.MustCompile(`[.:;!?]\s`)
	dedupCueRe  = regexp.MustCompile(`(?i)\b(skip|skips|dedup|dedupe|already)\b`)
)

// underOtherRoot reports whether the path at line[start:] is only the tail of
// a longer path ($SUBWS/memory/x, /tmp/run/output/y): another workspace's
// file, never this skill's write target.
func underOtherRoot(line string, start int) bool {
	if start == 0 {
		return false
	}
	c := line[start-1]
	return c == '/' || c == '$' || c == '_' || c == '-' || c == '.' ||
		c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

// scopeRefFindings turns the recurring Aeon->Diel port failure (a ported
// skill writes a shared memory/ ledger file its own-memory scope rejects, so the
// run dies with scope_violations) into a pre-dispatch warning. For each enabled
// skill it scans the SKILL.md body line by line for concrete memory/ + output/
// paths named on a line that also states a write verb, and flags any the skill's
// effective write allow-list (its write_scope plus permissions.write) does not
// cover. The check is advisory: a read reference is skipped by the write-verb
// gate, so what survives is a shown-at-runtime shared ledger surfaced early.
func scopeRefFindings(cfg *config.File, list []*skill.Skill) []Finding {
	var out []Finding
	for _, s := range list {
		if !s.Enabled || strings.TrimSpace(s.Body) == "" {
			continue
		}
		allow := scope.Allowed(s.WriteScope, s.Name, "<run>")
		allow = append(allow, cleanRel(cfg.Skill(s.Name).Permissions.Write)...)
		// Paths the operator declared in permissions.read are reads by
		// definition, whatever verb shares the line. The declaration is trusted:
		// a skill that also writes a declared read path is not flagged here.
		reads := cleanRel(cfg.Skill(s.Name).Permissions.Read)
		// A scope that grants the whole workspace (".") covers everything; nothing
		// to flag.
		if scope.Covers("any/path/here.json", allow) {
			continue
		}
		seen := map[string]bool{}
		var uncovered []string
		for _, line := range strings.Split(s.Body, "\n") {
			// A path the line says is not written counts as read in every
			// place it appears on that line.
			negated := map[string]bool{}
			for _, loc := range memRefRe.FindAllStringIndex(line, -1) {
				if negCueRe.MatchString(line[:loc[0]]) || negAfterRe.MatchString(line[loc[1]:]) {
					negated[filepath.ToSlash(filepath.Clean(strings.Trim(line[loc[0]:loc[1]], "/.")))] = true
				}
			}
			// Test the write verb against the line with its memory/ + output/ paths
			// removed, so a path segment ("memory/logs", a dir literally named
			// "update") never masquerades as the verb that gates the check.
			if !writeVerbRe.MatchString(memRefRe.ReplaceAllString(line, " ")) {
				continue
			}
			var lineHits []string
			coveredOnLine := false
			for _, loc := range memRefRe.FindAllStringIndex(line, -1) {
				raw := line[loc[0]:loc[1]]
				p := filepath.ToSlash(filepath.Clean(strings.Trim(raw, "/.")))
				// Require a concrete child under the namespace; a bare "memory" /
				// "output" (a truncated <placeholder>) is not a write target.
				if !strings.Contains(p, "/") || hasAnyPrefix(p, engineRefSkip) || underOtherRoot(line, loc[0]) || negated[p] {
					continue
				}
				if scope.Covers(p, allow) {
					coveredOnLine = true
					continue
				}
				if scope.Covers(p, reads) {
					continue
				}
				// A read cue before the path ("... from memory/x") marks it a
				// read, not this line's write target.
				if readRef(line, loc[0], loc[1]) {
					continue
				}
				lineHits = append(lineHits, p)
			}
			// If the line also names a path the skill may write, the verb most likely
			// binds to that; the uncovered paths sharing the line are reads ("data
			// comes from memory/MEMORY.md ... write output/<skill>/latest.md"). Only
			// a line whose sole write-candidate is uncovered is a missing-grant signal.
			if coveredOnLine {
				continue
			}
			for _, p := range lineHits {
				if seen[p] {
					continue
				}
				seen[p] = true
				uncovered = append(uncovered, p)
			}
		}
		if len(uncovered) == 0 {
			continue
		}
		sort.Strings(uncovered)
		const maxShown = 6
		shown := uncovered
		if len(shown) > maxShown {
			shown = append(append([]string{}, shown[:maxShown]...), fmt.Sprintf("+%d more", len(uncovered)-maxShown))
		}
		out = append(out, Finding{"warn", fmt.Sprintf(
			"skill %s references memory paths outside its write scope (%s); if it writes them the run will scope_violation. Add the ones it writes to [skills.%s.permissions].write (write_scope=%s covers only its own namespace).",
			s.Name, strings.Join(shown, ", "), s.Name, s.WriteScope)})
	}
	return out
}

// cleanRel mirrors the runner's permissions.write normaliser (drop empty,
// absolute, and escaping paths) so doctor computes the same allow-list a real run
// would.
func cleanRel(paths []string) []string {
	var out []string
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" || filepath.IsAbs(p) {
			continue
		}
		p = filepath.ToSlash(filepath.Clean(p))
		if p == "." || p == ".." || strings.HasPrefix(p, "../") {
			continue
		}
		out = append(out, p)
	}
	return out
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if s == strings.TrimSuffix(p, "/") || strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func verifyGoBuildFindings(cfg *config.File, list []*skill.Skill) []Finding {
	for _, sk := range list {
		if sk.Name != "verify" || !sk.Enabled {
			continue
		}
		if _, err := os.Stat(filepath.Join(cfg.WorkspaceDir, "go.mod")); err != nil {
			return nil
		}
		if _, err := os.Stat(filepath.Join(cfg.WorkspaceDir, "vendor", "modules.txt")); err == nil {
			return nil
		}
		return []Finding{{"warn", "verify requires fresh go build/test evidence, but omp runs with an isolated HOME so Go recomputes GOCACHE/GOMODCACHE under a sandbox temp dir it may be unable to write; an unvendored module can then fail to extract its dependencies even when the host build succeeds. Vendor dependencies or run the required Go verification on the host and pass its verbatim evidence to proof."}}
	}
	return nil
}

// computerUseFindings surfaces the silent traps a computer-use run hits before it
// wastes a cycle: an empty allowlist (every navigation denied), a remote backend
// whose credentials are not in the environment, and an MCP server resolved via npx
// on first use instead of being pre-installed (the pre-run probe waits for it, but
// a cold resolve under omp's isolated HOME is slow and can time out). It returns nothing when no enabled skill wants
// computer_use and the subsystem is off.
func computerUseFindings(cfg *config.File, list []*skill.Skill) []Finding {
	wants := cfg.ComputerUse.Enabled
	for _, s := range list {
		if !s.Enabled {
			continue
		}
		for _, c := range s.Capabilities {
			if c == "computer_use" {
				wants = true
			}
		}
	}
	if !wants {
		return nil
	}
	var out []Finding
	// A computer-use skill defaults to informed review so the scorer sees the tool
	// trace (#210); warn when a skill has explicitly opted back into blind, which
	// discards the one signal proving the allowlist and confirm-gate were exercised
	// instead of a bash echo/curl faking the interaction.
	for _, s := range list {
		if !s.Enabled || !computeruse.Wants(s.Capabilities) || s.ReviewMode != "blind" {
			continue
		}
		out = append(out, Finding{"warn", fmt.Sprintf("computer-use skill %q is blind-reviewed; the scorer never sees the tool trace, so a run that fakes navigation with bash echo/curl instead of the browser tools scores as if it obeyed the contract. Set review_mode = \"informed\".", s.Name)})
	}
	if cfg.ComputerUse.Enabled && len(cfg.ComputerUse.AllowDomains) == 0 {
		out = append(out, Finding{"warn", "computer_use is enabled but computer_use.allow_domains is empty; every navigation will be denied"})
	}
	if strings.TrimSpace(cfg.ComputerUse.ConfirmChannel) == "telegram" &&
		(strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN")) == "" || strings.TrimSpace(os.Getenv("TELEGRAM_CHAT_ID")) == "") {
		out = append(out, Finding{"warn", "computer_use.confirm_channel is telegram but TELEGRAM_BOT_TOKEN or TELEGRAM_CHAT_ID is unset in this environment; unattended confirm-set actions will be denied instead of asked"})
	}
	// Doctor runs on the operator's machine, so resolve the backend as the local
	// executor sees it.
	switch computeruse.EffectiveBackend(cfg.ComputerUse, "local") {
	case "browserbase":
		for _, k := range []string{"BROWSERBASE_API_KEY", "BROWSERBASE_PROJECT_ID"} {
			if strings.TrimSpace(os.Getenv(k)) == "" {
				out = append(out, Finding{"warn", "computer_use backend is browserbase but " + k + " is unset in the environment"})
			}
		}
	}
	for _, s := range cfg.Tools.Servers {
		if s.Capability != "computer_use" || strings.TrimSpace(s.Command) == "" {
			continue
		}
		switch filepath.Base(s.Command) {
		case "npx", "npm", "bunx", "pnpm", "yarn":
			out = append(out, Finding{"warn", fmt.Sprintf("computer-use server %q runs via %s; resolving the package on first use under omp's isolated HOME is slow (~30s cold) and can time out the pre-run probe, which then skips the run. Pre-install it and point command at the installed binary.", s.Name, filepath.Base(s.Command))})
		default:
			if !commandAvailable(s.Command) {
				out = append(out, Finding{"warn", fmt.Sprintf("computer-use server %q command %q is not on PATH or disk; install it before the run", s.Name, s.Command)})
			}
		}
	}
	return out
}

// protectedFolderFindings warns about a workspace inside a macOS
// privacy-protected folder (~/Desktop, ~/Documents, ~/Downloads, iCloud Drive).
// launchd cannot read it, so a local daemon's first tick hangs and it never
// ticks again, with no error anywhere; `daemon install` refuses such a path.
func protectedFolderFindings(ws, goos string) []Finding {
	if goos != "darwin" {
		return nil
	}
	folder := daemon.ProtectedFolder(ws)
	if folder == "" {
		return nil
	}
	return []Finding{{"warn", fmt.Sprintf("workspace is inside %s, a macOS privacy-protected folder that launchd cannot read: a local daemon here hangs on its first tick and never runs again. Move or clone the workspace elsewhere (for example ~/diel/%s) before diel daemon install.", folder, filepath.Base(ws))}}
}

// skillSandbox is the sandbox mode a run of s on this machine uses, and where
// it comes from (config.SandboxEffective): a skill pinned to Actions runs
// there, any other runs here.
func skillSandbox(cfg *config.File, s *skill.Skill, goos string) (mode, source string) {
	executor := "local"
	if s.Runtime == "actions" {
		executor = "actions"
	}
	return cfg.SandboxEffective(s.Name, executor, goos)
}

// deliberateAccess is what a skill's shell can still reach on purpose with
// outbound off when no sandbox holds it: outbound off only strips the
// credentials from the run's environment.
const deliberateAccess = "a skill's shell can still reach your real logins on purpose (GH_CONFIG_DIR=~/.config/gh gh auth token, security find-generic-password, ssh -i ~/.ssh/<key>, ~/.netrc, git credential-osxkeychain)"

// deliberateAccessLinux is deliberateAccess with the logins a Linux shell has.
const deliberateAccessLinux = "a skill's shell can still reach your real logins on purpose (GH_CONFIG_DIR=~/.config/gh gh auth token, ssh -i ~/.ssh/<key>, ~/.netrc, ~/.git-credentials, secret-tool lookup)"

// sandboxStateFindings says which sandbox state the enabled skills that run
// on this machine get, and why: on by the outbound-off default, set by
// [sandbox] mode or [skills.<name>] sandbox, or off because outbound is on.
// Off macOS (or without sandbox-exec) with outbound off it warns that the
// deliberate-access gap is open there.
func sandboxStateFindings(cfg *config.File, list []*skill.Skill, goos string) []Finding {
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		return nil // skills run on the runner, not on a laptop
	}
	var byDefault, setOn, setOff, outboundOn, gap []string
	for _, s := range list {
		if !s.Enabled || s.Runtime == "actions" {
			continue
		}
		mode, src := skillSandbox(cfg, s, goos)
		switch {
		case src == config.SandboxFromDefault && mode == sandbox.ModeMacOS:
			byDefault = append(byDefault, s.Name)
		case src == config.SandboxFromDefault && cfg.OutboundOn():
			outboundOn = append(outboundOn, s.Name)
		case src == config.SandboxFromDefault:
			gap = append(gap, s.Name)
		case mode == sandbox.ModeOff:
			setOff = append(setOff, s.Name)
		default:
			setOn = append(setOn, s.Name)
		}
	}
	var out []Finding
	if len(byDefault) > 0 {
		out = append(out, Finding{"ok", fmt.Sprintf("macOS sandbox on by default for %s: [security] outbound is not on and [sandbox] mode is unset, so a run cannot read your gh login, ssh keys or agent, keychains, ~/.netrc or ~/.git-credentials. Opt out with [sandbox] mode = \"off\" (or [skills.<name>] sandbox = \"off\")", strings.Join(byDefault, ", "))})
	}
	if len(setOn) > 0 && goos == "darwin" {
		out = append(out, Finding{"ok", fmt.Sprintf("macOS sandbox on for %s: set by [sandbox] mode or [skills.<name>] sandbox", strings.Join(setOn, ", "))})
	}
	if len(setOff) > 0 {
		msg := fmt.Sprintf("macOS sandbox off for %s: set to \"off\" by [sandbox] mode or [skills.<name>] sandbox", strings.Join(setOff, ", "))
		if !cfg.OutboundOn() && goos == "darwin" {
			msg += ", so " + deliberateAccess + ". Remove the setting to get the outbound-off default"
		}
		out = append(out, Finding{"ok", msg})
	}
	if len(outboundOn) > 0 && goos == "darwin" {
		out = append(out, Finding{"ok", fmt.Sprintf("macOS sandbox off for %s: [security] outbound = \"on\" keeps it opt-in. Set [sandbox] mode = \"macos\" to turn it on", strings.Join(outboundOn, ", "))})
	}
	if len(gap) > 0 && !cfg.OutboundOn() {
		// Only a skill with a tool that runs code can reach a login on
		// purpose, so the rest (the default heartbeat) get a note, not a warning.
		var shell, quiet []string
		for _, name := range gap {
			if s := skillNamed(list, name); s != nil && len(capability.CodeExecTools(s.Tools)) > 0 {
				shell = append(shell, name)
			} else {
				quiet = append(quiet, name)
			}
		}
		where := "Diel has no local sandbox on " + goos + " yet (the sandbox is macOS only)"
		fix := "Run them in a container, a VM or as a separate user without your logins, or pin them to runtime = \"actions\""
		access := deliberateAccessLinux
		if goos == "darwin" {
			where = sandbox.ExecPath + " is missing, so the outbound-off default sandbox cannot apply"
			fix = "Restore " + sandbox.ExecPath + ", or pin untrusted skills to runtime = \"actions\""
			access = deliberateAccess
		}
		if len(quiet) > 0 {
			out = append(out, Finding{"ok", fmt.Sprintf("%s run here without a sandbox (%s); they declare no tool that runs code, so they cannot run commands that reach your logins", strings.Join(quiet, ", "), where)})
		}
		if len(shell) > 0 {
			out = append(out, Finding{"warn", fmt.Sprintf("%s run here without a sandbox: %s, and outbound off only strips credentials from a run's environment, so %s. %s", strings.Join(shell, ", "), where, access, fix)})
		}
	}
	if goos == "darwin" && sandbox.Nested() && len(byDefault)+len(setOn) > 0 {
		sandboxed := slices.Concat(byDefault, setOn)
		out = append(out, Finding{"warn", fmt.Sprintf("this shell is already inside a sandbox-exec profile, and macOS will not nest one: %s run without their own sandbox when started from here. Start diel from a plain terminal to keep them sandboxed.", strings.Join(sandboxed, ", "))})
	}
	return out
}

// sandboxFindings reports the [sandbox] setting against this machine: a mode
// that cannot apply here (runs proceed without it, or are refused when it is
// required), a required sandbox on a skill that runs on Actions (refused there
// every time), and, on macOS, enabled security or crypto pack skills that run
// locally without it, since they run third-party scanners and code.
func sandboxFindings(cfg *config.File, list []*skill.Skill, goos string) []Finding {
	var out []Finding
	var unsupported, onActions, recommend, browsers []string
	why := ""
	for _, s := range list {
		if !s.Enabled {
			continue
		}
		mode, _ := skillSandbox(cfg, s, goos)
		if mode != sandbox.ModeOff && computeruse.Wants(s.Capabilities) && computeruse.Local(cfg.ComputerUse, "local") {
			browsers = append(browsers, s.Name)
		}
		if mode == sandbox.ModeOff {
			rel, _ := filepath.Rel(cfg.WorkspaceDir, s.Dir)
			rel = filepath.ToSlash(rel)
			if goos == "darwin" && s.Runtime != "actions" && (strings.HasPrefix(rel, "packs/security/") || strings.HasPrefix(rel, "packs/crypto/")) {
				recommend = append(recommend, s.Name)
			}
			continue
		}
		if goos != "darwin" {
			why = "sandbox mode " + mode + " needs macOS, this is " + goos
			unsupported = append(unsupported, s.Name)
		} else if s.Runtime == "actions" {
			onActions = append(onActions, s.Name)
		}
	}
	if len(unsupported) == 0 && cfg.Sandbox.Required && goos != "darwin" {
		out = append(out, Finding{"warn", fmt.Sprintf("[sandbox] required = true has no effect on %s: no [sandbox] mode is set and the default sandbox is macOS only, so runs here are not sandboxed. Set [sandbox] mode = \"macos\" to refuse them here instead, or drop required.", goos)})
	}
	if len(unsupported) > 0 {
		if cfg.Sandbox.Required {
			out = append(out, Finding{"error", fmt.Sprintf("%s, and [sandbox] required = true, so every run of %s is refused here", why, strings.Join(unsupported, ", "))})
		} else {
			out = append(out, Finding{"warn", fmt.Sprintf("%s; %s run without the sandbox here", why, strings.Join(unsupported, ", "))})
		}
	}
	if len(browsers) > 0 && goos == "darwin" {
		level, effect := "warn", "run without the sandbox"
		if cfg.Sandbox.Required {
			level, effect = "error", "are refused, since [sandbox] required = true"
		}
		out = append(out, Finding{level, fmt.Sprintf("%s use local computer use: %s, so they %s. Use a remote computer_use backend to keep them sandboxed.", strings.Join(browsers, ", "), sandbox.LocalBrowserConflict, effect)})
	}
	if len(onActions) > 0 && cfg.Sandbox.Required {
		out = append(out, Finding{"warn", fmt.Sprintf("%s run on Actions, where the macOS sandbox cannot apply, and [sandbox] required = true refuses them there. Set [skills.<name>] sandbox = \"off\" for them, or required = false.", strings.Join(onActions, ", "))})
	}
	if len(recommend) > 0 {
		out = append(out, Finding{"warn", fmt.Sprintf("%s run third-party scanners and code locally without the macOS sandbox, so a skill's shell can still reach your gh login, ssh keys, keychains, pass and SMTP. Consider [sandbox] mode = \"macos\" (or [skills.<name>] sandbox = \"macos\").", strings.Join(recommend, ", "))})
	}
	return out
}

// outboundFindings reports the [security] outbound mode and, when it is off
// but outbound-capable credentials (the GH_GLOBAL PAT, email transports) are in
// daemon.env or the environment, notes that they are harmless but present and
// that a local security skill is better run under the macOS sandbox. When
// outbound is on and a security pack skill is enabled, it says so plainly, since
// that lets those skills contact maintainers.
func outboundFindings(cfg *config.File, list []*skill.Skill, goos string) []Finding {
	var out []Finding
	if drafts, err := outbound.ListDrafts(cfg.WorkspaceDir); err == nil && cfg.OutboundApprove() {
		// Only the dispatcher cards and sends drafts; under off and on a
		// draft without a channel is the operator's to send by hand anyway.
		var unrouted, blocked []string
		for _, d := range drafts {
			switch {
			case d.Unrouted():
				unrouted = append(unrouted, d.ID)
			case d.Blocked():
				blocked = append(blocked, d.ID+" ("+d.Problem+")")
			}
		}
		if len(unrouted) > 0 {
			out = append(out, Finding{"warn", fmt.Sprintf("%d disclosure draft(s) await a send but name no channel, so they are never carded or sent: %s. %s.", len(unrouted), strings.Join(unrouted, ", "), outbound.ChannelHint)})
		}
		if len(blocked) > 0 {
			out = append(out, Finding{"warn", fmt.Sprintf("%d disclosure draft(s) cannot be carded or sent as written: %s", len(blocked), strings.Join(blocked, "; "))})
		}
	}
	securityOn := false
	for _, s := range list {
		if !s.Enabled {
			continue
		}
		rel, _ := filepath.Rel(cfg.WorkspaceDir, s.Dir)
		if strings.HasPrefix(filepath.ToSlash(rel), "packs/security/") {
			securityOn = true
			break
		}
	}
	if cfg.OutboundOn() {
		msg := "[security] outbound = \"on\": skill runs may contact third parties (file reports, open PRs/issues, push, send email) when their own grants and arming allow it."
		if securityOn {
			msg += " Enabled security pack skills can reach maintainers. Set outbound = \"off\" to keep them stage-only."
		}
		out = append(out, Finding{"warn", msg})
		return out
	}
	if raw, err := os.ReadFile(secrets.WorkflowPath(cfg.WorkspaceDir)); err == nil && strings.Contains(string(raw), secrets.ModeBegin) {
		// The workflow gates the dispatch job on its own pinned mode, and on
		// Actions the stricter of it and diel.toml's holds.
		if w := secrets.ParseWorkflow(raw); w.Mode != cfg.Outbound() {
			out = append(out, Finding{"warn", fmt.Sprintf("the workflow pins outbound %q, but diel.toml says %q; on Actions the stricter of the two holds. Run `diel secrets workflow` and push it", w.Mode, cfg.Outbound())})
		}
	}
	if keys := runJobOutboundKeys(cfg); len(keys) > 0 {
		out = append(out, Finding{"warn", fmt.Sprintf("the workflow's run job maps outbound keys (%s), which no step there should hold under outbound %q: a skill run in that job can reach a later step. Run `diel secrets workflow` (or `diel update`) and push the workflow", strings.Join(keys, ", "), cfg.Outbound())})
	}
	if cfg.OutboundApprove() {
		return append(out, approveFindings(cfg, goos)...)
	}
	out = append(out, Finding{"ok", "[security] outbound = \"off\": third-party writes are withheld and a run that tries one is failed. Skills stage drafts only."})
	var present []string
	actions := false
	for _, k := range []string{"GH_GLOBAL", "RESEND_API_KEY", "SENDGRID_API_KEY", "POSTMARK_API_TOKEN", "SMTP_URL"} {
		if strings.TrimSpace(os.Getenv(k)) != "" && omp.OutboundKey(k, actions) {
			present = append(present, k)
		}
	}
	if len(present) > 0 {
		fix := ""
		if goos == "darwin" && securityOn {
			fix = " For local security skills also consider [sandbox] mode = \"macos\" so a skill's shell cannot read them at all."
		}
		out = append(out, Finding{"warn", fmt.Sprintf("outbound is off but outbound-capable credentials are set: %s. Harmless (the engine withholds them from runs), but notable.%s", strings.Join(present, ", "), fix)})
	}
	return out
}

// runJobOutboundKeys lists, as "step: KEY", the outbound keys any step of
// the Actions workflow's run job maps (as its env name or the secret it
// reads), sorted. Outside outbound "on" none belongs in that job.
func runJobOutboundKeys(cfg *config.File) []string {
	raw, err := os.ReadFile(secrets.WorkflowPath(cfg.WorkspaceDir))
	if err != nil {
		return nil
	}
	w := secrets.ParseWorkflow(raw)
	var keys []string
	for step, env := range w.Steps {
		if w.Job[step] == secrets.DispatchJob {
			continue
		}
		for k, refs := range env {
			for _, n := range append([]string{k}, refs...) {
				if omp.OutboundKey(n, true) || n == secrets.OutboundKeyName {
					keys = append(keys, orStep(step)+": "+n)
				}
			}
		}
	}
	sort.Strings(keys)
	return slices.Compact(keys)
}

func orStep(s string) string {
	if s == "" {
		return "job env"
	}
	return s
}

// approveFindings reports [security] outbound = "approve": runs stay
// stage-only, and the dispatcher needs a grant, a channel for its cards, the
// signing key, and the outbound credentials where it sends: on an Actions
// owner the dispatch job's repo secrets, on a local owner this machine's
// keys, behind the macOS sandbox.
func approveFindings(cfg *config.File, goos string) []Finding {
	out := []Finding{{"ok", "[security] outbound = \"approve\": skill runs stay stage-only (outbound credentials withheld, a third-party write fails the run); the dispatcher cards each staged draft and sends one only after an approval signed with " + outbound.KeyEnv + " (a card tap it reads itself, or `diel outbound approve <id>`)."}}
	var grants, open []string
	for name, g := range cfg.Grants {
		if g.Revoked || !slices.Contains(g.Capabilities, config.OutboundSendCap) {
			continue
		}
		grants = append(grants, name)
		if len(g.Targets) == 0 {
			open = append(open, name)
		}
	}
	sort.Strings(grants)
	sort.Strings(open)
	switch {
	case len(grants) == 0:
		out = append(out, Finding{"warn", fmt.Sprintf("no grant carries %s, so every approved draft is held. Add one naming the repos you may disclose to, e.g. [grants.disclose] capabilities = [\"%s\"], targets = [\"owner/repo\"], max_daily_actions = %d", config.OutboundSendCap, config.OutboundSendCap, outbound.DefaultDailyCap)})
	case len(open) > 0:
		out = append(out, Finding{"warn", fmt.Sprintf("%s grant %s has no targets, so an approval can send to any repo (still capped per day; %d when max_daily_actions is unset)", config.OutboundSendCap, strings.Join(open, ", "), outbound.DefaultDailyCap)})
	}
	if !cfg.Channels.Telegram.Enabled {
		out = append(out, Finding{"warn", "[channels.telegram] is off, so no approval card is sent; use `diel outbound list` and `diel outbound approve <id>`"})
	}
	if cfg.Security.OutboundDryRun {
		out = append(out, Finding{"warn", "[security] outbound_dry_run = true: approved drafts are held and reported, never sent"})
	}
	keys := []string{outbound.KeyEnv, "GH_GLOBAL", "RESEND_API_KEY", "RESEND_FROM"}
	state := func(have func(string) bool) (string, bool) {
		var parts []string
		for _, k := range keys {
			v := "unset"
			if have(k) {
				v = "set"
			}
			parts = append(parts, k+" "+v)
		}
		return strings.Join(parts, ", "), have(outbound.KeyEnv)
	}
	here := func(k string) bool { return strings.TrimSpace(os.Getenv(k)) != "" }
	switch owner := cfg.Scheduler.Owner; owner {
	case "":
		out = append(out, Finding{"error", "[security] outbound = \"approve\" needs [scheduler] owner set to \"actions\" or \"local\"; an inferred owner could be two machines, so nothing is sent until it is set"})
	case "local":
		if gap := outbound.LocalSandboxGap(cfg, goos); gap != "" {
			out = append(out, Finding{"error", fmt.Sprintf("outbound = \"approve\" with a local owner, but %s: a skill run here could read daemon.env (the signing key, GH_GLOBAL) or reach your gh login, and sign or send itself. The dispatcher refuses to card, sign or send until [sandbox] mode = \"macos\" covers every skill run", gap)})
		}
		list, key := state(here)
		level, msg := "ok", "this machine (the local owner) cards, signs and sends, a PVR with GH_GLOBAL (or your gh login), email with RESEND_API_KEY + RESEND_FROM, all from daemon.env behind the sandbox. Here: "+list+"."
		if !key {
			level, msg = "error", msg+" Without "+outbound.KeyEnv+" nothing is carded or sent: generate one (`openssl rand -hex 32`), keep it in pass, then `diel secrets set "+outbound.KeyEnv+" --from pass`."
		}
		out = append(out, Finding{level, msg})
	default:
		level, msg := "ok", "the Actions dispatch job cards, signs and sends with repo secrets."
		raw, err := os.ReadFile(secrets.WorkflowPath(cfg.WorkspaceDir))
		switch w := secrets.ParseWorkflow(raw); {
		case err != nil:
			level, msg = "warn", msg+" The Actions workflow is missing, so Actions cannot card or send."
		case w.Job[secrets.DispatchKey] != secrets.DispatchJob:
			level, msg = "warn", msg+" The Actions workflow has no dispatch job, so Actions never cards or sends: re-render it (`diel update`)."
		case w.Pin == "" || w.Pin == scaffold.PinSelf:
			level, msg = "warn", msg+fmt.Sprintf(" The workflow's engine pin is %q: the dispatch job builds only a pinned [actions] source_repo, never this repo itself, so it cannot card or send. Set one with `diel source set`, then push the workflow.", w.Pin)
		case w.Mode != config.OutboundApprove:
			level, msg = "warn", msg+fmt.Sprintf(" The workflow pins outbound %q, so the dispatch job never runs: run `diel secrets workflow` and push the workflow.", w.Mode)
		default:
			msg += " It builds its own engine (" + w.Pin + ") and is the only job that maps them."
		}
		repo := gitpub.OriginRepo(cfg.WorkspaceDir)
		var names map[string]bool
		if os.Getenv("GITHUB_ACTIONS") != "true" && repo != "" && strings.Contains(gitpub.OriginURL(cfg.WorkspaceDir), "github.com") {
			names = repoSecretNames(repo)
		}
		if names == nil {
			msg += " Repo secrets " + strings.Join(keys, ", ") + " could not be checked from here."
		} else {
			list, key := state(func(k string) bool { return names[k] })
			msg += " Repo " + repo + ": " + list + "."
			if !key {
				level = "error"
				msg += " Without " + outbound.KeyEnv + " the dispatch job cards and sends nothing: `diel secrets push " + outbound.KeyEnv + " --from pass`."
			}
		}
		if !here(outbound.KeyEnv) {
			msg += " To approve from this terminal, map the key's pass entry ([secrets.pass] " + outbound.KeyEnv + " = \"<path>\") and add `--key-from pass`; a card tap needs nothing here."
		}
		out = append(out, Finding{level, msg})
	}
	// The key signs approvals the dispatcher sends on, so wherever daemon.env
	// holds it every skill run on this machine must be sandboxed, owner or
	// not: an unsandboxed run could read it and sign its own approval.
	if daemon.EnvFileValue(cfg.WorkspaceDir, outbound.KeyEnv) != "" && cfg.Scheduler.Owner != "local" {
		if gap := outbound.LocalSandboxGap(cfg, goos); gap != "" {
			out = append(out, Finding{"error", fmt.Sprintf("daemon.env holds %s, but %s, so a skill run on this machine could read it and sign an approval the dispatch job sends. Remove it from daemon.env and approve with `--key-from pass` instead (or set [sandbox] mode = \"macos\" for every skill)", outbound.KeyEnv, gap)})
		}
	}
	return out
}

// launchAgentFindings flags a LaunchAgent that runs something a pull can
// change, and one whose pinned engine the workspace has moved on from (a
// merged update, or a pulled edit nobody made here): the daemon keeps its
// engine until the operator reinstalls.
func launchAgentFindings(cfg *config.File) []Finding {
	ws := cfg.WorkspaceDir
	if msg := daemon.LauncherProblem(ws); msg != "" {
		return []Finding{{"warn", msg}}
	}
	have, ok := daemon.ReadEnginePin(ws)
	if _, err := os.Stat(daemon.PlistPath(ws)); err != nil || !ok {
		return nil
	}
	now := setup.EnginePin(cfg.Actions.SourceRepo, cfg.Actions.SourceRef)
	if pin, _, pinned := setup.WorkflowEnginePin(ws); pinned && pin != "" {
		now = pin
	}
	if now == have {
		return nil
	}
	return []Finding{{"warn", fmt.Sprintf("the LaunchAgent runs engine %q, accepted at `diel daemon install`, but the workspace now names %q. If that is your change (a merged update, or source set), run `diel daemon install` to take it; if not, a pull brought it: check [actions] in diel.toml and the workflow", have, now)}}
}

// engineStateFindings flags what a skill run can leave in the workspace for
// the engine or the daemon to trust: anything git tracks under .diel/, a
// .diel that is a symlink, and a legacy in-workspace daemon.env, which is
// no longer read.
func engineStateFindings(ws string) []Finding {
	var out []Finding
	if files := daemon.CommittedEngineState(ws); len(files) > 0 {
		out = append(out, Finding{"warn", fmt.Sprintf("git tracks %s under .diel/, which only a skill run (git add -f) or a mistake puts there; the engine never reads it. Check what it holds, then git rm -r --cached .diel, commit and push", strings.Join(files, ", "))})
	}
	dir := filepath.Join(daemon.OwnerWorkspace(ws), ".diel")
	if fi, err := os.Lstat(dir); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		out = append(out, Finding{"warn", dir + " is a symlink, which the engine never makes (a skill run can commit one to point it into the repo): remove it, and check where it pointed"})
	} else if _, err := os.Lstat(daemon.LegacyEnvPath(ws)); err == nil {
		out = append(out, Finding{"warn", daemon.LegacyEnvPath(ws) + " is no longer read: anything in the workspace can come from the repo. If it is yours, move each key with `diel secrets set NAME`, then delete it; if you did not put it there, a skill run did: check what it sets, then delete it"})
	}
	return out
}

// gitVersion is the git version doctor shows: the `git version` line, or,
// when git did not answer (it hung past gitsafe's bound, or did not run),
// "git (version unknown: <why>)".
func gitVersion() string { return gitVersionLabel(gitsafe.Version()) }

func gitVersionLabel(version string, err error) string {
	if err != nil {
		return "git (version unknown: " + err.Error() + ")"
	}
	return version
}

// gitAttrSourceFindings warns when git is too old for --attr-source (2.40).
// The engine then cannot switch off in-tree .gitattributes, and a skill that
// defines a filter, merge or diff driver in any git config and maps it from a
// .gitattributes it writes gets that command run by the engine's own git add,
// diff, pull or checkout, with the engine's tokens in the environment.
func gitAttrSourceFindings(supported bool, version string) []Finding {
	if supported {
		return nil
	}
	if version == "" {
		version = "git (version unknown)"
	}
	return []Finding{{"warn", version + " has no --attr-source (needs git 2.40 or later), so the engine cannot switch off in-tree .gitattributes: a filter, merge or diff driver a skill sets up can run inside the engine's own git commands, with its tokens in the environment. Runs still work; upgrade git to close this: " + gitUpgrade(runtime.GOOS, osRelease())}}
}

// osRelease is /etc/os-release, empty where there is none (macOS).
func osRelease() string {
	b, _ := os.ReadFile("/etc/os-release")
	return string(b)
}

// gitUpgrade is how to get git 2.40 or later here. Debian 12 and Ubuntu 22.04
// ship an older git that their own archive never upgrades.
func gitUpgrade(goos, release string) string {
	id, like, codename := "", "", ""
	for _, line := range strings.Split(release, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		v = strings.Trim(v, `"'`)
		switch k {
		case "ID":
			id = v
		case "ID_LIKE":
			like = v
		case "VERSION_CODENAME":
			codename = v
		}
	}
	switch {
	case goos == "darwin":
		return "brew install git"
	case id == "ubuntu" || strings.Contains(like, "ubuntu"):
		return "sudo add-apt-repository ppa:git-core/ppa && sudo apt update && sudo apt install git"
	case id == "debian" && codename != "":
		return fmt.Sprintf("enable %s-backports (see backports.debian.org), then sudo apt install -t %s-backports git", codename, codename)
	case id == "fedora" || strings.Contains(like, "fedora") || strings.Contains(like, "rhel"):
		return "sudo dnf upgrade git"
	}
	return "install git 2.40 or later from your package manager or git-scm.com"
}

// preferenceProfileFindings covers the move of the operator profile from
// memory/me.md into an Operator preferences block of soul/SOUL.md. diel
// update refreshes skills/ but never diel.toml, and an instance's write_scope
// wins over skill.toml, so an instance scaffolded before the move keeps
// write_scope = "shared-memory": the skill's soul edit is then reverted and
// every run is a silent no-op. A leftover memory/me.md is no longer read by any
// skill, so what it holds is lost unless the operator moves it.
func preferenceProfileFindings(ws string, list []*skill.Skill) []Finding {
	var out []Finding
	for _, s := range list {
		if s.Name != "preference-profile" || s.Manifest.WriteScope != "global-instructions" || s.WriteScope == s.Manifest.WriteScope {
			continue
		}
		out = append(out, Finding{"warn", fmt.Sprintf("skill preference-profile now proposes the operator profile into soul/SOUL.md (skill.toml write_scope = \"global-instructions\"), but [skills.preference-profile] in diel.toml sets write_scope = %q, which wins, so its soul edit is reverted and every run changes nothing. Remove write_scope and risk from that block, or set write_scope = \"global-instructions\" and risk = \"medium\"", s.WriteScope)})
	}
	if _, err := os.Stat(filepath.Join(ws, "memory", "me.md")); err == nil {
		out = append(out, Finding{"warn", "memory/me.md is no longer read or written by any skill: the operator profile now lives in the Operator preferences block of soul/SOUL.md (see skills/preference-profile/SKILL.md). Move any line you want kept into that block, then delete memory/me.md"})
	}
	return out
}

// daemonEnvFindings warns when the operator's daemon.env exists and enabled
// local skills run without the macOS sandbox (off, or not available on this
// OS). The file sits outside the workspace, but a skill runs as the operator,
// so its read or bash tools can still open it by absolute path; only the
// sandbox denies it. Values are masked from output either way.
func daemonEnvFindings(cfg *config.File, list []*skill.Skill, goos string) []Finding {
	var found []string
	if p := daemon.EnvPath(cfg.WorkspaceDir); p != daemon.LegacyEnvPath(cfg.WorkspaceDir) {
		if _, err := os.Stat(p); err == nil {
			found = append(found, p)
		}
	}
	if len(found) == 0 {
		return nil
	}
	// Only the skills this machine schedules (due.RunsOn) are named: with
	// [scheduler] owner = "actions" an unpinned skill runs here only by hand.
	owner, _ := due.Owner(cfg)
	var open, byHand []string
	for _, s := range list {
		if !s.Enabled || s.Runtime == "actions" {
			continue
		}
		// A local computer-use run cannot be sandboxed (sandbox.LocalBrowserConflict).
		browser := computeruse.Wants(s.Capabilities) && computeruse.Local(cfg.ComputerUse, "local")
		if mode, _ := skillSandbox(cfg, s, goos); goos == "darwin" && mode == sandbox.ModeMacOS && !browser {
			continue
		}
		if due.RunsOn(s, "local", owner) {
			open = append(open, s.Name)
		} else {
			byHand = append(byHand, s.Name)
		}
	}
	if len(open) == 0 {
		if len(byHand) == 0 {
			return nil
		}
		return []Finding{{"ok", fmt.Sprintf("%s holds channel tokens and provider keys; no skill is scheduled on this machine ([scheduler] owner = %q), but a hand run (`diel run <skill>`) of an unsandboxed skill could read it", strings.Join(found, ", "), owner)}}
	}
	fix := "Set [sandbox] mode = \"macos\" (or remove the \"off\" setting, with outbound off) so runs cannot read it."
	if goos != "darwin" {
		fix = "The sandbox is macOS only, so on " + goos + " keep only the keys a local daemon needs in it, or run skills on Actions."
	}
	return []Finding{{"warn", fmt.Sprintf("%s holds channel tokens and provider keys, and %s run on this machine's schedule without the sandbox, so a skill with read or bash can read it (values are masked from output, not from the skill). %s", strings.Join(found, ", "), strings.Join(open, ", "), fix)}}
}

// reservedSecretFindings names each enabled skill that lists a reserved env
// name (PATH, RUNNER_*, DIEL_*, ...; omp.ReservedEnvName) in its secrets.
// The engine never maps one into a run or the workflow, so the skill does not
// get it (#516).
func reservedSecretFindings(list []*skill.Skill) []Finding {
	var out []Finding
	for _, s := range list {
		if !s.Enabled {
			continue
		}
		if names := skill.ReservedSecrets(s.Secrets); len(names) > 0 {
			out = append(out, Finding{"warn", skill.ReservedSecretsWarning(s.Name, names)})
		}
	}
	return out
}

// secretGrantFindings names each enabled skill that lists a GitHub, GitLab, git or ssh
// credential in its secrets but would run without a repository grant. Those
// keys reach omp only with the grant (omp.GrantGated), so the run is told the
// token is withheld (or skips, when the secret is required) instead of
// silently getting the operator's gh token as in Aeon Next before v0.2.3.
func secretGrantFindings(cfg *config.File, list []*skill.Skill) []Finding {
	var out []Finding
	origin := gitpub.OriginRepo(cfg.WorkspaceDir)
	now := time.Now().UTC()
	for _, s := range list {
		if !s.Enabled {
			continue
		}
		var gated []string
		for _, d := range s.Secrets {
			if name, _ := skill.ParseSecret(d); omp.GrantGated(name) {
				gated = append(gated, name)
			}
		}
		if len(gated) == 0 {
			continue
		}
		declared, granted := false, false
		for _, c := range s.Capabilities {
			if c != "repository_read" && c != "repository_write" {
				continue
			}
			declared = true
			if cfg.FindGrant(config.GrantWant{Cap: c, Provider: cfg.OMP.Provider, Target: origin}, now) != "" {
				granted = true
			}
		}
		switch {
		case granted:
		case !declared:
			out = append(out, Finding{"warn", fmt.Sprintf("skill %s lists %s in secrets but its manifest declares no repository_read or repository_write capability, so the run never gets them (GitHub and GitLab credentials need a repository grant). Add the capability and a [grants.<name>] for it, or drop the secret if public reads are enough.", s.Name, strings.Join(gated, ", "))})
		default:
			out = append(out, Finding{"warn", fmt.Sprintf("skill %s lists %s in secrets but no active repository grant matches it, so the run gets no GitHub or GitLab credential. Add a [grants.<name>] with repository_read (targets = [\"%s\"] to scope it), or drop the secret if public reads are enough.", s.Name, strings.Join(gated, ", "), originOrPlaceholder(origin))})
		}
	}
	return out
}

// capabilityGrantFindings names each enabled skill that declares a
// capability no active grant gives. The run is not refused: the skill runs
// without it (its envelope lists it under missing_grants, and a web skill
// stops short of its research), so this is the one place the operator sees
// it before a run. Repository caps of a skill that lists a GitHub secret are
// left to secretGrantFindings, which says it more precisely.
func capabilityGrantFindings(cfg *config.File, list []*skill.Skill) []Finding {
	var out []Finding
	origin := gitpub.OriginRepo(cfg.WorkspaceDir)
	now := time.Now().UTC()
	for _, s := range list {
		if !s.Enabled {
			continue
		}
		gatedSecret := false
		for _, d := range s.Secrets {
			if name, _ := skill.ParseSecret(d); omp.GrantGated(name) {
				gatedSecret = true
			}
		}
		_, missing := cfg.GrantStatus(s.Capabilities, "", cfg.OMP.Provider, origin, now)
		var report []string
		for _, c := range missing {
			if gatedSecret && (c == "repository_read" || c == "repository_write") {
				continue
			}
			report = append(report, c)
		}
		if len(report) == 0 {
			continue
		}
		q := make([]string, len(report))
		for i, c := range report {
			q[i] = strconv.Quote(c)
		}
		out = append(out, Finding{"warn", fmt.Sprintf("skill %s declares %s but no active grant gives it, so it runs without it. To allow it, add [grants.%s] capabilities = [%s] to diel.toml.", s.Name, strings.Join(report, ", "), s.Name, strings.Join(q, ", "))})
	}
	return out
}

// grantOriginFindings names each repository grant target that has this
// workspace's repo name under another owner. Runs look a repository grant up
// by the origin, an exact owner/name match, so a grant still naming the owner
// from before a repo transfer never matches and every skill under it runs
// without its GitHub token. A target that is another repo entirely is left
// alone: a repository_write grant may cover an upstream repo for a PR.
func grantOriginFindings(cfg *config.File, origin string) []Finding {
	origin = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(origin)), ".git")
	owner, name, ok := strings.Cut(origin, "/")
	if !ok || owner == "" || name == "" {
		return nil
	}
	var out []Finding
	for _, gname := range slices.Sorted(maps.Keys(cfg.Grants)) {
		g := cfg.Grants[gname]
		if g.Revoked || (!slices.Contains(g.Capabilities, "repository_read") && !slices.Contains(g.Capabilities, "repository_write")) {
			continue
		}
		for _, t := range g.Targets {
			tl := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(t)), ".git")
			to, tn, ok := strings.Cut(tl, "/")
			if !ok || tn != name || to == owner {
				continue
			}
			out = append(out, Finding{"warn", fmt.Sprintf("grant %s targets %s, but this workspace's origin is %s, so runs here never match it and skills under it get no GitHub token. If the repo moved, set targets to [\"%s\"].", gname, strings.TrimSpace(t), origin, origin)})
		}
	}
	return out
}

// modelGrantFindings names each enabled skill that lists a model-provider
// credential (omp.ModelCredential) in its secrets that no model_credentials
// grant lets through. The run withholds it (or skips, when it is required)
// instead of handing the skill the operator's model login as before v0.2.4.
func modelGrantFindings(cfg *config.File, list []*skill.Skill) []Finding {
	var out []Finding
	now := time.Now().UTC()
	for _, s := range list {
		if !s.Enabled {
			continue
		}
		var withheld, providers []string
		for _, d := range s.Secrets {
			name, _ := skill.ParseSecret(d)
			ids := omp.ModelCredentialProviders(name)
			if len(ids) == 0 {
				continue
			}
			granted := false
			for _, p := range ids {
				if cfg.FindGrant(config.GrantWant{Cap: omp.ModelCredentialCap, Provider: cfg.OMP.Provider, Target: p}, now) != "" {
					granted = true
					break
				}
			}
			if !granted {
				withheld = append(withheld, name)
				for _, p := range ids {
					if !slices.Contains(providers, p) {
						providers = append(providers, p)
					}
				}
			}
		}
		if len(withheld) == 0 {
			continue
		}
		out = append(out, Finding{"warn", fmt.Sprintf("skill %s lists model-provider credentials %s in secrets but no model_credentials grant covers them, so the run does not get them (the engine's own model login is not the skill's). Add [grants.<name>] capabilities = [\"model_credentials\"] targets = [\"%s\"] (only the providers you mean), or leave it so the skill skips that step.", s.Name, strings.Join(withheld, ", "), strings.Join(providers, "\", \""))})
	}
	return out
}

// localModelCredentialFindings names each enabled skill that can run here
// and lists model-provider credentials a model_credentials grant lets through
// locally, none of which is set on this machine. The engine's own omp login is
// never handed to a skill, so a local run skips the step that needs one
// (a scanner skill's deepsec) while Actions, which has the repo's setup-token,
// runs it.
func localModelCredentialFindings(cfg *config.File, list []*skill.Skill) []Finding {
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		return nil
	}
	var out []Finding
	now := time.Now().UTC()
	for _, s := range list {
		if !s.Enabled || s.Runtime == "actions" {
			continue
		}
		var granted []string
		set, claude := false, false
		for _, d := range s.Secrets {
			name, _ := skill.ParseSecret(d)
			for _, p := range omp.ModelCredentialProviders(name) {
				if cfg.FindGrant(config.GrantWant{Cap: omp.ModelCredentialCap, Runtime: "local", Provider: cfg.OMP.Provider, Target: p}, now) == "" {
					continue
				}
				granted = append(granted, name)
				set = set || strings.TrimSpace(os.Getenv(name)) != ""
				claude = claude || p == "anthropic"
				break
			}
		}
		if len(granted) == 0 || set {
			continue
		}
		fix := "set one with `diel secrets set <NAME>` to run that step here"
		if claude {
			fix = "for the Claude subscription, run `claude setup-token` and store the sk-ant-oat token with `diel secrets set CLAUDE_CODE_OAUTH_TOKEN` (the same token Actions uses)"
		}
		out = append(out, Finding{"warn", fmt.Sprintf("skill %s can use %s (a model_credentials grant covers them) but none is set on this machine, so a local run skips the step that needs one; the engine's own omp login is never handed to a skill. To run it locally, %s", s.Name, strings.Join(granted, ", "), fix)})
	}
	return out
}

func originOrPlaceholder(origin string) string {
	if origin == "" {
		return "owner/repo"
	}
	return origin
}

// mcpServerRefFindings surfaces the bare-server-name footgun (issue #189): an
// enabled skill that lists a configured tool server by its bare name instead of a
// dotted `server.tool` entry. serverWanted matches the bare name, so omp launches
// the server, but omp mounts its tools as mcp__<server>_<tool> - the bare token
// never resolves to a tool, so the run sees zero of that server's tools and the
// model gets an "Unknown tool" error. It returns nothing when no tool servers are
// configured.
func mcpServerRefFindings(cfg *config.File, list []*skill.Skill) []Finding {
	servers := map[string]bool{}
	for _, s := range cfg.Tools.Servers {
		if n := strings.TrimSpace(s.Name); n != "" {
			servers[n] = true
		}
	}
	if len(servers) == 0 {
		return nil
	}
	var out []Finding
	seen := map[string]bool{}
	for _, sk := range list {
		if !sk.Enabled {
			continue
		}
		for _, t := range sk.Tools {
			t = strings.TrimSpace(t)
			if t == "" || strings.HasPrefix(t, "mcp__") || strings.Contains(t, ".") {
				continue
			}
			if servers[t] && !seen[t] {
				seen[t] = true
				out = append(out, Finding{"warn", fmt.Sprintf("tool server %q is referenced by its bare name; omp mounts its tools as %s<tool>, so the bare name resolves to no tool and the run sees none of its tools. Reference a specific tool as %q.", t, capability.MountPrefix(t), t+".<tool>")})
			}
		}
	}
	return out
}

// mountCollisionFindings flags tool servers whose names omp normalizes to the
// same mount prefix ("browser-use" and "browser_use" both mount as
// mcp__browser_use_<tool>): their tools collide, and the engine cannot tell
// which server a mounted tool belongs to.
func mountCollisionFindings(cfg *config.File) []Finding {
	byPrefix := map[string][]string{}
	var prefixes []string
	for _, s := range cfg.Tools.Servers {
		n := strings.TrimSpace(s.Name)
		if n == "" {
			continue
		}
		p := capability.MountPrefix(n)
		if byPrefix[p] == nil {
			prefixes = append(prefixes, p)
		}
		byPrefix[p] = append(byPrefix[p], n)
	}
	var out []Finding
	for _, p := range prefixes {
		if names := byPrefix[p]; len(names) > 1 {
			out = append(out, Finding{"error", fmt.Sprintf("tool servers %s all mount their tools as %s<tool> (omp turns any character outside [a-z0-9_] into \"_\"), so their tools collide. Rename all but one.", quoteList(names), p)})
		}
	}
	return out
}

func quoteList(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = fmt.Sprintf("%q", n)
	}
	return strings.Join(q, ", ")
}

// commandAvailable reports whether a tool-server command resolves, either as an
// absolute/relative path that exists or as a name found on PATH.
func commandAvailable(cmd string) bool {
	if strings.ContainsRune(cmd, filepath.Separator) {
		_, err := os.Stat(cmd)
		return err == nil
	}
	_, err := exec.LookPath(cmd)
	return err == nil
}

func Print(findings []Finding) string {
	var b strings.Builder
	b.WriteString("Diel doctor\n")
	for _, f := range findings {
		b.WriteString("- [")
		b.WriteString(f.Level)
		b.WriteString("] ")
		b.WriteString(f.Msg)
		b.WriteByte('\n')
	}
	return b.String()
}

// providerFindings flags an [omp] provider Diel does not know: init
// refuses one, and a hand edit like "antropic" fails every run.
func providerFindings(provider string) []Finding {
	if auth.KnownProvider(provider) {
		return nil
	}
	var ids []string
	for _, c := range auth.ProviderChoices() {
		ids = append(ids, c.ID)
	}
	msg := fmt.Sprintf("[omp] provider %q is not a provider Diel knows, so a run fails unless omp itself has that id; use one of: %s (all of them: diel auth providers)", provider, strings.Join(ids, ", "))
	if s := config.Suggest(provider, auth.KnownProviders()); s != "" {
		msg += fmt.Sprintf(". Did you mean %q?", s)
	}
	return []Finding{{"warn", msg}}
}

// sqliteFindings warns when the sqlite3 CLI is missing: Diel reads the omp
// login vault with it, and without it a run fails open on masking the
// credentials saved there.
func sqliteFindings(has bool, install func() string) []Finding {
	if has {
		return nil
	}
	return []Finding{{"warn", "sqlite3 is not installed: `diel auth status` cannot read your omp logins, and runs cannot mask the logins saved in the omp vault from their output. Install it: " + install()}}
}

// disabledDelegateFindings lists the disabled skills in an enabled skill's
// delegate list. An unattended run of the parent (the heartbeat loop's
// monolith, a schedule, an event) is refused when it hands off to one, so a
// worker left off for review never runs from there until it is enabled
// (issue #515). A "*" entry names no skill, so it is not checked.
// skillLoadFindings names each skill skill.List leaves out, so it does not
// just vanish from the schedule: a skills/<name> directory that fails to load
// or a configured skill with no directory (#546). An enabled one is an error,
// since run-due never schedules it; a disabled one is a warning.
func skillLoadFindings(ws string, cfg *config.File) []Finding {
	var out []Finding
	for _, p := range skill.LoadProblems(ws, cfg) {
		if cfg.Skill(p.Name).Enabled {
			out = append(out, Finding{"error", fmt.Sprintf("skill %s is enabled but does not load (%v); run-due never schedules it", p.Name, p.Err)})
		} else {
			out = append(out, Finding{"warn", fmt.Sprintf("skill %s does not load (%v); it cannot run until fixed", p.Name, p.Err)})
		}
	}
	return out
}

// writableFindings checks that a run can write the folders every run writes
// (the same list runner.WorkspaceWritable checks before a run): a read-only
// memory/ or .diel used to pass doctor and fail each run on a raw permission
// error. A folder not made yet is checked through the nearest one that
// exists, which is where it would be created. Nothing is left behind.
func writableFindings(ws string) []Finding {
	for _, rel := range []string{".diel", "memory", "memory/events"} {
		dir := filepath.Join(ws, filepath.FromSlash(rel))
		for {
			if _, err := os.Stat(dir); err == nil || dir == ws || filepath.Dir(dir) == dir {
				break
			}
			dir = filepath.Dir(dir)
		}
		f, err := os.CreateTemp(dir, ".diel-write-check-")
		if err != nil {
			why := err.Error()
			var pe *os.PathError
			if errors.As(err, &pe) {
				why = pe.Err.Error()
			}
			return []Finding{{"error", fmt.Sprintf("cannot write %s (%s): check the folder's permissions; every run fails until it is writable", rel, why)}}
		}
		name := f.Name()
		_ = f.Close()
		_ = os.Remove(name)
	}
	return nil
}

// badRecordFindings names the run records that no longer decode (truncated,
// garbled): every listing leaves them out, so without this the run just
// vanished from status, usage and health.
func badRecordFindings(ws string) []Finding {
	store := ledger.New(ws)
	_, bad, err := store.ListWithErrors()
	if err != nil {
		return []Finding{{"warn", "cannot read memory/events: " + err.Error()}}
	}
	if w := store.BadRecordsWarning(bad); w != "" {
		return []Finding{{"warn", w}}
	}
	return nil
}

// circuitFindings names each enabled skill the circuit breaker has paused:
// it reads as enabled everywhere else and simply never comes due.
func circuitFindings(cfg *config.File, now time.Time) []Finding {
	cron, err := ledger.New(cfg.WorkspaceDir).PeekCron()
	if err != nil {
		return nil
	}
	list, _ := skill.List(cfg.WorkspaceDir, cfg)
	var out []Finding
	for _, s := range list {
		if !s.Enabled {
			continue
		}
		if until, open := due.CircuitOpen(cfg, cron[s.Name], now); open {
			out = append(out, Finding{"warn", fmt.Sprintf("skill %s is paused by the circuit breaker until %s after %d failed runs in a row; fix the cause (diel status), then `diel circuit reset %s`", s.Name, until.Local().Format("2006-01-02 15:04 MST"), cron[s.Name].ConsecutiveFails, s.Name)})
		}
	}
	return out
}

// skillManifestKeyFindings names the skill.toml keys no Manifest field reads.
// Every skill directory is checked, enabled or not: the manifest is the only
// authoring surface, and a typo such as `secret` for `secrets` silently
// removes the declaration that the secrets checks depend on.
func skillManifestKeyFindings(ws string) []Finding {
	ents, err := os.ReadDir(filepath.Join(ws, "skills"))
	if err != nil {
		return nil
	}
	var out []Finding
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		rel := filepath.Join("skills", e.Name(), "skill.toml")
		raw, err := os.ReadFile(filepath.Join(ws, rel))
		if err != nil {
			continue
		}
		unknown, err := skill.UnknownKeys(raw)
		if err != nil || len(unknown) == 0 {
			continue
		}
		var keys, hints []string
		for _, u := range unknown {
			keys = append(keys, u.Key)
			if u.Hint != "" {
				hints = append(hints, u.Hint)
			}
		}
		msg := rel + ": unknown key(s) " + strings.Join(keys, ", ")
		if len(hints) > 0 {
			msg += " (did you mean " + strings.Join(hints, ", ") + "?)"
		}
		out = append(out, Finding{"warn", msg + "; they are ignored"})
	}
	return out
}

func disabledDelegateFindings(cfg *config.File) []Finding {
	parents := make([]string, 0, len(cfg.Skills))
	for name := range cfg.Skills {
		parents = append(parents, name)
	}
	sort.Strings(parents)
	var out []Finding
	for _, parent := range parents {
		sc := cfg.Skills[parent]
		if !sc.Enabled {
			continue
		}
		var off []string
		for _, child := range sc.Delegate.Skills {
			child = strings.TrimSpace(child)
			if child == "" || child == "*" || cfg.Skill(child).Enabled || slices.Contains(off, child) {
				continue
			}
			off = append(off, child)
		}
		if len(off) == 0 {
			continue
		}
		sort.Strings(off)
		who := "skill " + parent
		if parent == "monolith" && cfg.Heartbeat.Enabled {
			who = "the heartbeat loop's monolith"
		}
		out = append(out, Finding{"warn", fmt.Sprintf("%s delegates to disabled skill(s) %s; an unattended %s run (heartbeat loop, schedule or event) is refused when it hands off to one. Inspect each, then set [skills.<name>] enabled = true, or drop it from [skills.%s.delegate] skills", who, strings.Join(off, ", "), parent, parent)})
	}
	return out
}

func skillNamed(list []*skill.Skill, name string) *skill.Skill {
	for _, s := range list {
		if s.Name == name {
			return s
		}
	}
	return nil
}
