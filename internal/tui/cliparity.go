package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/aeonfun/aeon-next/internal/approvals"
	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/langfuse"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/outbound"
	"github.com/aeonfun/aeon-next/internal/pack"
	"github.com/aeonfun/aeon-next/internal/providerpause"
	"github.com/aeonfun/aeon-next/internal/runner"
	"github.com/aeonfun/aeon-next/internal/secrets"
	"github.com/aeonfun/aeon-next/internal/skill"
	"github.com/aeonfun/aeon-next/internal/update"
)

// This file brings the rest of the operator CLI into the TUI: outbound drafts,
// provider pauses, the circuit breaker, resume, pull, fetch, update, pack
// update, langfuse, secrets status, the history preview and the approvals poll.
// The read-only views run the CLI command itself (runCLI) so they print word for
// word what the terminal does; every workspace write runs in process under the
// run lock (lockedCfg), the same package calls the CLI makes. The shared tables
// carry one-line hooks into here: execParity, runParityConfirmed,
// paritySuggestions and parityPaletteItems.

// selfExe locates the aeon binary the CLI views run; a test seam.
var selfExe = os.Executable

// cliTimeout bounds one CLI view (update check and secrets status ask GitHub);
// updateTimeout bounds an applied update, which downloads and builds.
const (
	cliTimeout    = 2 * time.Minute
	updateTimeout = 20 * time.Minute
	fetchTimeout  = 10 * time.Minute
)

