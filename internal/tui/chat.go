package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/aeonfun/aeon-next/internal/chat"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/runner"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// loginDoneMsg reports the result of an interactive `auth login`/`logout` that
// ran with the terminal handed over via tea.ExecProcess.
type loginDoneMsg struct {
	action string
	err    error
}

// slashCmd is one autocomplete-able command available in the chat input. A plain
// message (no leading slash) goes to omp as a settings request; a slash command
// is a local dashboard action and never reaches the model.
type slashCmd struct{ name, args, desc string }

var slashCmds = []slashCmd{
	{"/help", "", "list all commands (alias /?)"},
	{"/login", "[provider]", "log a subscription into the aeon profile"},
	{"/logout", "[provider]", "remove a subscription from the profile"},
	{"/token", "[provider] [owner/name]", "push a subscription's durable token to CI as a secret"},
	{"/auth", "", "logged-in providers, usage, and loginable providers"},
	{"/omp", "[status|setup]", "pinned omp status, or fetch the pinned build (setup asks first)"},
	{"/version", "", "aeon build and pinned omp version"},
	{"/setup", "", "re-run the first-run setup wizard"},
	{"/run", "<skill> [--model provider/model] [--no-git] [--no-score] [--no-notify] [--timeout D] [--] [var]", "run a skill now (optional flags, topic/query); /<skill> works too"},
	{"/run-due", "", "run the complete scheduler tick: maintenance, due skills, heartbeat, outbound and sync (asks first)"},
	{"/run-due-skills", "", "queue due skills only, without tick maintenance (asks first)"},
	{"/skill", "[name]", "skill detail (manifest + config)"},
	{"/permissions", "[name]", "a skill's effective permissions"},
	{"/detail", "[id]", "full detail of a run (newest if no id)"},
	{"/trace", "[id] [--brief|--report]", "delegation tree of a run (newest if no id)"},
	{"/logs", "[id]", "a run's record, canonical result, and omp log tail (newest if no id)"},
	{"/react", "<up|down> [id]", "react on a run (newest if no id)"},
	{"/choose", "<a|b|neither> [id]", "pick a choose-best variant (the only run awaiting a pick if no id; asks first)"},
	{"/approve", "[id]", "approve a pending run (the only one if no id; asks first; merges its PR if it has one)"},
	{"/reject", "[id]", "reject a pending run (the only one if no id; asks first; closes its PR if it has one)"},
	{"/approvals", "[poll]", "runs awaiting approval; poll applies decisions made on approval cards"},
	{"/rank", "[N]", "RISE-ranked candidate work"},
	{"/profile", "[N]", "operator reaction/approval signals"},
	{"/recall", "<query>", "search workspace memory and skills"},
	{"/output", "<skill>", "open a skill's latest output (selected skill if none given)"},
	{"/console", "[id|skill]", "watch a run live (newest if none; a skill name watches its latest run)"},
	{"/doctor", "", "config and environment diagnostics"},
	{"/selfcheck", "", "readiness criteria pass/fail"},
	{"/resources", "", "capability, pack, and model registry"},
	{"/model", "", "the provider and model each tier runs on, and how to switch"},
	{"/grants", "", "capability grants and catalog"},
	{"/compute", "[status|stop|resume|log]", "computer-use status; stop is an instant kill switch, resume asks first"},
	{"/computer-use", "", "alias of /compute"},
	{"/outbox", "", "notification queue and dead letters"},
	{"/intentions", "[all|add <note>|tend <id>|done <id>|drop <id>]", "open heartbeat intentions (drop asks first)"},
	{"/intend", "<note>", "add an open heartbeat intention"},
	{"/wake", "[now | set <duration|HH:MM> [reason]]", "next heartbeat wake, clear it (now) or set it"},
	{"/tick", "", "run one heartbeat loop step (asks first)"},
	{"/source", "[set <owner/repo> [--ref <ref>]|clear]", "Actions source repo (set and clear ask first)"},
	{"/packs", "", "installed packs and the pack catalog"},
	{"/pack", "<install|verify|remove|update> <name> [--dry-run for update]", "install (name|path|url, --ref, --allow-wide-scope), verify, remove, or update packs (update: all when no name; asks first); bare /pack lists packs"},
	{"/enable", "<skill>", "enable a skill in aeon.toml (selected if none; asks first)"},
	{"/disable", "<skill>", "disable a skill in aeon.toml (selected if none; asks first)"},
	{"/toolchain", "", "enabled skills' external tools on PATH"},
	{"/daemon", "[status|install|uninstall]", "launchd scheduler status and controls (writes ask first)"},
	{"/reconcile", "", "fix stuck/partial, retry outbox (asks first)"},
	{"/retry-outbox", "[run-id]", "requeue dead-letter notifications (all, or one run's)"},
	{"/watchdog", "", "reclaim a wedged run and clear the lock (asks first)"},
	{"/sync", "", "pull from origin, then push the workspace (asks first)"},
	{"/pull", "", "bring the workspace up to origin (never pushes)"},
	{"/resume", "<id> [--force] [--no-git] [--no-score] [--no-notify] [--timeout D]", "resume a failed run from its checkpoint (asks first)"},
	{"/fetch", "<id|--unpublished>", "download an Actions run, or recover unpublished Actions commits"},
	{"/outbound", "[list|show <id>|approve <id>|reject <id>]", "staged disclosure drafts; approve shows the version and card and asks first"},
	{"/provider", "[status|unpause <provider>]", "paused providers, or lift a pause"},
	{"/circuit", "[status|reset <skill>]", "skills with a failure streak, or end one"},
	{"/update", "[check|apply|continue|abort|rollback]", "check, apply, or recover an engine update (writes ask first)"},
	{"/langfuse", "[status|check|send <id> [--force]|sync]", "Langfuse export status, check, send, or sync"},
	{"/secrets", "[status]", "secrets each enabled skill needs, here, on the repo and in the workflow"},
	{"/history", "[--days N] [--project S] [--headless]", "preview what a local_history_read skill receives"},
	{"/status", "[id]", "instance status summary, or a run's full record"},
	{"/due", "", "skills due now (slot, lateness, reason, policy)"},
	{"/health", "", "skill health ranking"},
	{"/usage", "[skill|provider|model|day] [--since 7d]", "tokens, cost and subscription used (last 7 days unless --since)"},
	{"/skills", "", "skill roster (schedule, scope, model, tools)"},
	{"/clear", "", "clear the transcript"},
	{"/quit", "", "exit aeon (alias /q)"},
}

// suggestion is one row in the autocomplete popup.
type suggestion struct{ insert, label, desc string }

