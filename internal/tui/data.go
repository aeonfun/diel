package tui

import (
	"context"
	"fmt"
	"github.com/aeonfun/aeon-next/internal/gitsafe"
	"github.com/aeonfun/aeon-next/internal/update"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/chat"
	"github.com/aeonfun/aeon-next/internal/computeruse"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/due"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/health"
	"github.com/aeonfun/aeon-next/internal/heartbeat"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/pack"
	"github.com/aeonfun/aeon-next/internal/runner"
	"github.com/aeonfun/aeon-next/internal/secrets"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// snapshot is one read of everything the dashboard shows. It is assembled off
// the UI goroutine (loadCmd) so a slow ledger scan never blocks keypresses.
// Every field here comes from a pure read - no file/git writes - so the 2s poll
// stays side-effect free; heavier or shell-out reads (doctor, auth, trace) load
// on-demand when their overlay opens, never on the tick.
type snapshot struct {
	runs       []*ledger.Record
	skills     []*skill.Skill
	due        []string
	dueItems   []due.Item
	health     []health.Row
	nextWake   heartbeat.NextWake
	hasWake    bool
	spendToday float64
	intentions []heartbeat.Intention
	packs      []pack.Entry // packs/lock.json, for the /pack verify|remove autocomplete
	// cuStopped mirrors the computer-use emergency stop file, so the palette can
	// offer "clear emergency stop" without a stat on every rebuild.
	cuStopped bool
	// update is the offer from the last update check ("" = nothing new), for
	// the header badge.
	update string
	err    error

	// pendingApprovals counts runs awaiting a go/no-go, from the loaded runs.
	pendingApprovals int

	// cfg is aeon.toml re-read because it changed on disk since the last
	// snapshot (an edit outside the TUI), or nil when it did not. Update adopts
	// it, so a hand edit shows up without a restart.
	cfg *config.File
}

// loadedMsg carries a fresh snapshot back to Update.
type loadedMsg struct{ snap snapshot }

// tickMsg drives the periodic auto-refresh.
type tickMsg time.Time

// actionMsg reports the outcome of a palette action (run, reconcile, sync,
// react, outbox retry, skill toggle) as a one-line status. reloadCfg asks Update
// to re-read aeon.toml from disk before refreshing, for actions that edit it.
// settlesRun marks the message that ends the tracked run-like op (a skill run, a
// heartbeat tick, a reconcile), so Update clears runCancel on exactly that
// message even while another async op is still in flight. Update copies every
// status into the transcript so the result outlives the footer status expiry.
type actionMsg struct {
	status     string
	isErr      bool
	reloadCfg  bool
	settlesRun bool
}

// BusyStatus is the status an action reports when it declined to touch the
// workspace because a run (TUI, daemon, or tick) holds the run lock.
const BusyStatus = "workspace busy - a run holds the lock; try again when it settles"

// LockedAction runs body under the workspace run lock and returns its message.
// runner.Run snapshots the whole workspace and reverts every out-of-scope change
// when it finishes, so a TUI write that lands mid-run (a reaction, an approval,
// an aeon.toml toggle) would be silently undone. The lock is a file lock, so it
// also excludes the daemon and a scheduled tick. It never waits: a held lock
// returns an actionMsg with BusyStatus and body does not run. The lease is
// renewed while body runs, so a slow action (a push, a PR merge, a reconcile
// that re-runs a skill) is never reclaimed as abandoned.
func LockedAction(workspace string, body func() tea.Msg) tea.Cmd {
	return func() tea.Msg {
		lockToken, release, ok, err := runner.AcquireRunLockToken(workspace, time.Now())
		if err != nil {
			return actionMsg{status: "run lock: " + err.Error(), isErr: true}
		}
		if !ok {
			return actionMsg{status: BusyStatus}
		}
		defer release()
		defer runner.StartLockRenewal(workspace, lockToken)()
		return body()
	}
}

// lockedCfg is LockedAction on cfg's workspace, read when the cmd runs rather
// than when it is built, so building an action on a config-less model (tests,
// an early key press) stays inert until it is actually executed.
func lockedCfg(cfg *config.File, body func() tea.Msg) tea.Cmd {
	return func() tea.Msg { return LockedAction(cfg.WorkspaceDir, body)() }
}

// settling marks the actionMsg cmd returns as the one that settles the tracked
// run-like op, whichever path it returns from (success, error, or busy). Any
// other message (runBusyMsg) passes through untouched.
func settling(cmd tea.Cmd) tea.Cmd {
	return func() tea.Msg {
		msg := cmd()
		if am, ok := msg.(actionMsg); ok {
			am.settlesRun = true
			return am
		}
		return msg
	}
}

// runBusyMsg reports that a manual run could not acquire the workspace run lock
// (the daemon or another run holds it) even though the TUI optimistically
// dispatched it. Update undoes the launch and requeues the run at the front so
// the pump retries it once the lock frees, instead of surfacing a busy error. It
// carries the whole runReq, so a granted confirmation and an operator var are
// preserved across the requeue rather than dropped.
type runBusyMsg struct{ req runReq }

const refreshInterval = 2 * time.Second

func tick() tea.Cmd {
	return tea.Tick(refreshInterval, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// loadCmd reads the ledger, skills, due list, and health ranking. Health uses
// the pure Rank (not Refresh) so a 2s poll never writes files or dirties git.
func loadCmd(cfg *config.File) tea.Cmd {
	return func() tea.Msg {
		return loadedMsg{snap: load(cfg)}
	}
}

func load(cfg *config.File) (s snapshot) {
	now := time.Now().UTC()
	if fresh, err := reloadChangedConfig(cfg); err != nil {
		// s is the named result, so this lands on every return path below.
		defer func() {
			if s.err == nil {
				s.err = fmt.Errorf("aeon.toml changed but does not load (%v); keeping the loaded config", err)
			}
		}()
	} else if fresh != nil {
		s.cfg = fresh
		cfg = fresh
	}
	store := ledger.New(cfg.WorkspaceDir)
	recs, bad, err := store.ListWithErrors()
	if err != nil {
		s.err = err
		return s
	}
	s.runs = recs
	s.pendingApprovals = countPendingApprovals(recs)
	if st, ok := update.FreshCache(cfg.WorkspaceDir, cfg); ok && st.Error == "" && st.Pending() {
		if st.Behind {
			s.update = "update " + update.Display(st.Latest)
		} else {
			s.update = "pack updates"
		}
	}
	// A corrupt ledger file must not hide the runs that decode fine: keep the valid
	// history and surface the corruption in the sidebar instead of silently dropping it.
	if len(bad) > 0 {
		s.err = fmt.Errorf("ledger: %d corrupt record(s) (e.g. %s: %v)", len(bad), bad[0].ID, bad[0].Err)
	}
	cron, _ := store.LoadCron()
	list, err := skill.List(cfg.WorkspaceDir, cfg)
	if err != nil {
		s.err = err
		return s
	}
	s.skills = list
	if items, err := due.Items(cfg, list, cron, now); err == nil {
		s.dueItems = items
		names := make([]string, 0, len(items))
		for _, it := range items {
			names = append(names, it.Name)
		}
		s.due = names
	}
	s.health = health.Rank(recs, cron)
	if nw, ok, err := heartbeat.Next(cfg.WorkspaceDir); err == nil && ok {
		s.nextWake = nw
		s.hasWake = true
	}
	s.spendToday = ledger.SpendSince(recs, runner.StartOfDay(now, cfg.Scheduler.Timezone), cfg.Scheduler.CostCapBasis)
	if ints, err := heartbeat.OpenIntentions(cfg.WorkspaceDir); err == nil {
		s.intentions = ints
	}
	if lock, err := pack.LoadLock(cfg.WorkspaceDir); err == nil {
		s.packs = lock.Packs
	}
	s.cuStopped = computeruse.Stopped(cfg.WorkspaceDir)
	return s
}

// cfgStamp identifies one on-disk version of aeon.toml by mtime and size.
type cfgStamp struct {
	mod  time.Time
	size int64
}

// cfgSeen records, per aeon.toml path, the version the snapshot last handed to
// Update, so the 2s poll re-parses the file only when it changed. It is memory
// only: load stays free of file and repo writes.
var cfgSeen = struct {
	sync.Mutex
	stamps map[string]cfgStamp
}{stamps: map[string]cfgStamp{}}

// reloadChangedConfig stats cfg's aeon.toml and, when its mtime or size moved
// since the last snapshot, loads it (a pure read) and returns the fresh config.
// The first sighting of a path only records its stamp: the model's config was
// just loaded from it. nil, nil means nothing changed (or there is no file to
// watch). A file that no longer loads returns the error and is retried on the
// next poll, so the error stays visible until the file is fixed.
func reloadChangedConfig(cfg *config.File) (*config.File, error) {
	if cfg == nil || cfg.Path == "" {
		return nil, nil
	}
	st, err := os.Stat(cfg.Path)
	if err != nil {
		return nil, nil
	}
	cur := cfgStamp{mod: st.ModTime(), size: st.Size()}
	cfgSeen.Lock()
	defer cfgSeen.Unlock()
	prev, seen := cfgSeen.stamps[cfg.Path]
	if !seen {
		cfgSeen.stamps[cfg.Path] = cur
		return nil, nil
	}
	if prev == cur {
		return nil, nil
	}
	fresh, err := config.Load(cfg.Path)
	if err != nil {
		return nil, err
	}
	cfgSeen.stamps[cfg.Path] = cur
	return fresh, nil
}

// lockedConfirmKinds are the confirm kinds whose action runs under the run
// lock and edits aeon.toml, packs/ or skills/. askConfirm refuses them up front
// while a run holds the lock, so the operator is not asked y/n only to hear
// "busy" after saying yes.
var lockedConfirmKinds = map[string]bool{
	"enable": true, "disable": true,
	"source-set": true, "source-clear": true,
	"pack-install": true, "pack-remove": true, "pack-verify": true, "pack-update": true,
	"outbound-approve": true, "outbound-reject": true, "update-apply": true,
}

// runLockHeld is runner.RunLockHeld, swappable in tests.
var runLockHeld = runner.RunLockHeld

// workspaceBusy is the advisory pre-confirm check: a live holder has the run
// lock right now. The action still takes the lock itself (LockedAction), since
// the lock can change hands between this check and the confirm.
func (m model) workspaceBusy() bool {
	return m.cfg != nil && m.cfg.WorkspaceDir != "" && runLockHeld(m.cfg.WorkspaceDir, time.Now())
}

// refuseBusyConfirm reports BusyStatus instead of arming a confirm for a
// lock-taking kind while the workspace is busy. busy is false when the confirm
// may open.
func (m model) refuseBusyConfirm(kind string) (_ model, busy bool) {
	if !lockedConfirmKinds[kind] || !m.workspaceBusy() {
		return m, false
	}
	m.status = BusyStatus
	m.statusErr = false
	return m, true
}

// runSkillCmd runs a skill on a background goroutine under the shared run lock,
// so a manual run from the TUI cannot race the daemon or a scheduled tick. A
// busy lock is not an error: it hands back runBusyMsg so Update requeues the
// skill and the pump retries it when the lock frees.
func runSkillCmd(ctx context.Context, cfg *config.File, req runReq) tea.Cmd {
	return func() tea.Msg {
		lockToken, release, ok, err := runner.AcquireRunLockToken(cfg.WorkspaceDir, time.Now())
		if err != nil {
			return actionMsg{status: err.Error(), isErr: true}
		}
		if !ok {
			return runBusyMsg{req: req}
		}
		defer release()
		defer runner.StartLockRenewal(cfg.WorkspaceDir, lockToken)()
		opts, deps := req.runOptions(), runner.Defaults()
		var rec *ledger.Record
		pullErr := ""
		if req.resume != "" {
			// Its checkpoint lives in this checkout's .aeon/, so a resume runs on
			// the local state, as aeon resume does.
			rec, err = runner.Resume(ctx, cfg, req.resume, req.force, opts, deps)
		} else {
			// Run on what the daemon and Actions published, as aeon run does. A
			// failed pull runs on the local state, which the publish step rebases.
			if !opts.NoGit {
				if perr := runner.PullWorkspace(ctx, cfg, deps); perr != nil {
					pullErr = "; pull failed, ran on local state: " + perr.Error()
				}
			}
			rec, err = runner.Run(ctx, cfg, opts, deps)
		}
		if err != nil {
			return actionMsg{status: fmt.Sprintf("%s: %v", req.skill, err), isErr: true}
		}
		if rec == nil {
			return actionMsg{status: req.skill + ": no record", isErr: true}
		}
		bad := rec.SkillSuccess != nil && !*rec.SkillSuccess
		return actionMsg{
			status: fmt.Sprintf("%s %s (%s)%s", req.skill, runStatusLabel(rec), shortRunID(rec.ID), pullErr),
			isErr:  bad,
		}
	}
}

// reconcileCmd runs runner.Maintain under the run lock: it marks runs partial
// and can re-dispatch stuck skills, so it must never overlap a live run (it
// would mark that run partial) or a queued one. ctx is the tracked op's cancel,
// so quit and ctrl+x interrupt a re-dispatched run.
func reconcileCmd(ctx context.Context, cfg *config.File) tea.Cmd {
	return lockedCfg(cfg, func() tea.Msg {
		stuck, partial, retried, delivered, err := runner.Maintain(ctx, cfg, runner.Options{}, runner.Defaults())
		if err != nil {
			return actionMsg{status: "reconcile: " + err.Error(), isErr: true}
		}
		return actionMsg{status: fmt.Sprintf("reconcile stuck=%d partial=%d retried=%d delivered=%d", stuck, partial, retried, delivered)}
	})
}

// startReconcile dispatches a confirmed reconcile as a tracked op, the same
// shape as startTick: it owns runCancel so the queue pump waits on it and quit
// or ctrl+x can interrupt it, and a run already in flight means the lock is
// taken, so it reports busy instead of stacking a second holder.
func (m model) startReconcile() (tea.Model, tea.Cmd) {
	if m.runCancel != nil {
		m.status = "workspace busy - reconcile not started"
		m.statusErr = false
		return m, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.runCancel = cancel
	m.inflight++
	m.status = ""
	return m, tea.Batch(settling(reconcileCmd(ctx, m.cfg)), m.spinner.Tick)
}

func syncCmd(cfg *config.File) tea.Cmd {
	// Under the run lock: the pull can bring in files a live run would revert.
	return lockedCfg(cfg, func() tea.Msg {
		if gitpub.OriginURL(cfg.WorkspaceDir) == "" {
			return actionMsg{status: "nothing to sync: no git remote named origin"}
		}
		if err := runner.SyncWorkspace(context.Background(), cfg, runner.Defaults()); err != nil {
			return actionMsg{status: "sync: " + err.Error(), isErr: true}
		}
		return actionMsg{status: "synced"}
	})
}

// pulledMsg reports the pull the TUI makes when it opens. It is not an
// actionMsg: it settles no tracked op, so it must not touch inflight.
type pulledMsg struct {
	status string
	isErr  bool
}

// pullCmd brings the workspace up to origin when the TUI opens, so the
// dashboard shows what the daemon and Actions published. It is the pull half
// of sync and never pushes; a busy workspace or no origin skips it quietly.
func pullCmd(cfg *config.File) tea.Cmd {
	return func() tea.Msg {
		if cfg == nil || cfg.WorkspaceDir == "" || gitpub.OriginURL(cfg.WorkspaceDir) == "" {
			return nil
		}
		release, ok, err := runner.AcquireRunLock(cfg.WorkspaceDir, time.Now())
		if err != nil || !ok {
			return nil
		}
		defer release()
		before, _ := (gitpub.Git{}).HeadSHA(cfg.WorkspaceDir)
		if err := runner.PullWorkspace(context.Background(), cfg, runner.Defaults()); err != nil {
			return pulledMsg{status: "pull: " + err.Error(), isErr: true}
		}
		if after, _ := (gitpub.Git{}).HeadSHA(cfg.WorkspaceDir); after != before {
			return pulledMsg{status: "pulled from origin"}
		}
		return nil
	}
}

// reactCmd records a human up/down reaction on a run (the single reward signal),
// under the run lock so a live run cannot revert the ledger edit.
func reactCmd(cfg *config.File, runID, rank string) tea.Cmd {
	if runID == "" {
		return func() tea.Msg { return actionMsg{status: "react: no run selected", isErr: true} }
	}
	return lockedCfg(cfg, func() tea.Msg {
		// An empty operator lets React fall back to $AEON_OPERATOR, then
		// "operator", the same attribution the CLI's `react` records.
		rec, err := runner.React(cfg, runID, rank, "", "", time.Now(), gitpub.Git{}, false)
		if err != nil {
			return actionMsg{status: "react: " + err.Error(), isErr: true}
		}
		return actionMsg{status: fmt.Sprintf("reacted %s on %s", rank, shortRunID(rec.ID))}
	})
}

// toggleSkillCmd flips a skill's enabled flag in aeon.toml, re-renders the
// Actions workflow's skill secret list the way `pack enable` does (the workflow
// maps exactly the secrets the enabled skills get), and commits those files
// alone (anything else the operator staged stays staged and out of the commit).
// want is "enable" or "disable". reloadCfg is set so the roster reflects the new
// state immediately. It holds the run lock: a run in flight would revert the
// aeon.toml edit.
func toggleSkillCmd(cfg *config.File, name, want string) tea.Cmd {
	return lockedCfg(cfg, func() tea.Msg {
		if err := pack.SetSkillEnabled(cfg.WorkspaceDir, name, want); err != nil {
			return actionMsg{status: fmt.Sprintf("toggle %s: %v", name, err), isErr: true}
		}
		paths := []string{"aeon.toml"}
		note, wrote := syncWorkflowSecrets(cfg)
		if wrote {
			paths = append(paths, secrets.WorkflowPath(cfg.WorkspaceDir))
		}
		// CommitPaths commits only these paths, so a file the operator staged by
		// hand never rides along with the toggle.
		committed, cerr := (gitpub.Git{}).CommitPaths(cfg.WorkspaceDir, paths, "tui: "+want+" "+name)
		status, isErr := commitNote(name+" "+want+"d", committed, cerr)
		if note != "" {
			status += "; " + note
		}
		return actionMsg{status: status, isErr: isErr, reloadCfg: true}
	})
}

// syncWorkflowSecrets re-renders the workflow's skill secret block from the
// aeon.toml on disk. wrote reports that it rewrote the workflow; note says what
// the block now maps, or why it could not be updated, and is "" when nothing
// changed (or there is no workflow).
func syncWorkflowSecrets(cfg *config.File) (note string, wrote bool) {
	fresh, err := config.Load(cfg.Path)
	if err != nil {
		return "workflow not updated: " + err.Error(), false
	}
	items, err := secrets.Required(fresh, fresh.WorkspaceDir)
	if err != nil {
		return "workflow not updated: " + err.Error(), false
	}
	names, changed, err := secrets.SyncFile(fresh, items)
	switch {
	case err != nil:
		return "workflow not updated: " + err.Error(), false
	case !changed:
		return "", false
	case len(names) == 0:
		return "the workflow now maps no skill secrets and ticks for the enabled skills", true
	}
	return "the workflow now maps " + strings.Join(names, ", ") + " and ticks for the enabled skills", true
}

// watchdogCmd runs the out-of-process reliability backstop: it reports or reclaims
// a wedged run past the hard ceiling (hardMax=0 uses the default). This is the one
// TUI action that can SIGKILL a stuck run's process group, so it is operator-only.
func watchdogCmd(cfg *config.File) tea.Cmd {
	return func() tea.Msg {
		res, err := runner.Watchdog(cfg.WorkspaceDir, time.Now(), 0)
		if err != nil {
			return actionMsg{status: "watchdog: " + err.Error(), isErr: true}
		}
		status := "watchdog: " + res.Action
		if res.Detail != "" {
			status += " - " + res.Detail
		}
		return actionMsg{status: status}
	}
}

// commitDiff shells `git show` for one commit and returns the styled aeon.toml
// diff lines, or nil on any error (best effort - a missing repo or bad sha never
// breaks the transcript).
func commitDiff(workspace, sha string) []string {
	if workspace == "" || sha == "" {
		return nil
	}
	// Full-file context (-U) so formatCommitDiff can always see the [section]
	// header above each change; it prints only the changed lines and headers.
	out, err := exec.Command("git", gitsafe.With("-C", workspace, "show", "--format=", "-U100000", sha, "--", "aeon.toml")...).Output()
	if err != nil {
		return nil
	}
	return formatCommitDiff(string(out))
}

// pendingDiff renders a held settings-assistant edit like commitDiff renders a
// committed one, diffing the two versions of aeon.toml with git diff
// --no-index in a temp dir.
func pendingDiff(p *chat.Pending) []string {
	dir, err := os.MkdirTemp("", "aeon-chat-diff-")
	if err != nil {
		return nil
	}
	defer os.RemoveAll(dir)
	a, b := filepath.Join(dir, "a.toml"), filepath.Join(dir, "b.toml")
	if os.WriteFile(a, p.Before, 0o600) != nil || os.WriteFile(b, p.After, 0o600) != nil {
		return nil
	}
	// --no-index exits 1 when the files differ; the diff is still on stdout.
	// Plain git, not gitsafe.With: its --attr-source needs a repository, and
	// the temp dir is in none. No attributes file is read here either.
	cmd := exec.Command("git", "-c", "core.attributesFile=/dev/null", "diff", "--no-index", "--no-color", "--no-ext-diff", "-U100000", a, b)
	cmd.Env = gitsafe.Env(os.Environ())
	out, _ := cmd.Output()
	return formatCommitDiff(string(out))
}

// formatCommitDiff turns raw `git show` unified-diff output into styled transcript
// lines: additions in gold, deletions in red, file and hunk headers skipped. Each
// run of changes is preceded by its enclosing TOML [section] header (dim), taken
// from the context and changed lines above it, so a bare `-enabled = true` reads
// as belonging to [skills.digest]. A header that is itself added or removed is
// shown as that change, not repeated. It caps the output at ~20 lines and
// appends a dim "..." when it truncated.
func formatCommitDiff(raw string) []string {
	const maxLines = 20
	var out []string
	truncated := false
	section, shown := "", "" // enclosing header so far, and the last one printed
	emit := func(line string) {
		if len(out) >= maxLines {
			truncated = true
			return
		}
		out = append(out, line)
	}
	for _, ln := range strings.Split(raw, "\n") {
		switch {
		case ln == "",
			strings.HasPrefix(ln, "diff "),
			strings.HasPrefix(ln, "index "),
			strings.HasPrefix(ln, "+++"),
			strings.HasPrefix(ln, "---"):
			continue
		case strings.HasPrefix(ln, "@@"):
			// A new hunk: the header above it is unknown unless git's hunk context
			// names it (or its context lines show it).
			section = tomlHeader(hunkContext(ln))
			continue
		case strings.HasPrefix(ln, " "):
			if h := tomlHeader(ln[1:]); h != "" {
				section = h
			}
		case strings.HasPrefix(ln, "+"), strings.HasPrefix(ln, "-"):
			if h := tomlHeader(ln[1:]); h != "" {
				// The header line itself changed: it is its own label.
				section, shown = h, h
			} else if section != "" && section != shown {
				emit(dimStyle.Render(section))
				shown = section
			}
			if strings.HasPrefix(ln, "+") {
				emit(okStyle.Render(ln))
			} else {
				emit(errStyle.Render(ln))
			}
		}
	}
	if truncated {
		out = append(out, dimStyle.Render("..."))
	}
	return out
}

// tomlHeader returns line as a trimmed TOML table header ("[omp]",
// "[skills.digest]", "[[tools.servers]]") when it is one, ignoring a trailing
// comment, else "".
func tomlHeader(line string) string {
	t := strings.TrimSpace(line)
	if i := strings.Index(t, "#"); i > 0 {
		t = strings.TrimSpace(t[:i])
	}
	if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") && !strings.Contains(t, "=") {
		return t
	}
	return ""
}

// hunkContext is the text git prints after a hunk header's closing "@@" (the
// enclosing line it found above the hunk), or "".
func hunkContext(hunk string) string {
	rest := strings.TrimPrefix(hunk, "@@")
	if i := strings.Index(rest, "@@"); i >= 0 {
		return rest[i+2:]
	}
	return ""
}

// retryOutboxCmd moves every dead-letter notification back into the outbox so the
// next reconcile re-attempts delivery. The outbox lives under memory/, so the
// move holds the run lock like every other workspace write.
func retryOutboxCmd(cfg *config.File) tea.Cmd {
	return lockedCfg(cfg, func() tea.Msg {
		dead, err := channels.ListDead(cfg.WorkspaceDir)
		if err != nil {
			return actionMsg{status: "outbox: " + err.Error(), isErr: true}
		}
		if len(dead) == 0 {
			return actionMsg{status: "outbox: no dead letters"}
		}
		before, _ := gitpub.Git{}.HeadSHA(cfg.WorkspaceDir)
		n := 0
		for _, d := range dead {
			if err := channels.RetryDead(cfg.WorkspaceDir, d.RunID); err == nil {
				n++
			}
		}
		// Committed and pushed like `outbox retry`, so items Actions queued
		// reach the Actions tick that sends them.
		if _, err := runner.PublishRequeue(context.Background(), cfg, runner.Defaults(), before); err != nil {
			return actionMsg{status: fmt.Sprintf("outbox: requeued %d/%d dead; %v", n, len(dead), err), isErr: true}
		}
		return actionMsg{status: fmt.Sprintf("outbox: requeued %d/%d dead", n, len(dead))}
	})
}