// runCLI runs this aeon binary with args in the workspace, stdin closed so
// nothing can prompt, and returns what it printed. err is the exit error.
func runCLI(cfg *config.File, timeout time.Duration, args ...string) (string, error) {
	self, err := selfExe()
	if err != nil {
		return "", fmt.Errorf("cannot locate the aeon binary: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	c := exec.CommandContext(ctx, self, args...)
	if cfg != nil {
		c.Dir = cfg.WorkspaceDir
	}
	var buf bytes.Buffer
	c.Stdout = &buf
	c.Stderr = &buf
	err = c.Run()
	return strings.TrimRight(buf.String(), "\n"), err
}

// loadCLI renders a CLI view for an overlay: the command, then its output, and
// the exit status when it was not 0 (secrets status exits 1 when a secret is
// missing, which is still the report to read).
func loadCLI(cfg *config.File, args []string) string {
	out, err := runCLI(cfg, cliTimeout, args...)
	var b strings.Builder
	b.WriteString(dimStyle.Render("$ aeon " + strings.Join(args, " ")))
	for _, ln := range strings.Split(out, "\n") {
		b.WriteString("\n" + inkStyle.Render(ln))
	}
	if err != nil {
		b.WriteString("\n" + errStyle.Render(err.Error()))
	}
	return b.String()
}

// openCLI opens a CLI view. The overlay arg is the argv, newline-joined (no
// argument holds a newline: they come from strings.Fields).
func (m model) openCLI(title string, args ...string) (tea.Model, tea.Cmd) {
	return m.openOverlay(overlayCLI, title, strings.Join(args, "\n"))
}

// subcommand is fields[1] lowered, or def when there is none.
func subcommand(fields []string, def string) string {
	if len(fields) >= 2 {
		return strings.ToLower(fields[1])
	}
	return def
}

// execParity runs the slash commands routed here from execSlash. Usage errors
// print into the transcript through opsPrinted, like the other command files.
func (m model) execParity(name string, fields []string) (tea.Model, tea.Cmd) {
	if m.cfg == nil {
		m.logErr("no config loaded")
		return m.opsPrinted()
	}
	arg := func(i int) string { return explicitRunArg(fields, i) }
	switch name {
	case "/outbound":
		switch sub := subcommand(fields, "list"); sub {
		case "list":
			if len(fields) != 1 && len(fields) != 2 {
				break
			}
			return m.openCLI("outbound - staged disclosure drafts", "outbound", "list")
		case "show":
			if arg(2) == "" || len(fields) != 3 {
				break
			}
			return m.openCLI("outbound - "+arg(2), "outbound", "show", arg(2))
		case "approve", "reject":
			if arg(2) == "" || len(fields) != 3 {
				break
			}
			return m.askOutbound(sub, arg(2))
		}
		m.logErr("usage: /outbound [list] | show <id> | approve <id> | reject <id>")
	case "/provider":
		switch subcommand(fields, "status") {
		case "status":
			if len(fields) > 2 {
				break
			}
			return m.openCLI("providers - paused", "provider", "status")
		case "unpause":
			if p := auth.CanonicalProvider(arg(2)); p != "" && len(fields) == 3 {
				m.inflight++
				m.refreshChatVP()
				return m, tea.Batch(providerUnpauseCmd(m.cfg, p), m.spinner.Tick)
			}
		}
		m.logErr("usage: /provider [status] | unpause <provider>")
	case "/circuit":
		switch subcommand(fields, "status") {
		case "status":
			if len(fields) > 2 {
				break
			}
			return m.openCLI("circuit - failure streaks", "circuit", "status")
		case "reset":
			if sk := arg(2); skill.ValidName(sk) && len(fields) == 3 {
				m.inflight++
				m.refreshChatVP()
				return m, tea.Batch(circuitResetCmd(m.cfg, sk), m.spinner.Tick)
			}
		}
		m.logErr("usage: /circuit [status] | reset <skill>")
	case "/resume":
		return m.askResume(fields[1:])
	case "/pull":
		if len(fields) != 1 {
			m.logErr("usage: /pull")
			break
		}
		m.inflight++
		m.refreshChatVP()
		return m, tea.Batch(pullNowCmd(m.cfg), m.spinner.Tick)
	case "/fetch":
		if len(fields) == 2 && fields[1] == "--unpublished" {
			return m.askConfirm("fetch-unpublished", "", "Recover and push unpublished Actions commits?")
		}
		if len(fields) != 2 || arg(1) == "" {
			m.logErr("usage: /fetch <run-id|--unpublished>")
			break
		}
		r, err := m.resolveRun(arg(1))
		if err != nil {
			m.logErr(err.Error())
			break
		}
		m.chatLog = append(m.chatLog, dimStyle.Render("fetching "+shortRunID(r.ID)+" from its Actions run..."))
		m.inflight++
		m.refreshChatVP()
		return m, tea.Batch(fetchRunCmd(m.cfg, r), m.spinner.Tick)
	case "/update":
		switch subcommand(fields, "check") {
		case "check":
			if len(fields) > 2 {
				break
			}
			return m.openCLI("update - check", "update", "check")
		case "apply":
			if len(fields) != 2 {
				break
			}
			m.refreshChatVP()
			return m.askConfirm("update-apply", "", updateApplyPrompt)
		case "continue", "abort", "rollback":
			if len(fields) != 2 {
				break
			}
			sub := fields[1]
			return m.askConfirm("update-"+sub, "", "Run aeon update "+sub+"? Review the current update state first.")
		}
		m.logErr("usage: /update [check] | apply | continue | abort | rollback")
	case "/langfuse":
		switch subcommand(fields, "status") {
		case "status":
			if len(fields) > 2 {
				break
			}
			m.chatLog = append(m.chatLog, inkStyle.Render("  langfuse export "+langfuse.Status(m.cfg)))
			if _, ok := langfuse.FromConfig(m.cfg); ok {
				m.chatLog = append(m.chatLog, inkStyle.Render("  content: "+m.cfg.TelemetryContentFor("")))
			}
			return m.opsPrinted()
		case "check":
			if len(fields) != 2 {
				break
			}
			return m.openCLI("langfuse - check", "langfuse", "check")
		case "sync":
			if len(fields) != 2 {
				break
			}
			return m.askConfirm("langfuse-sync", "", "Send recent unsent runs to Langfuse?")
		case "send":
			if arg(2) == "" || (len(fields) > 3 && (fields[3] != "--force" || len(fields) > 4)) {
				break
			}
			r, err := m.resolveRun(arg(2))
			if err != nil {
				m.logErr(err.Error())
				return m.opsPrinted()
			}
			m.inflight++
			m.refreshChatVP()
			return m, tea.Batch(langfuseSendCmd(m.cfg, r.ID, len(fields) > 3), m.spinner.Tick)
		}
		m.logErr("usage: /langfuse [status] | check | send <run-id> [--force] | sync")
	case "/daemon":
		switch subcommand(fields, "status") {
		case "status":
			if len(fields) > 2 {
				break
			}
			return m.openOverlay(overlayDaemon, "daemon - scheduler", "")
		case "install", "uninstall":
			if len(fields) != 2 {
				break
			}
			sub := fields[1]
			return m.askConfirm("daemon-"+sub, "", "Run aeon daemon "+sub+" for this workspace?")
		}
		m.logErr("usage: /daemon [status|install|uninstall]")
	case "/secrets":
		if sub := subcommand(fields, "status"); sub != "status" || len(fields) > 2 {
			m.logErr("usage: /secrets [status] (set, init, push and the rest stay in the terminal: aeon secrets " + sub + ")")
			break
		}
		return m.openCLI("secrets - status", "secrets", "status")
	case "/history":
		args, err := historyArgs(fields[1:])
		if err != nil {
			m.logErr(err.Error())
			break
		}
		return m.openCLI("history - what a local_history_read skill receives", append([]string{"history"}, args...)...)
	}
	return m.opsPrinted()
}

// historyArgs checks the /history flags (the CLI's, less --json) and returns
// them for the CLI run.
func historyArgs(args []string) ([]string, error) {
	const usage = "usage: /history [--days N] [--project SUBSTR] [--headless]"
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--headless":
		case "--days", "--project":
			if i+1 >= len(args) {
				return nil, errors.New(args[i] + " needs a value; " + usage)
			}
			i++
		default:
			return nil, errors.New("unknown argument " + args[i] + "; " + usage)
		}
	}
	return args, nil
}