// chatSuggestions returns the autocomplete rows for the current input: matching
// command names while typing "/word", or matching skill names after "/run " and
// "/output ". Empty when the input is not a slash command mid-type.
func (m model) chatSuggestions() []suggestion {
	v := m.chatInput.Value()
	if !strings.HasPrefix(v, "/") {
		return nil
	}
	if !strings.Contains(v, " ") {
		var out []suggestion
		for _, c := range slashCmds {
			if strings.HasPrefix(c.name, strings.ToLower(v)) {
				label := c.name
				if c.args != "" {
					label += " " + c.args
				}
				out = append(out, suggestion{insert: c.name + argSpace(c.args), label: label, desc: c.desc})
			}
		}
		// A skill is also invokable by name alone ("/heartbeat" runs it), so offer
		// matching skill names as runnable rows after the built-in commands.
		arg := strings.TrimPrefix(v, "/")
		for _, s := range m.snap.skills {
			if strings.HasPrefix(strings.ToLower(s.Name), strings.ToLower(arg)) {
				out = append(out, suggestion{insert: "/" + s.Name, label: "/" + s.Name, desc: "run skill"})
			}
		}
		return out
	}
	if sugs, ok := m.feedbackSuggestions(v); ok {
		return sugs
	}
	// /react takes a fixed up|down argument rather than a skill name, so it gets
	// its own two-row suggestion set.
	if strings.HasPrefix(v, "/react ") {
		arg := strings.TrimPrefix(v, "/react ")
		var out []suggestion
		for _, opt := range []string{"up", "down"} {
			if strings.HasPrefix(opt, arg) {
				out = append(out, suggestion{insert: "/react " + opt, label: opt, desc: "reaction"})
			}
		}
		return out
	}
	if out, ok := ompArgSuggestions(v); ok {
		return out
	}
	// /login and /logout take a provider id; suggest from the cached catalog so the
	// operator sees what is loggable without opening the picker. The rows are
	// "id  name"; the id (first field) is what gets inserted.
	for _, prefix := range []string{"/login ", "/logout ", "/token "} {
		if strings.HasPrefix(v, prefix) {
			arg := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(v, prefix)))
			var out []suggestion
			for _, p := range m.authProviders {
				id := p
				if f := strings.Fields(p); len(f) > 0 {
					id = f[0]
				}
				if arg == "" || strings.HasPrefix(strings.ToLower(id), arg) {
					out = append(out, suggestion{insert: prefix + id, label: p, desc: "provider"})
				}
			}
			return out
		}
	}
	if out, ok := m.packSuggestions(v); ok {
		return out
	}
	for _, prefix := range []string{"/run ", "/output ", "/skill ", "/permissions "} {
		if strings.HasPrefix(v, prefix) {
			arg := strings.TrimPrefix(v, prefix)
			var out []suggestion
			for _, s := range m.snap.skills {
				if strings.HasPrefix(s.Name, arg) {
					out = append(out, suggestion{insert: prefix + s.Name, label: s.Name, desc: "skill"})
				}
			}
			return out
		}
	}
	// /trace, /detail, /logs, /status, and /console take a run id; suggest the short
	// handles so the operator can tab one in rather than reading it off the runs
	// list by hand.
	for _, prefix := range []string{"/trace ", "/detail ", "/logs ", "/status ", "/console "} {
		if strings.HasPrefix(v, prefix) {
			arg := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(v, prefix)))
			var out []suggestion
			for _, r := range m.snap.runs {
				id := shortRunID(r.ID)
				if arg == "" || strings.HasPrefix(strings.ToLower(id), arg) {
					out = append(out, suggestion{insert: prefix + id, label: id + "  " + r.Skill, desc: "run"})
				}
			}
			return out
		}
	}
	if out, ok := m.opsSuggestions(v); ok {
		return out
	}
	if out, ok := m.paritySuggestions(v); ok {
		return out
	}
	return nil
}

// activeSuggestions is the popup as the UI should treat it: empty once esc has
// dismissed it (chatAcDismiss), so the menu stays hidden until the next edit
// reopens it. Every popup consumer (rendering, row count, and the enter/tab keys)
// goes through here so a dismissed menu is consistently gone.
//
// A line recalled from input history (ctrl+p/ctrl+n) also keeps the popup shut:
// nearly every history entry is a slash command, and an open popup would take
// over ctrl+p/ctrl+n so recall could never step past the newest entry. The
// first edit ends the recall and the popup comes back.
func (m model) activeSuggestions() []suggestion {
	if m.chatAcDismiss || m.recallingHistory() {
		return nil
	}
	return m.chatSuggestions()
}

func argSpace(args string) string {
	if strings.TrimSpace(args) != "" {
		return " "
	}
	return ""
}

// chatPopupRows is how many autocomplete rows are drawn (capped), so viewChat and
// refreshChatVP shrink the transcript by the same amount and stay in sync.
func (m model) chatPopupRows() int {
	n := len(m.activeSuggestions())
	if n > 6 {
		n = 6
	}
	return n
}

// rawAfter returns the raw remainder of line after its first n whitespace-
// delimited tokens, with only the leading gap trimmed so the operator var keeps
// its internal spacing verbatim (e.g. rawAfter("/run digest a  b", 2) == "a  b").
// It returns "" when there are n or fewer tokens.
func rawAfter(line string, n int) string {
	rest := strings.TrimLeft(line, " \t")
	for i := 0; i < n; i++ {
		j := strings.IndexAny(rest, " \t")
		if j < 0 {
			return ""
		}
		rest = strings.TrimLeft(rest[j:], " \t")
	}
	return rest
}