// updateApplyPrompt is the confirm before /update apply.
const updateApplyPrompt = "Apply the engine update? It runs aeon update --yes: the engine, its files, aeon.toml and the packs move to the channel's newest version, as a pull request when origin is on GitHub, else as a commit here. /update check shows what changes first."

// askResume parses `/resume <run-id> [--force] [--no-git] [--no-score]
// [--no-notify] [--timeout D]` and asks before restarting the run from its
// checkpoint. The yes also confirms restoring a var, parent or handoff the run
// recorded (the CLI's --confirm), so the resume is not refused for it.
func (m model) askResume(args []string) (tea.Model, tea.Cmd) {
	const usage = "usage: /resume <run-id> [--force] [--no-git] [--no-score] [--no-notify] [--timeout D]"
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		m.logErr(usage)
		return m.opsPrinted()
	}
	r, err := m.resolveRun(args[0])
	if err != nil {
		m.logErr(err.Error())
		return m.opsPrinted()
	}
	// Refuse a run that cannot resume before the confirm, as the CLI does; the
	// runner would refuse it anyway, but only after the console had opened.
	if err := runner.Resumable(r); err != nil {
		m.logErr("resume: " + err.Error())
		return m.opsPrinted()
	}
	// --force is resume's own flag; take it out before the run flags parse.
	force := false
	var rest []string
	for _, a := range args[1:] {
		if a == "--force" {
			force = true
			continue
		}
		rest = append(rest, a)
	}
	req, dashed, err := parseRunArgs(r.Skill, strings.Join(rest, " "))
	if err == nil && (req.varSet || dashed) {
		err = errors.New("resume takes no var: the run keeps the input it started with")
	}
	if err != nil {
		m.logErr("resume: " + err.Error() + "; " + usage)
		return m.opsPrinted()
	}
	req.resume, req.force = r.ID, force
	m.pendingRun = req
	m.refreshChatVP()
	return m.askConfirm("run", r.Skill, fmt.Sprintf("Resume %s run %s from its checkpoint? It runs again from the last finished stage; a var, parent or handoff the run recorded is restored as it was.", r.Skill, shortRunID(r.ID)))
}