// execSlash runs a local slash command, echoing it to the transcript. Commands
// that dispatch async work (run/reconcile/sync) return their tea.Cmd and show the
// footer spinner; the rest print into the transcript synchronously.
func (m model) execSlash(line string) (tea.Model, tea.Cmd) {
	fields := strings.Fields(line)
	name := strings.ToLower(fields[0])
	m.recordChatHistory(line)
	m.chatLog = append(m.chatLog, inkStyle.Render("» "+line))
	m.chatInput.SetValue("")
	m.chatAcCursor = 0
	m.chatAcMoved = false
	m.chatScrolled = false // a command's echo/output follows the tail again
	// Save the echoed command line now: many commands hand off (a run, an
	// overlay, a confirm) without reaching the persist at the bottom, and a
	// successful /run must still be in the transcript on the next launch.
	m.persistChat()
	// Run and observability commands live in runs_extra.go.
	if mm, cmd, ok := m.execRunsSlash(name, fields, line); ok {
		return mm, cmd
	}
	switch name {
	case "/help", "/?":
		for _, c := range slashCmds {
			label := c.name
			if c.args != "" {
				label += " " + c.args
			}
			m.chatLog = append(m.chatLog, helpRows(label, c.desc)...)
		}
	case "/login", "/logout":
		action := strings.TrimPrefix(name, "/")
		// A named provider skips the picker and hands off directly; otherwise open
		// the in-TUI provider menu.
		if len(fields) >= 2 {
			cmd, err := m.authProcess(action, fields[1])
			if err != nil {
				m.logErr(err.Error())
				break
			}
			m.chatLog = append(m.chatLog, dimStyle.Render("handing over the terminal for "+action+"..."))
			m.refreshChatVP()
			return m, cmd
		}
		m.refreshChatVP()
		return m.openLoginPick(action)
	case "/token":
		// Push a subscription's durable token to CI as a secret. A named provider
		// goes straight to its flow (anthropic mints via a browser handoff; others
		// open the masked paste prompt), optionally at an explicit owner/name repo;
		// no provider opens the picker.
		return m.execToken(fields)
	case "/omp":
		return m.execOMP(fields)
	case "/version":
		m.chatLog = append(m.chatLog, versionLine())
	case "/auth":
		return m.openOverlay(overlayAuth, "auth - subscriptions and usage", "")
	case "/setup":
		// Re-run onboarding on demand, e.g. for a workspace that was scaffolded
		// non-interactively (`init --no-interactive`) and never wizard-configured.
		m.startWizard()
		return m, tea.Batch(textinput.Blink, wizProvidersCmd(m.cfg))
	case "/skill":
		name := m.argOrSelectedSkill(fields)
		if name == "" {
			m.logErr("usage: /skill <name> (or select one)")
			break
		}
		return m.openOverlay(overlaySkillDetail, "skill - "+name, name)
	case "/permissions":
		name := m.argOrSelectedSkill(fields)
		if name == "" {
			m.logErr("usage: /permissions <name> (or select one)")
			break
		}
		return m.openOverlay(overlayEnvelope, "permissions - "+name, name)
	case "/detail":
		r, err := m.chatRun(fields, 1, nil, "")
		if err != nil {
			m.logErr(err.Error())
			break
		}
		return m.openOverlay(overlayRunDetail, "run detail - "+r.Skill, r.ID)
	case "/react":
		rank := ""
		if len(fields) >= 2 {
			switch strings.ToLower(fields[1]) {
			case "up", "+":
				rank = "up"
			case "down", "-":
				rank = "down"
			}
		}
		if rank == "" {
			m.logErr("usage: /react <up|down> [id]")
			break
		}
		// An explicit id (third field) targets any run; otherwise the newest.
		r, err := m.chatRun(fields, 2, nil, "")
		if err != nil {
			m.logErr(err.Error())
			break
		}
		m.inflight++
		m.refreshChatVP()
		return m, tea.Batch(reactCmd(m.cfg, r.ID, rank), m.spinner.Tick)
	case "/choose", "/approve", "/reject", "/approvals", "/rank", "/profile", "/recall":
		return m.execFeedbackSlash(line, name, fields)
	case "/doctor":
		return m.openOverlay(overlayDoctor, "doctor - diagnostics", "")
	case "/selfcheck":
		return m.openOverlay(overlaySelfcheck, "selfcheck - readiness", "")
	case "/resources":
		return m.openOverlay(overlayResources, "resources - registry", "")
	case "/model":
		if len(fields) != 1 {
			m.logErr("usage: /model (switch with [omp] provider and [models] in aeon.toml, or /run <skill> --model provider/model)")
			break
		}
		for _, ln := range modelSummary(m.cfg) {
			m.chatLog = append(m.chatLog, dimStyle.Render(ln))
		}
		m.refreshChatVP()
	case "/grants":
		return m.openOverlay(overlayGrants, "grants - capabilities", "")
	case "/compute", "/computer-use", "/intentions", "/intend", "/wake", "/tick", "/source", "/retry-outbox":
		return m.execOps(name, fields, line) // ops_extra.go
	case "/outbox":
		return m.openOverlay(overlayOutbox, "outbox - notifications", "")
	case "/daemon":
		return m.execParity(name, fields)
	case "/packs", "/pack", "/enable", "/disable", "/toolchain":
		return m.execPackSlash(line, fields)
	case "/outbound", "/provider", "/circuit", "/resume", "/pull", "/fetch", "/update", "/langfuse", "/secrets", "/history":
		return m.execParity(name, fields) // cliparity.go
	case "/watchdog":
		m.refreshChatVP()
		return m.askConfirm("watchdog", "", watchdogPrompt)
	case "/output":
		target := ""
		if len(fields) >= 2 {
			target = fields[1]
		} else if s := m.selectedSkill(); s != nil {
			target = s.Name
		}
		if target == "" {
			m.logErr("usage: /output <skill>")
			break
		}
		// An unknown name is refused as /run and /enable refuse it, unless a
		// removed skill left an output file behind that is still worth reading.
		if !m.hasSkill(target) {
			if _, err := os.Stat(m.skillOutputPath(target)); err != nil || !skill.ValidName(target) {
				m.logErr("no such skill: " + target)
				break
			}
		}
		m.refreshChatVP()
		return m.openNamedOutput(target), nil
	case "/console":
		// A skill name watches that skill's latest run (or its next one); a run id,
		// or none for the newest run, watches that run.
		if len(fields) >= 2 && m.hasSkill(fields[1]) {
			m.refreshChatVP()
			return m.openConsole(fields[1])
		}
		r, err := m.chatRun(fields, 1, nil, "")
		if err != nil {
			m.logErr(err.Error())
			break
		}
		m.refreshChatVP()
		return m.openConsoleRun(r)
	case "/sync":
		m.refreshChatVP()
		return m.askConfirm("sync", "", syncPrompt)
	case "/clear":
		m.chatLog = nil
		// Wipe the saved transcript too so a cleared session does not resurface next launch.
		if m.cfg != nil {
			clearPersistedChat(m.cfg.WorkspaceDir)
		}
		// The next turn starts a fresh omp session: the cleared transcript is gone,
		// so the model should not keep answering from context the operator can no
		// longer see.
		if m.chatSession != nil {
			m.chatSession.Reset()
		}
		m.refreshChatVP()
		return m, nil
	case "/quit", "/q":
		return m.quitOrInterrupt()
	default:
		// A bare "/skillname" (no matching command) runs that skill directly, the
		// same as "/run skillname", so a skill is invokable by name alone. The raw
		// (non-lowered) token is used so a skill with capitals still matches, and
		// any trailing flags and var parse the same as "/run <skill> ...".
		if skillName := strings.TrimPrefix(fields[0], "/"); m.hasSkill(skillName) {
			return m.slashRunSkill(skillName, rawAfter(line, 1))
		}
		m.logErr("unknown command " + name + " - type /help")
	}
	m.refreshChatVP()
	m.persistChat()
	return m, nil
}

// argOrSelectedSkill returns the explicit skill argument (fields[1]) when given,
// otherwise the name of the skill under the roster cursor, else "".
func (m model) argOrSelectedSkill(fields []string) string {
	if len(fields) >= 2 && strings.TrimSpace(fields[1]) != "" {
		return fields[1]
	}
	if s := m.selectedSkill(); s != nil {
		return s.Name
	}
	return ""
}

// chatRun resolves the run a chat command acts on. An explicit reference
// (fields[i]) wins. Without one the runs-list cursor is not used, since it is
// drawn only while that list has focus: the command takes the only run that
// fits (fits nil: the newest run) and notes in the transcript which run it
// used. No fitting run, or several, is an error asking for an id; what names
// the fitting runs in those lines ("awaiting a pick").
func (m *model) chatRun(fields []string, i int, fits func(*ledger.Record) bool, what string) (*ledger.Record, error) {
	if ref := explicitRunArg(fields, i); ref != "" {
		return m.resolveRun(ref)
	}
	if fits == nil {
		if len(m.snap.runs) == 0 {
			return nil, errors.New("no runs yet")
		}
		r := m.snap.runs[0]
		m.chatLog = append(m.chatLog, dimStyle.Render("  using the newest run "+shortRunID(r.ID)+" ("+r.Skill+")"))
		return r, nil
	}
	var hits []*ledger.Record
	for _, r := range m.snap.runs {
		if fits(r) {
			hits = append(hits, r)
		}
	}
	switch len(hits) {
	case 0:
		return nil, fmt.Errorf("no run is %s", what)
	case 1:
		r := hits[0]
		m.chatLog = append(m.chatLog, dimStyle.Render("  using run "+shortRunID(r.ID)+" ("+r.Skill+"), the only one "+what))
		return r, nil
	}
	names := make([]string, 0, len(hits))
	for i, r := range hits {
		if i == 5 {
			names = append(names, fmt.Sprintf("+%d more", len(hits)-i))
			break
		}
		names = append(names, shortRunID(r.ID)+" "+r.Skill)
	}
	return nil, fmt.Errorf("%d runs are %s (%s): give an id", len(hits), what, strings.Join(names, ", "))
}

func (m model) hasSkill(name string) bool {
	for _, s := range m.snap.skills {
		if s.Name == name {
			return true
		}
	}
	return false
}

// statusLines is the /status summary: provider, enabled skills, heartbeat, due.
func (m model) statusLines() []string {
	prov := "-"
	hb := "off"
	if m.cfg != nil {
		prov = m.cfg.OMP.Provider
		if m.cfg.HeartbeatOff() == "" {
			hb = "on"
		}
	}
	on := 0
	for _, s := range m.snap.skills {
		if s.Enabled {
			on++
		}
	}
	due := "-"
	if len(m.snap.due) > 0 {
		due = strings.Join(m.snap.due, ", ")
	}
	return []string{
		inkStyle.Render(fmt.Sprintf("  provider %s  skills %d/%d on  heartbeat %s", prov, on, len(m.snap.skills), hb)),
		inkStyle.Render("  due: " + due),
	}
}

// authProcess builds a tea.ExecProcess command that hands the terminal to an
// interactive `aeon auth login|logout` (the omp device-code/browser flow),
// then resumes the TUI. It re-execs this same binary so the CLI's profile wiring
// is reused verbatim; cwd is the workspace so the child finds aeon.toml.
func (m model) authProcess(action, provider string) (tea.Cmd, error) {
	// Refuse an unknown provider, or a logout of nothing, here: once the
	// terminal is handed over the only thing back is "exit status 1".
	if err := tuiCheckAuth(m.cfg, action, provider); err != nil {
		return nil, err
	}
	self, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("cannot locate the aeon binary: %v", err)
	}
	args := []string{"auth", action}
	if strings.TrimSpace(provider) != "" {
		args = append(args, provider)
	}
	c := exec.Command(self, args...)
	if m.cfg != nil {
		c.Dir = m.cfg.WorkspaceDir
	}
	return tea.ExecProcess(c, func(err error) tea.Msg {
		return loginDoneMsg{action: action, err: err}
	}), nil
}

// handleLoginDone records the outcome of an interactive auth flow and refreshes
// the dashboard, since the profile's subscriptions may have changed. When the
// login was triggered by the setup wizard and succeeded, it kicks off the
// one-shot omp call that writes STRATEGY.md from the operator's description.
func (m model) handleLoginDone(msg loginDoneMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.logErr(msg.action + " failed: " + msg.err.Error())
	} else {
		m.chatLog = append(m.chatLog, okStyle.Render(msg.action+" complete"))
	}

	// A login/logout changes the logged-in set, so refresh the autocomplete cache.
	cmds := []tea.Cmd{loadCmd(m.cfg), authProvidersCmd(m.cfg), signedInCmd(m.cfg)}
	if seed := m.takeSetupStrategy(msg); seed != "" {
		m.chatLog = append(m.chatLog, dimStyle.Render("generating STRATEGY.md from your description..."))
		m.inflight++
		cmds = append(cmds, generateStrategyCmd(m.cfg, seed), m.spinner.Tick)
	}
	m.refreshChatVP()
	return m, tea.Batch(cmds...)
}

// openNamedOutput opens the output viewer on a specific skill's latest result.
func (m model) openNamedOutput(name string) model {
	w := m.width
	if w <= 0 {
		w = 80
	}
	vp := viewport.New(w, m.bodyViewportHeight())
	vp.SetHorizontalStep(hscrollStep) // long result lines are reachable via ←/→
	vp.SetContent(readOutput(m.skillOutputPath(name)))
	m.output = vp
	m.outputTitle = "output - " + name
	m.outputOpen = true
	return m
}

// chatDeltaMsg is one streamed event from an in-flight settings turn; chatDoneMsg
// is the settled result. They arrive on m.chatEvents and are pumped into Update
// one at a time by waitChatCmd, so the transcript renders live without a data race
// on the model (the goroutine only ever touches the channel).
// busy on chatDoneMsg means the turn never started because a run held the
// workspace lock; text is the refused message so it can go back in the input.
type chatDeltaMsg struct{ kind, text string }
type chatDoneMsg struct {
	res  chat.TurnResult
	busy bool
	text string
}

// waitChatCmd blocks on the event channel and returns the next message. Re-issued
// after each delta so the stream keeps flowing until chatDoneMsg arrives.
func waitChatCmd(ch chan tea.Msg) tea.Cmd {
	return func() tea.Msg { return <-ch }
}

// initChat builds the always-present chat panel: the omp-backed session (real
// omp streamer + git publisher), the input, and the transcript viewport. Called
// once at startup since chat is the main surface, not a toggled overlay.
func (m *model) initChat() {
	if m.chatSession == nil {
		m.chatSession = chat.New(m.cfg, omp.Exec{}, gitpub.Git{})
		// Hold each aeon.toml edit for a y/n confirm with its diff, as every
		// other TUI aeon.toml write asks first.
		m.chatSession.HoldAeon = true
	}
	ti := textinput.New()
	ti.Placeholder = "tell aeon what settings to change"
	ti.Prompt = "> "
	ti.Focus()
	m.chatInput = ti
	m.sizeInputs()
	m.chatVP = viewport.New(m.width, 1)
	if len(m.chatLog) == 0 {
		workspace := ""
		if m.cfg != nil {
			workspace = m.cfg.WorkspaceDir
		}
		// Resume a saved transcript when one exists; otherwise start empty (the
		// keybar in the footer already explains the controls).
		// The resumed marker is display-only: persistChat drops it, so it no
		// longer piles up one more line on every restart.
		if log, hist, ok := loadPersistedChat(workspace); ok && len(log) > 0 {
			m.chatLog = log
			m.chatHistory = hist
			m.chatHistIdx = len(hist)
			m.chatLog = append(m.chatLog, dimStyle.Render(resumedMarker))
		}
	}
	m.refreshChatVP()
}