// askOutbound opens the confirm for an outbound decision. An approval names
// the exact version it approves (the card's hash) and shows the card, since an
// approval of that version is what the schedule owner then sends.
func (m model) askOutbound(decision, ref string) (tea.Model, tea.Cmd) {
	ws := m.cfg.WorkspaceDir
	fail := func(msg string) (tea.Model, tea.Cmd) {
		m.logErr(msg)
		return m.opsPrinted()
	}
	if !m.cfg.OutboundApprove() {
		return fail(fmt.Sprintf("outbound is %q; set [security] outbound = \"approve\" to send drafts after approval", m.cfg.Outbound()))
	}
	rec, err := outbound.Resolve(ws, ref)
	if err != nil {
		return fail("outbound: " + err.Error())
	}
	if rec == nil {
		return fail(ref + " has no card yet: " + outbound.NoCardReason(m.cfg, ref))
	}
	m.refreshChatVP()
	if decision == "reject" {
		return m.askConfirm("outbound-reject", rec.ID, "Decline outbound draft "+rec.ID+"? Nothing is sent; the decision is committed and pushed.")
	}
	dr, err := outbound.ReadDraft(ws, rec.ID)
	if err != nil {
		return fail(rec.ID + ": draft gone")
	}
	version := rec.Hash[:8]
	card := strings.Split(strings.TrimSpace(outbound.CardText(rec, dr)), "\n")
	if len(card) > 14 {
		card = append(card[:14], "...")
	}
	prompt := fmt.Sprintf("Approve outbound draft %s, version %s?\n\n%s\n\nThe %s executor (the schedule owner) sends this version on its next dispatch.",
		rec.ID, version, strings.Join(card, "\n"), m.cfg.Scheduler.Owner)
	if dr.Hash != rec.Hash {
		prompt += fmt.Sprintf("\nThe draft on disk is now version %s, which has no card yet: this approves %s.", dr.Hash[:8], version)
	}
	return m.askConfirm("outbound-approve", rec.ID+" "+version, prompt)
}

// runParityConfirmed fires the confirmed actions of this file.
func (m model) runParityConfirmed(kind, arg string) (tea.Model, tea.Cmd) {
	m.inflight++
	m.status = ""
	switch kind {
	case "outbound-approve":
		id, version, _ := strings.Cut(arg, " ")
		return m, tea.Batch(outboundDecideCmd(m.cfg, id, "approve", version), m.spinner.Tick)
	case "outbound-reject":
		return m, tea.Batch(outboundDecideCmd(m.cfg, arg, "reject", ""), m.spinner.Tick)
	case "update-apply":
		m.chatLog = append(m.chatLog, dimStyle.Render("updating (aeon update --yes)..."))
		m.refreshChatVP()
		return m, tea.Batch(updateApplyCmd(m.cfg), m.spinner.Tick)
	case "pack-update":
		return m, tea.Batch(packUpdateCmd(m.cfg, strings.Fields(arg)), m.spinner.Tick)
	case "scheduler-tick":
		return m, tea.Batch(cliActionCmd(m.cfg, 8*time.Hour, "run-due"), m.spinner.Tick)
	case "fetch-unpublished":
		return m, tea.Batch(cliActionCmd(m.cfg, fetchTimeout, "fetch", "--unpublished"), m.spinner.Tick)
	case "update-continue", "update-abort", "update-rollback":
		return m, tea.Batch(cliActionCmd(m.cfg, updateTimeout, "update", strings.TrimPrefix(kind, "update-")), m.spinner.Tick)
	case "langfuse-sync":
		return m, tea.Batch(cliActionCmd(m.cfg, cliTimeout, "langfuse", "sync"), m.spinner.Tick)
	case "daemon-install", "daemon-uninstall":
		return m, tea.Batch(cliActionCmd(m.cfg, cliTimeout, "daemon", strings.TrimPrefix(kind, "daemon-")), m.spinner.Tick)
	}
	m.inflight--
	return m, nil
}

// outboundSigner is the dispatcher's key from the environment (daemon.env), or
// from pass when [secrets.pass] maps it, as `outbound approve --key-from pass`
// reads it.
func outboundSigner(cfg *config.File) (*outbound.Signer, error) {
	s, err := outbound.NewSigner(os.Getenv)
	if err == nil {
		return s, nil
	}
	it := secrets.Item{Name: outbound.KeyEnv, Secret: outbound.KeyEnv}
	if secrets.PassPath(cfg, it, "") == "" {
		return nil, err
	}
	key, _, _, perr := secrets.Lookup(context.Background(), cfg, cfg.WorkspaceDir, it, []string{secrets.FromPass}, "")
	if perr != nil {
		return nil, perr
	}
	return outbound.NewSigner(func(k string) string {
		if k == outbound.KeyEnv {
			return key
		}
		return ""
	})
}

// outboundDecideCmd records an approval of version (or a decline) the way
// `aeon outbound approve|reject` does: pull first so the decision is made
// on what origin has, sign it, commit the records and send them on. It never
// sends the draft: only the schedule owner's dispatcher does.
func outboundDecideCmd(cfg *config.File, id, decision, version string) tea.Cmd {
	return lockedCfg(cfg, func() tea.Msg {
		deps := runner.Defaults()
		note := ""
		if gitpub.OriginURL(cfg.WorkspaceDir) != "" {
			if err := runner.PullWorkspace(context.Background(), cfg, deps); err != nil {
				note = "; pull failed, decided on the local state: " + err.Error()
			}
		}
		s, err := outboundSigner(cfg)
		if err != nil {
			return actionMsg{status: "not recorded: " + err.Error(), isErr: true}
		}
		by := strings.TrimSpace(os.Getenv("AEON_OPERATOR"))
		rec, err := outbound.DecideID(cfg, s, id, decision, by, version, false, time.Now())
		if rec != nil {
			if cerr := outbound.Commit(cfg, gitpub.Git{}, "tui: outbound "+decision+" "+rec.ID); cerr != nil {
				note += "; commit: " + cerr.Error()
			} else if _, perr := runner.PushPending(context.Background(), cfg, deps); perr != nil {
				note += "; not on origin yet, it goes with the next sync: " + perr.Error()
			}
		}
		var verr *outbound.VersionError
		if errors.As(err, &verr) {
			return actionMsg{status: "not approved: " + verr.Msg + " (/outbound show " + id + " has the current card)" + note, isErr: true}
		}
		if err != nil {
			return actionMsg{status: "outbound: " + err.Error() + note, isErr: true}
		}
		if decision == "reject" {
			return actionMsg{status: "declined " + rec.ID + "; nothing sent" + note}
		}
		return actionMsg{status: fmt.Sprintf("approved %s version %s; the %s executor sends it on its next dispatch%s", rec.ID, rec.Hash[:8], cfg.Scheduler.Owner, note)}
	})
}

// providerUnpauseCmd lifts a provider pause and its alerts, the TUI form of
// `provider unpause`, and commits the two files.
func providerUnpauseCmd(cfg *config.File, p string) tea.Cmd {
	return lockedCfg(cfg, func() tea.Msg {
		ws, now := cfg.WorkspaceDir, time.Now().UTC()
		_, paused := providerpause.Check(ws, p, now)
		if err := providerpause.Clear(ws, p, now); err != nil {
			return actionMsg{status: "provider: " + err.Error(), isErr: true}
		}
		if err := providerpause.ClearAlerts(ws, p); err != nil {
			return actionMsg{status: "provider: " + err.Error(), isErr: true}
		}
		if !paused {
			return actionMsg{status: p + " was not paused"}
		}
		committed, err := (gitpub.Git{}).CommitPaths(ws, []string{providerpause.File, providerpause.AlertFile}, "tui: unpause "+p)
		status, isErr := commitNote(p+" unpaused; the next run tries it again", committed, err)
		return actionMsg{status: status, isErr: isErr}
	})
}

// circuitResetCmd ends a skill's failure streak, the TUI form of `circuit
// reset`, so its next due slot runs, and commits the reset.
func circuitResetCmd(cfg *config.File, name string) tea.Cmd {
	return lockedCfg(cfg, func() tea.Msg {
		store := ledger.New(cfg.WorkspaceDir)
		cron, err := store.LoadCron()
		if err != nil {
			return actionMsg{status: "circuit: " + err.Error(), isErr: true}
		}
		if cron[name].ConsecutiveFails == 0 {
			return actionMsg{status: name + " has no failure streak"}
		}
		paths, err := store.ResetCircuit(name, time.Now().UTC())
		if err != nil {
			return actionMsg{status: "circuit: " + err.Error(), isErr: true}
		}
		committed, cerr := (gitpub.Git{}).CommitPaths(cfg.WorkspaceDir, paths, "tui: circuit reset "+name)
		status, isErr := commitNote(name+" circuit reset; its next due slot runs", committed, cerr)
		return actionMsg{status: status, isErr: isErr}
	})
}