// updateChatInput handles keys while the chat panel holds focus. When the slash
// autocomplete popup is open (input starts with "/"), up/down move its selection
// and tab completes it; otherwise tab moves focus to the lists. Enter runs a
// slash command or sends a plain message to omp. Enter is ignored mid-turn so
// turns cannot overlap.
func (m model) updateChatInput(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	sugs := m.activeSuggestions()
	// A reverse-incremental search grabs every key until it is accepted or aborted.
	if m.chatRevSearch {
		return m.updateRevSearch(msg)
	}
	switch msg.String() {
	case "ctrl+c":
		return m.quitOrInterrupt()
	case "ctrl+x":
		// Cancel an in-flight skill run without leaving chat (or quitting).
		return m.cancelRun()
	case "esc":
		// esc peels back one layer at a time and only leaves chat from an idle,
		// empty prompt: with the slash popup open it just closes it (keeping the
		// typed text); mid-turn it cancels the turn and stays; with text typed it
		// clears the input and stays. Leaving chat on a stray esc used to put focus
		// on the skills list, where the next enter launched a skill.
		if len(sugs) > 0 {
			m.chatAcDismiss = true
			m.chatAcCursor = 0
			m.chatAcMoved = false
			return m, nil
		}
		if m.chatStreaming {
			m.cancelChatTurn()
			return m, nil
		}
		if m.chatInput.Value() != "" {
			m.chatInput.SetValue("")
			m.chatHistIdx = len(m.chatHistory)
			return m, nil
		}
		m.focus = focusSkills
		m.chatInput.Blur()
		return m, nil
	case "ctrl+r":
		// ctrl+r opens the reverse search only when the slash popup is closed.
		if len(sugs) == 0 {
			return m.enterRevSearch()
		}
		return m, nil
	case "up":
		if len(sugs) > 0 {
			m.chatAcCursor = clamp(m.chatAcCursor-1, len(sugs))
			m.chatAcMoved = true
			return m, nil
		}
		// No popup: scroll the transcript. chatScrolled pauses the auto-pin so a
		// streamed delta does not snap the view back down while reading history.
		// (Input history is on ctrl+p/ctrl+n so it never fights transcript scroll.)
		m.chatVP.ScrollUp(1)
		m.chatScrolled = !m.chatVP.AtBottom()
		return m, nil
	case "ctrl+p":
		if len(sugs) > 0 {
			m.chatAcCursor = clamp(m.chatAcCursor-1, len(sugs))
			m.chatAcMoved = true
			return m, nil
		}
		// ctrl+p recalls an older submitted input line; arrows keep scrolling the
		// transcript so the two never contend for the same key.
		if len(m.chatHistory) > 0 {
			m.historyOlder()
			return m, nil
		}
		m.chatVP.ScrollUp(1)
		m.chatScrolled = !m.chatVP.AtBottom()
		return m, nil
	case "down":
		if len(sugs) > 0 {
			m.chatAcCursor = clamp(m.chatAcCursor+1, len(sugs))
			m.chatAcMoved = true
			return m, nil
		}
		m.chatVP.ScrollDown(1)
		m.chatScrolled = !m.chatVP.AtBottom()
		return m, nil
	case "ctrl+n":
		if len(sugs) > 0 {
			m.chatAcCursor = clamp(m.chatAcCursor+1, len(sugs))
			m.chatAcMoved = true
			return m, nil
		}
		// ctrl+n walks input history back toward the live input.
		if m.chatHistIdx < len(m.chatHistory) {
			m.historyNewer()
			return m, nil
		}
		m.chatVP.ScrollDown(1)
		m.chatScrolled = !m.chatVP.AtBottom()
		return m, nil
	case "pgup":
		m.chatVP.PageUp()
		m.chatScrolled = !m.chatVP.AtBottom()
		return m, nil
	case "pgdown":
		m.chatVP.PageDown()
		m.chatScrolled = !m.chatVP.AtBottom()
		return m, nil
	case "tab":
		if len(sugs) > 0 {
			i := clamp(m.chatAcCursor, len(sugs))
			m.chatInput.SetValue(sugs[i].insert)
			m.chatInput.CursorEnd()
			m.chatAcCursor = 0
			m.chatAcMoved = false
			return m, nil
		}
		m.focus = nextFocus(m.focus) // no popup: tab leaves chat for the lists
		m.chatInput.Blur()
		return m, nil
	case "enter":
		text := strings.TrimSpace(m.chatInput.Value())
		if m.chatStreaming {
			// Turns cannot overlap, so enter is ignored mid-turn - except /quit,
			// which cancels the turn and exits once it has reverted (ctrl+c's path).
			if isQuitCmd(text) {
				return m.execSlash(text)
			}
			return m, nil
		}
		// Enter acts on a popup row only when the operator chose one (moved the
		// selection) or the command name itself is still incomplete ("/sta").
		// Otherwise the typed line runs as-is: the first row must never complete
		// an optional argument ("/status" -> "/status ") or resolve an ambiguous
		// id to whichever match sorts first. tab still completes the row.
		if len(sugs) > 0 && (m.chatAcMoved || m.incompleteSlashName(text)) {
			return m.acceptSuggestion(sugs[clamp(m.chatAcCursor, len(sugs))].insert)
		}
		if text == "" {
			return m, nil
		}
		if strings.HasPrefix(text, "/") {
			return m.execSlash(text)
		}
		return m.sendChat(text)
	}
	// Any other key edits the input; a new keystroke resets the popup selection,
	// reopens a popup esc had dismissed, and ends any history recall so editing
	// starts from the live input again.
	var cmd tea.Cmd
	m.chatInput, cmd = m.chatInput.Update(msg)
	m.chatAcCursor = 0
	m.chatAcMoved = false
	m.chatAcDismiss = false
	m.chatHistIdx = len(m.chatHistory)
	return m, cmd
}

// acceptSuggestion is enter on a popup row: it runs the row's command outright,
// or - when the row still needs a required argument (its insertion ends in a
// space and the command's args are <required>, or it is a subcommand stem like
// "/pack install ") - completes it inline and waits for the argument. A command
// whose arguments are all [optional] runs bare, never left as "/status " with a
// popup whose first row a second enter would pick.
func (m model) acceptSuggestion(ins string) (tea.Model, tea.Cmd) {
	m.chatAcCursor = 0
	m.chatAcMoved = false
	if strings.HasSuffix(ins, " ") && !optionalArgsOnly(strings.TrimSpace(ins)) {
		m.chatInput.SetValue(ins)
		m.chatInput.CursorEnd()
		return m, nil
	}
	return m.execSlash(strings.TrimSpace(ins))
}

// optionalArgsOnly reports whether line is a bare built-in command whose
// arguments are all optional ("[id]", "[provider] [owner/name]"), so it can run
// with none. A command with a <required> argument, or anything that is not a
// bare known command (a subcommand stem), is false.
func optionalArgsOnly(line string) bool {
	for _, c := range slashCmds {
		if c.name == line {
			return strings.HasPrefix(strings.TrimSpace(c.args), "[")
		}
	}
	return false
}

// incompleteSlashName reports whether text is a slash command whose name is still
// being typed: no argument yet, and the name is not itself a command, an alias,
// or a skill. Only then does enter complete the name from the popup; a complete
// name runs as typed.
func (m model) incompleteSlashName(text string) bool {
	if !strings.HasPrefix(text, "/") || strings.ContainsAny(text, " \t") {
		return false
	}
	name := strings.ToLower(text)
	switch name {
	case "/?", "/q":
		return false
	}
	for _, c := range slashCmds {
		if c.name == name {
			return false
		}
	}
	return !m.hasSkill(strings.TrimPrefix(text, "/"))
}

// isQuitCmd reports whether a typed line is /quit (or its /q alias).
func isQuitCmd(text string) bool {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "/quit", "/q":
		return true
	}
	return false
}

// cancelChatTurn cancels the in-flight settings turn and marks it operator-
// cancelled so its settle reads "turn cancelled". The turn keeps streaming state
// until handleChatDone lands: Send still reverts out-of-scope writes and
// releases the run lock after the cancel, and nothing may start over it first.
func (m *model) cancelChatTurn() {
	if !m.chatStreaming {
		return
	}
	if m.chatCancel != nil {
		m.chatCancel()
		m.chatCancel = nil
	}
	m.chatCancelled = true
}

// recordChatHistory appends a submitted input line to the recall history, skipping
// empties and consecutive duplicates, then parks the recall cursor at the live
// tail so the next up starts from the newest entry.
func (m *model) recordChatHistory(line string) {
	line = strings.TrimSpace(line)
	if line != "" {
		if n := len(m.chatHistory); n == 0 || m.chatHistory[n-1] != line {
			m.chatHistory = append(m.chatHistory, line)
		}
	}
	m.chatHistIdx = len(m.chatHistory)
}

// recallingHistory reports whether the input holds an untouched line recalled
// from input history.
func (m model) recallingHistory() bool {
	i := m.chatHistIdx
	return i >= 0 && i < len(m.chatHistory) && m.chatInput.Value() == m.chatHistory[i]
}

// historyOlder steps the recall cursor to an older submitted line and loads it
// into the input.
func (m *model) historyOlder() {
	if m.chatHistIdx > 0 {
		m.chatHistIdx--
	}
	if m.chatHistIdx >= 0 && m.chatHistIdx < len(m.chatHistory) {
		m.chatInput.SetValue(m.chatHistory[m.chatHistIdx])
		m.chatInput.CursorEnd()
	}
}

// historyNewer steps the recall cursor back toward the live input; reaching the
// tail clears the input so the operator is back at a blank prompt.
func (m *model) historyNewer() {
	m.chatHistIdx++
	if m.chatHistIdx >= len(m.chatHistory) {
		m.chatHistIdx = len(m.chatHistory)
		m.chatInput.SetValue("")
		return
	}
	m.chatInput.SetValue(m.chatHistory[m.chatHistIdx])
	m.chatInput.CursorEnd()
}

// enterRevSearch begins a ctrl+r reverse-incremental search, stashing the current
// input so esc can restore it and blanking the field for the query.
func (m model) enterRevSearch() (tea.Model, tea.Cmd) {
	m.chatRevSearch = true
	m.chatRevQuery = ""
	m.chatRevSaved = m.chatInput.Value()
	m.chatHistIdx = len(m.chatHistory)
	m.chatInput.SetValue("")
	return m, nil
}

// updateRevSearch handles keys while the reverse-incremental search is active:
// typed runes extend the query, ctrl+r cycles to the next-older match, enter
// accepts the loaded match without running it, esc restores the pre-search input,
// and backspace edits the query.
func (m model) updateRevSearch(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m.quitOrInterrupt()
	case "esc":
		m.chatInput.SetValue(m.chatRevSaved)
		m.chatInput.CursorEnd()
		m.chatRevSearch = false
		m.chatRevQuery = ""
		m.chatRevSaved = ""
		return m, nil
	case "enter":
		// Accept whatever the search loaded; the operator runs it with a second enter.
		m.chatRevSearch = false
		m.chatRevQuery = ""
		m.chatRevSaved = ""
		m.chatHistIdx = len(m.chatHistory)
		return m, nil
	case "ctrl+r":
		m.revSearchFrom(m.chatHistIdx - 1)
		return m, nil
	case "backspace":
		m.chatRevQuery = dropLastRune(m.chatRevQuery)
		m.revSearchFrom(len(m.chatHistory) - 1)
		return m, nil
	}
	if t, ok := typedText(msg); ok {
		m.chatRevQuery += t
		m.revSearchFrom(len(m.chatHistory) - 1)
	}
	return m, nil
}

// revSearchFrom loads the most-recent history entry at or before start that
// contains the current query (case-insensitive); an empty query blanks the input
// and no match leaves it unchanged.
func (m *model) revSearchFrom(start int) {
	if m.chatRevQuery == "" {
		m.chatInput.SetValue("")
		return
	}
	if start >= len(m.chatHistory) {
		start = len(m.chatHistory) - 1
	}
	q := strings.ToLower(m.chatRevQuery)
	for i := start; i >= 0; i-- {
		if strings.Contains(strings.ToLower(m.chatHistory[i]), q) {
			m.chatHistIdx = i
			m.chatInput.SetValue(m.chatHistory[i])
			m.chatInput.CursorEnd()
			return
		}
	}
}