// pullNowCmd brings the workspace up to origin, the TUI form of `aeon
// pull`: it never pushes, and says when local commits still wait for a sync.
func pullNowCmd(cfg *config.File) tea.Cmd {
	return lockedCfg(cfg, func() tea.Msg {
		ws := cfg.WorkspaceDir
		if gitpub.OriginURL(ws) == "" {
			return actionMsg{status: "nothing to pull: this workspace has no git remote named origin"}
		}
		before, _ := (gitpub.Git{}).HeadSHA(ws)
		if err := runner.PullWorkspace(context.Background(), cfg, runner.Defaults()); err != nil {
			return actionMsg{status: "pull: " + err.Error(), isErr: true}
		}
		status := "already up to date"
		if after, _ := (gitpub.Git{}).HeadSHA(ws); after != before {
			status = "pulled"
		}
		if ahead, _, err := gitpub.AheadBehind(ws); err == nil && ahead > 0 {
			status += fmt.Sprintf("; %d local commit(s) not on origin yet, /sync sends them", ahead)
		}
		return actionMsg{status: status, reloadCfg: true}
	})
}

// fetchRunCmd downloads an Actions run's run dir (trace, transcript) into
// .aeon/<id>, the TUI form of `aeon fetch <id>`. It takes no run lock,
// like the CLI: .aeon/ is engine state no run's scope check reverts.
func fetchRunCmd(cfg *config.File, rec *ledger.Record) tea.Cmd {
	return func() tea.Msg {
		repo := gitpub.OriginRepo(cfg.WorkspaceDir)
		if repo == "" {
			return actionMsg{status: "fetch: no GitHub repository: this workspace has no origin remote on GitHub", isErr: true}
		}
		ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
		defer cancel()
		var buf bytes.Buffer
		_, err := runner.FetchRun(ctx, cfg.WorkspaceDir, gitpub.Git{}, repo, rec, &buf)
		lines := styleLines(buf.String(), inkStyle)
		if err != nil {
			return packResultMsg{lines: lines, action: actionMsg{status: "fetch: " + err.Error(), isErr: true}}
		}
		return packResultMsg{lines: lines, action: actionMsg{status: "fetched " + shortRunID(rec.ID) + "; /logs " + shortRunID(rec.ID) + " shows its transcript"}}
	}
}

// approvalsPollCmd reads the decisions made on approval cards (Telegram taps)
// and applies them, the TUI form of `approvals poll`.
func approvalsPollCmd(cfg *config.File) tea.Cmd {
	return lockedCfg(cfg, func() tea.Msg {
		n, err := approvals.Poll(context.Background(), cfg)
		if err != nil {
			return actionMsg{status: "approvals poll: " + err.Error(), isErr: true}
		}
		return actionMsg{status: fmt.Sprintf("approvals poll: applied %d decision(s)", n)}
	})
}

// langfuseSendCmd exports one run's trace to Langfuse, the TUI form of
// `langfuse send`. A run already sent is refused unless force, since Langfuse
// would show its steps twice. The sent marker lives in .aeon/<id>, so this
// takes no run lock.
func langfuseSendCmd(cfg *config.File, runID string, force bool) tea.Cmd {
	return func() tea.Msg {
		c, ok := langfuse.FromConfig(cfg)
		if !ok {
			return actionMsg{status: "langfuse export " + langfuse.Status(cfg), isErr: true}
		}
		rec, err := ledger.New(cfg.WorkspaceDir).Resolve(runID)
		if err != nil {
			return actionMsg{status: "langfuse: " + err.Error(), isErr: true}
		}
		if mk, ok := langfuse.ReadMarker(cfg.WorkspaceDir, rec.ID); ok && !mk.SentAt.IsZero() && !force {
			return actionMsg{status: fmt.Sprintf("%s was sent at %s; sending it again shows its steps twice in Langfuse (/langfuse send %s --force)", shortRunID(rec.ID), mk.SentAt.Format(time.RFC3339), shortRunID(rec.ID)), isErr: true}
		}
		ctx, cancel := context.WithTimeout(context.Background(), cliTimeout)
		defer cancel()
		if err := c.ExportRun(ctx, cfg.WorkspaceDir, langfuse.LoadRun(cfg, rec)); err != nil {
			return actionMsg{status: "langfuse: " + err.Error(), isErr: true}
		}
		return actionMsg{status: fmt.Sprintf("sent %s to Langfuse (trace %s)", shortRunID(rec.ID), langfuse.TraceID(rec.ID))}
	}
}