// sendChat streams one omp settings turn for a plain (non-slash) message.
//
// A turn snapshots the workspace and reverts every out-of-scope change when it
// settles, exactly like a run, so a turn overlapping a run would revert that
// run's outputs (and the run would revert the turn's aeon.toml edit). The turn
// therefore holds the workspace run lock for its whole length. The lock is taken
// on the turn's own goroutine, never the UI one, and never waited on: when a
// run (TUI, daemon, or tick) holds it the turn is refused before omp is called,
// with a clear transcript line and the message put back in the input. While a
// turn holds it, a TUI run is requeued by the pump and the daemon skips its
// tick, the same as for any other lock holder.
func (m model) sendChat(text string) (tea.Model, tea.Cmd) {
	m.recordChatHistory(text)
	m.chatLog = append(m.chatLog, labelStyle.Render("you> ")+text)
	m.chatInput.SetValue("")
	m.chatDraft = ""
	m.chatAcCursor = 0
	m.chatScrolled = false // a fresh turn follows the tail again
	m.chatStreaming = true
	m.chatCancelled = false
	m.chatStart = time.Now()
	m.frame = 0
	ctx, cancel := context.WithCancel(context.Background())
	m.chatCancel = cancel
	ch := make(chan tea.Msg, 64)
	m.chatEvents = ch
	sess := m.chatSession
	workspace := ""
	if m.cfg != nil {
		workspace = m.cfg.WorkspaceDir
	}
	go func() {
		// The done message goes out only after the lock is released (the locked
		// body returns first), so a quit waiting on it never exits with the run
		// lock still held.
		ch <- func() chatDoneMsg {
			if workspace != "" {
				lockToken, release, ok, err := runner.AcquireRunLockToken(workspace, time.Now())
				if err != nil {
					return chatDoneMsg{res: chat.TurnResult{Err: fmt.Errorf("run lock: %w", err)}}
				}
				if !ok {
					return chatDoneMsg{busy: true, text: text}
				}
				defer release()
				defer runner.StartLockRenewal(workspace, lockToken)()
			}
			tr := sess.Send(ctx, text, func(e chat.Event) {
				ch <- chatDeltaMsg{kind: e.Kind, text: e.Text}
			})
			return chatDoneMsg{res: tr}
		}()
	}()
	m.refreshChatVP()
	m.persistChat()
	// Start the spinner alongside the stream so the "working" indicator animates.
	return m, tea.Batch(waitChatCmd(ch), m.spinner.Tick)
}

// handleChatDelta folds one streamed event into the current-turn draft and waits
// for the next. Text accumulates; tool and error events show as their own lines.
func (m model) handleChatDelta(msg chatDeltaMsg) (tea.Model, tea.Cmd) {
	switch msg.kind {
	case "text":
		m.chatDraft += msg.text
	case "tool":
		m.chatDraft += "\n" + inkStyle.Render("· "+msg.text) + "\n"
	case "error":
		m.chatDraft += "\n" + errStyle.Render("error: "+msg.text)
	}
	m.refreshChatVP()
	return m, waitChatCmd(m.chatEvents)
}

// handleChatDone finalizes a turn: it commits the assistant text and a one-line
// scope summary to the transcript, reloads aeon.toml from disk (the turn may have
// changed it), and refreshes the dashboard snapshot.
func (m model) handleChatDone(msg chatDoneMsg) (tea.Model, tea.Cmd) {
	tr := msg.res
	m.chatStreaming = false
	cancelled := m.chatCancelled
	m.chatCancelled = false
	if m.chatCancel != nil {
		m.chatCancel()
		m.chatCancel = nil
	}
	// The operator cancelled this turn, so whatever error the killed omp left is
	// the cancel itself: report it as such, not as "omp exit -1: signal: killed".
	if cancelled && tr.Err != nil && !errors.Is(tr.Err, context.Canceled) {
		tr.Err = fmt.Errorf("turn cancelled: %w", context.Canceled)
	}
	// A quit deferred to let this turn revert and release the lock exits now,
	// unless a run is still settling (its actionMsg then finishes the quit).
	quitNow := m.quitting && m.runCancel == nil && m.inflight == 0
	if msg.busy {
		// Refused before omp ran: nothing changed, so skip the settings summary and
		// config reload, and hand the message back unless a new one is being typed.
		m.logErr("not sent: " + BusyStatus)
		if m.chatInput.Value() == "" {
			m.chatInput.SetValue(msg.text)
			m.chatInput.CursorEnd()
		}
		m.chatDraft = ""
		m.refreshChatVP()
		m.persistChat()
		if quitNow {
			return m, tea.Quit
		}
		return m, nil
	}
	final := tr.Assistant
	if strings.TrimSpace(final) == "" {
		final = m.chatDraft
	}
	if strings.TrimSpace(final) != "" {
		m.chatLog = append(m.chatLog, okStyle.Render("omp> ")+final)
	}
	m.chatLog = append(m.chatLog, chatSummary(tr))
	// On a committing turn, show the aeon.toml diff for that commit below the summary.
	if tr.Committed != "" && m.cfg != nil {
		m.chatLog = append(m.chatLog, commitDiff(m.cfg.WorkspaceDir, tr.Committed)...)
	}
	if tr.Pending != nil && m.cfg != nil {
		m.chatLog = append(m.chatLog, pendingDiff(tr.Pending)...)
	}
	m.chatDraft = ""
	// aeon.toml may have changed; reload so the dashboard reflects new settings.
	if m.cfg != nil && m.cfg.Path != "" {
		if c, err := config.Load(m.cfg.Path); err == nil {
			m.cfg = c
		}
	}
	m.refreshChatVP()
	m.persistChat()
	if quitNow {
		return m, tea.Quit
	}
	if tr.Pending != nil && m.cfg != nil && m.confirmActive {
		// Another confirm is open; never swap it out from under the operator.
		m.logErr("settings: aeon.toml change not applied (another confirm was open); send the request again")
	} else if tr.Pending != nil && m.cfg != nil {
		m.chatPending = tr.Pending
		mm, cmd := m.askConfirm("chat-apply", "", "Apply the settings assistant's aeon.toml change shown in the chat? It is written and committed only on yes.")
		return mm, tea.Batch(cmd, loadCmd(m.cfg))
	}
	return m, loadCmd(m.cfg)
}

// chatApplyCmd writes and commits a confirmed settings-assistant edit under
// the run lock, like every other aeon.toml write.
func chatApplyCmd(cfg *config.File, sess *chat.Session, p *chat.Pending) tea.Cmd {
	return lockedCfg(cfg, func() tea.Msg {
		sha, err := sess.Apply(p)
		if err != nil {
			return actionMsg{status: err.Error(), isErr: true}
		}
		if sha == "" {
			return actionMsg{status: "settings: aeon.toml updated", reloadCfg: true}
		}
		return actionMsg{status: "settings: aeon.toml updated (committed " + sha + ")", reloadCfg: true}
	})
}

// chatSummary renders the settings outcome line for a settled turn.
func chatSummary(tr chat.TurnResult) string {
	switch {
	case errors.Is(tr.Err, context.Canceled):
		// A cancel is the operator's own action, not a failure. Edits the turn made
		// before the cancel were still scope-checked; say if any were kept.
		msg := "turn cancelled"
		switch {
		case tr.Committed != "":
			msg += " - aeon.toml edits made before the cancel were kept (committed " + tr.Committed + ")"
		case len(tr.Changed) > 0:
			msg += " - kept edits made before the cancel: " + strings.Join(tr.Changed, ", ")
		}
		if len(tr.Reverted) > 0 {
			msg += "; reverted out-of-scope: " + strings.Join(tr.Reverted, ", ")
		}
		return dimStyle.Render(msg)
	case tr.Err != nil:
		return errStyle.Render("turn error: " + tr.Err.Error())
	case tr.Committed != "":
		return labelStyle.Render("settings: aeon.toml updated (committed " + tr.Committed + ")")
	case tr.Pending != nil:
		return labelStyle.Render("settings: aeon.toml change ready, not applied yet (confirm below)")
	case len(tr.Changed) > 0:
		return labelStyle.Render("settings: updated " + strings.Join(tr.Changed, ", "))
	case len(tr.Reverted) > 0:
		return errStyle.Render("reverted out-of-scope: " + strings.Join(tr.Reverted, ", "))
	default:
		return dimStyle.Render("no settings changed")
	}
}

// chatRegionHeight is the outer height of the chat panel at the bottom of the
// body, mirroring viewBody's 42% top / rest bottom split so the viewport sizes
// itself the same on a refresh as it does on a render.
func (m model) chatRegionHeight() int {
	bh := m.bodyHeight()
	if bh < minSplitBody {
		return bh // viewBody gives the whole body to the chat
	}
	topH := bh * 42 / 100
	if topH < 5 {
		topH = 5
	}
	chatH := bh - topH
	if chatH < 4 {
		chatH = 4
	}
	return chatH
}

// refreshChatVP re-renders the transcript into the viewport and, unless the
// operator has scrolled off the tail, pins it to the bottom so the newest text is
// visible. Honoring chatScrolled is what lets a streamed delta or a resize refresh
// without yanking the view back down while the operator is reading history.
func (m *model) refreshChatVP() {
	w := m.width
	if w <= 0 {
		w = 80
	}
	m.chatVP.Width = w - 4 // border(2) + 1-col gutter each side
	m.chatVP.Height = m.chatVPHeight(m.chatRegionHeight())
	m.chatVP.SetContent(m.chatContent())
	if !m.chatScrolled {
		m.chatVP.GotoBottom()
	}
}

// chatContent is the full transcript plus the in-flight draft while streaming,
// wrapped to the transcript width. The viewport clips long lines, so without
// the wrap a /help row or a long reply lost its tail past the right border; a
// wrapped row hangs under its description column (hangMark) or its indent.
func (m model) chatContent() string {
	lines := append([]string{}, m.chatLog...)
	if m.chatStreaming {
		lines = append(lines, okStyle.Render("omp> ")+m.chatDraft)
	}
	return wrapToWidth(strings.Join(lines, "\n"), m.chatVP.Width)
}

// chatHint is the transient hint row under the chat input (reverse-search echo
// or the streaming clock), or "" when idle and the transcript keeps that row.
func (m model) chatHint() string {
	switch {
	case m.chatRevSearch:
		return helpStyle.Render(fmt.Sprintf("(reverse-i-search)'%s': %s", m.chatRevQuery, m.chatInput.Value()))
	case m.chatStreaming:
		secs := int(time.Since(m.chatStart).Seconds())
		return shimmer("working", m.frame) + dimStyle.Render(dots(m.frame)+fmt.Sprintf("  %ds   esc to cancel", secs))
	}
	return ""
}

// chatVPHeight is the transcript viewport height inside a chat panel of outer
// height h: the border, title, input, the hint row only when one is shown, and
// the popup rows come off. refreshChatVP (which pins the tail) and viewChat
// (which draws) both use it, so the stored and drawn heights never disagree -
// the mismatch left a blank row above the input whenever the chat was idle.
func (m model) chatVPHeight(h int) int {
	innerH := h - 2
	if innerH < 1 {
		innerH = 1
	}
	vpH := innerH - 2 - m.chatPopupRows() // title + input + popup rows
	if m.chatHint() != "" {
		vpH--
	}
	if vpH < 1 {
		vpH = 1
	}
	return vpH
}

func (m model) viewChat(w, h int) string {
	innerW := w - 2
	if innerW < 1 {
		innerW = 1
	}
	innerH := h - 2
	if innerH < 1 {
		innerH = 1
	}
	// cw is the content width inside a 1-column gutter on each side (the panel
	// padding below), so text breathes off the border instead of hugging it.
	cw := innerW - 2
	if cw < 1 {
		cw = 1
	}
	// The static keybar now lives in the footer, so the chat box keeps a hint row
	// only for the transient states tied to the input (reverse-search echo, the
	// streaming clock). When idle there is no hint line and the transcript gets
	// that row back.
	hint := m.chatHint()
	m.chatVP.Width = cw
	m.chatVP.Height = m.chatVPHeight(h)
	m.chatInput.Width = inputWidth(cw, m.chatInput.Prompt)
	title := sectionHeader("chat", cw, m.focus == focusChat)
	parts := []string{title, m.chatVP.View()}
	parts = append(parts, m.chatPopupLines(cw)...)
	parts = append(parts, m.chatInput.View())
	if hint != "" {
		parts = append(parts, hint)
	}
	content := lipgloss.JoinVertical(lipgloss.Left, parts...)
	return borderBox(content, w, h, 1, m.focus == focusChat)
}

// helpRows renders one /help entry: the command and its description on one row
// with the description column hung (hangMark) so it wraps under itself on a
// narrow terminal. A label too long for the 20-column command column gets its
// own row and the description drops to the next one, still in that column.
func helpRows(label, desc string) []string {
	const labelW = 20
	if len([]rune(label)) <= labelW {
		return []string{inkStyle.Render(fmt.Sprintf("  %-*s ", labelW, label) + hangMark + desc)}
	}
	return []string{
		inkStyle.Render("  " + hangMark + label),
		inkStyle.Render(strings.Repeat(" ", labelW+3) + desc),
	}
}

// chatPopupLines renders the autocomplete rows (label + description) with the
// selected row highlighted, drawn just above the input.
func (m model) chatPopupLines(innerW int) []string {
	sugs := m.activeSuggestions()
	if len(sugs) == 0 {
		return nil
	}
	return popupRows(sugs, clamp(m.chatAcCursor, len(sugs)), innerW)
}

// popupRows renders the visible window of suggestion rows (max 6) around sel.
// The label column is sized to the widest visible label that fits in 3/5 of
// the row (at least 20), and a label is always followed by at least two
// spaces, so a long label - an intention note, a run id plus skill - never
// runs straight into its description as if they were one phrase. A label wider
// than the column (the `/run <skill> [--no-git] ...` args) is cut with an
// ellipsis, so its description still shows and every description starts in
// the same column.
func popupRows(sugs []suggestion, sel, innerW int) []string {
	// Scroll the (max 6-row) popup so the selected suggestion stays visible; a fixed
	// window anchored at 0 would hide the selection once the cursor passes row 6.
	off := windowOffset(sel, 6)
	end := off + 6
	if end > len(sugs) {
		end = len(sugs)
	}
	labelW := 20
	for i := off; i < end; i++ {
		if n := len([]rune(sugs[i].label)); n <= innerW*3/5 {
			labelW = max(labelW, n)
		}
	}
	var lines []string
	for i := off; i < end; i++ {
		s := sugs[i]
		row := s.label
		if s.desc != "" {
			row = fmt.Sprintf("%-*s  %s", labelW, truncate(s.label, labelW), s.desc)
		}
		row = truncate("  "+row, innerW)
		if i == sel {
			lines = append(lines, selStyle.Width(innerW).Render(row))
		} else {
			lines = append(lines, popupStyle.Width(innerW).Render(row))
		}
	}
	return lines
}