// updateApplyCmd runs `aeon update --yes` and puts what it printed in the
// transcript. It is the CLI command itself, not a copy: the update swaps the
// engine binary and lands a PR or commit, and the CLI takes the run lock for it,
// so the TUI must not hold the lock around it.
func updateApplyCmd(cfg *config.File) tea.Cmd {
	return func() tea.Msg {
		out, err := runCLI(cfg, updateTimeout, "update", "--yes")
		lines := styleLines(out, inkStyle)
		last := lastNonEmptyLine(out)
		if err != nil {
			if last == "" {
				last = err.Error()
			}
			return packResultMsg{lines: lines, action: actionMsg{status: "update: " + last, isErr: true}}
		}
		if last == "" {
			last = "done"
		}
		return packResultMsg{lines: lines, action: actionMsg{status: "update: " + last + " (restart aeon tui to run the new engine)"}}
	}
}

// cliActionCmd runs a confirmed CLI operation without holding a second workspace lock.
func cliActionCmd(cfg *config.File, timeout time.Duration, args ...string) tea.Cmd {
	return func() tea.Msg {
		out, err := runCLI(cfg, timeout, args...)
		lines := styleLines(out, inkStyle)
		status := strings.Join(args, " ") + ": " + lastNonEmptyLine(out)
		if err != nil {
			if strings.TrimSpace(out) == "" {
				status = strings.Join(args, " ") + ": " + err.Error()
			}
			return packResultMsg{lines: lines, action: actionMsg{status: status, isErr: true}}
		}
		return packResultMsg{lines: lines, action: actionMsg{status: status}}
	}
}

// packUpdateCmd brings installed packs up to their sources, the TUI form of
// `pack update`: a pack from the engine source follows the engine this
// workspace pins now. Like the CLI it leaves the changed files uncommitted, so
// the operator reviews the merge (and any conflict markers) first.
func packUpdateCmd(cfg *config.File, names []string) tea.Cmd {
	return lockedCfg(cfg, func() tea.Msg {
		ws := cfg.WorkspaceDir
		if len(names) == 0 {
			lock, err := pack.LoadLock(ws)
			if err != nil {
				return actionMsg{status: "pack update: " + err.Error(), isErr: true}
			}
			for _, p := range lock.Packs {
				names = append(names, p.Name)
			}
		}
		if len(names) == 0 {
			return actionMsg{status: "no packs installed"}
		}
		repo, ref := pack.EnginePin(ws)
		var lines []string
		changed, failed := 0, 0
		for _, n := range names {
			res, err := pack.Update(context.Background(), ws, n, pack.UpdateOptions{EngineRepo: repo, EngineRef: ref})
			switch {
			case err != nil:
				failed++
				lines = append(lines, errStyle.Render(fmt.Sprintf("  pack %s: %v", n, err)))
				continue
			case !res.Changed:
				lines = append(lines, dimStyle.Render("  pack "+n+": up to date"))
				continue
			}
			changed++
			lines = append(lines, okStyle.Render(fmt.Sprintf("  pack %s: updated %s -> %s", n, shortCommit(res.From), shortCommit(res.To))))
			for _, f := range res.Files {
				lines = append(lines, inkStyle.Render(fmt.Sprintf("    %-12s %s", f.Action, f.Path)))
			}
			for _, s := range res.NewSkills {
				lines = append(lines, inkStyle.Render("    new skill    skills/"+s+" (disabled)"))
			}
			for _, note := range res.Notes {
				lines = append(lines, dimStyle.Render("    note: "+note))
			}
			if len(res.Conflicts) > 0 {
				lines = append(lines, errStyle.Render("    conflicts: fix the <<<<<<< sections in "+strings.Join(res.Conflicts, ", ")+" before committing"))
			}
		}
		status := fmt.Sprintf("pack update: %d updated, %d failed", changed, failed)
		if changed > 0 {
			status += "; not committed: review the changes, then commit"
		}
		return packResultMsg{lines: lines, action: actionMsg{status: status, isErr: failed > 0, reloadCfg: changed > 0}}
	})
}

// shortCommit is a pack ref for display: a commit sha cut to 7, "local" for
// none, anything else as is.
func shortCommit(c string) string {
	switch {
	case update.IsSHA(c):
		return c[:7]
	case c == "":
		return "local"
	}
	return c
}

// styleLines splits text into transcript lines in st, indented two columns.
func styleLines(text string, st lipgloss.Style) []string {
	var out []string
	for _, ln := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		if strings.TrimSpace(ln) != "" {
			out = append(out, st.Render("  "+ln))
		}
	}
	return out
}

// paritySuggestions is the argument autocomplete for this file's commands:
// their subcommands, run handles after /resume, /fetch and /langfuse send, and
// skills with a failure streak after /circuit reset. ok is false when v is none
// of these, so chatSuggestions carries on.
func (m model) paritySuggestions(v string) ([]suggestion, bool) {
	for _, prefix := range []string{"/resume ", "/fetch ", "/langfuse send "} {
		if !strings.HasPrefix(v, prefix) {
			continue
		}
		arg := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(v, prefix)))
		var out []suggestion
		for _, r := range m.snap.runs {
			id := shortRunID(r.ID)
			if arg == "" || strings.HasPrefix(strings.ToLower(id), arg) {
				out = append(out, suggestion{insert: prefix + id, label: id + "  " + r.Skill, desc: "run"})
			}
		}
		return out, true
	}
	if strings.HasPrefix(v, "/circuit reset ") {
		arg := strings.TrimPrefix(v, "/circuit reset ")
		var out []suggestion
		for _, h := range m.snap.health {
			if h.ConsecutiveFails > 0 && strings.HasPrefix(h.Skill, arg) {
				out = append(out, suggestion{insert: "/circuit reset " + h.Skill, label: h.Skill, desc: fmt.Sprintf("%d failed in a row", h.ConsecutiveFails)})
			}
		}
		return out, true
	}
	subs := map[string][]string{
		"/outbound ": {"list", "show ", "approve ", "reject "},
		"/provider ": {"status", "unpause "},
		"/circuit ":  {"status", "reset "},
		"/update ":   {"check", "apply", "continue", "abort", "rollback"},
		"/langfuse ": {"status", "check", "send ", "sync"},
		"/secrets ":  {"status"},
		"/history ":  {"--days ", "--project ", "--headless"},
		"/daemon ":   {"status", "install", "uninstall"},
	}
	for prefix, opts := range subs {
		if !strings.HasPrefix(v, prefix) {
			continue
		}
		arg := strings.ToLower(strings.TrimPrefix(v, prefix))
		if strings.Contains(arg, " ") {
			return nil, true
		}
		var out []suggestion
		for _, o := range opts {
			if strings.HasPrefix(o, arg) {
				out = append(out, suggestion{insert: prefix + o, label: strings.TrimSpace(o), desc: "subcommand"})
			}
		}
		return out, true
	}
	return nil, false
}

// parityPaletteItems are this file's palette rows. Each runs its slash command,
// so the palette and chat share one path (and its confirms). fetch and resume
// are offered for the selected run when it can take them.
func (m *model) parityPaletteItems() []paletteItem {
	items := []paletteItem{
		{label: "pull (bring the workspace up to origin)", kind: "slash", arg: "/pull"},
		{label: "outbound drafts", kind: "slash", arg: "/outbound"},
		{label: "providers paused", kind: "slash", arg: "/provider"},
		{label: "circuit breaker (failure streaks)", kind: "slash", arg: "/circuit"},
		{label: "approvals poll (apply card decisions)", kind: "slash", arg: "/approvals poll"},
		{label: "update check", kind: "slash", arg: "/update check"},
		{label: "update apply", kind: "slash", arg: "/update apply"},
		{label: "recover unpublished Actions commits", kind: "slash", arg: "/fetch --unpublished"},
		{label: "Langfuse check", kind: "slash", arg: "/langfuse check"},
		{label: "Langfuse sync", kind: "slash", arg: "/langfuse sync"},
		{label: "pack update (all installed packs)", kind: "slash", arg: "/pack update"},
		{label: "langfuse status", kind: "slash", arg: "/langfuse"},
		{label: "secrets status", kind: "slash", arg: "/secrets"},
		{label: "history preview", kind: "slash", arg: "/history"},
	}
	if r := m.selectedRun(); r != nil && m.focus == focusRuns {
		if r.ActionsRunID != 0 {
			items = append(items, paletteItem{label: "fetch " + r.Skill + " (" + shortRunID(r.ID) + ") from Actions", kind: "slash", arg: "/fetch " + shortRunID(r.ID)})
		}
		if failed := r.Status == ledger.StatusPartial || (r.SkillSuccess != nil && !*r.SkillSuccess); failed {
			items = append(items, paletteItem{label: "resume " + r.Skill + " (" + shortRunID(r.ID) + ")", kind: "slash", arg: "/resume " + shortRunID(r.ID)})
		}
	}
	return items
}
