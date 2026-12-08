package tui

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/due"
	"github.com/aeonfun/aeon-next/internal/health"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/runner"
	"github.com/aeonfun/aeon-next/internal/skill"
	"github.com/aeonfun/aeon-next/internal/usage"
)

// This file brings the runs and observability half of the CLI into the TUI:
// /run flags, /run-due, /run-due-skills, the /due table, and the /health,
// /logs, /skills, and
// brief /trace overlays, and the /usage summary, plus the confirm gate for the palette's outward
// actions. It is kept apart from chat.go/overlay.go/palette.go so those shared
// tables only carry a one-line hook into here.

// Confirm prompts shared by the keys, slash commands, and palette items, so the
// palette asks exactly what `w`, `x`, /watchdog, and /sync already ask.
const (
	watchdogPrompt  = "Run watchdog? It can SIGKILL a wedged run."
	syncPrompt      = "Sync the workspace? It pulls from origin, then pushes local commits."
	reconcilePrompt = "Run reconcile? It can re-run stuck skills (paid runs that may commit and push) and retry the outbox."
)

// logsTailLines and logsTailBytes bound the omp.jsonl tail /logs shows: the last
// 40 lines like the CLI, read from at most the file's last 256 KiB so a huge
// transcript never loads whole. logsLineCap clips one oversized event line (a
// tool result can be megabytes) so the overlay stays scrollable.
const (
	logsTailLines = 40
	logsTailBytes = 256 * 1024
	logsLineCap   = 600
)

// runOptions maps a queued run request onto runner.Options. A scheduled request
// (from /run-due-skills) leaves TriggerKind empty so the runner infers schedule or
// reactive and claims the slot's idempotency key, the same as the CLI run-due;
// every other request is a manual run. NoTTYPrompt is always set: bubbletea owns
// the terminal, so a confirmed computer-use run must not prompt on /dev/tty.
func (r runReq) runOptions() runner.Options {
	o := runner.Options{
		Skill:       r.skill,
		Model:       r.model,
		Confirm:     r.confirm,
		Var:         r.varStr,
		VarSet:      r.varSet,
		NoGit:       r.noGit,
		NoScore:     r.noScore,
		NoNotify:    r.noNotify,
		Timeout:     r.timeout,
		NoTTYPrompt: true,
	}
	if r.scheduled {
		o.Scheduled = true
	} else {
		o.TriggerKind = "manual"
	}
	return o
}

// splitToken cuts the first whitespace-delimited token off s and returns it with
// the remainder, left-trimmed but otherwise verbatim so a var keeps its spacing.
func splitToken(s string) (tok, rest string) {
	s = strings.TrimLeft(s, " \t")
	j := strings.IndexAny(s, " \t")
	if j < 0 {
		return s, ""
	}
	return s[:j], strings.TrimLeft(s[j:], " \t")
}

// parseRunArgs builds the run request for `/run <skill> [flags] [--] [var]` from
// the raw text after the skill name. Leading --no-git, --no-score, --no-notify,
// and --timeout D (or --timeout=D) are the CLI's run flags; the first token that
// is not a flag starts the var, and a bare -- ends the flags so a var may itself
// start with --. An unknown flag or a bad duration is an error, never silently
// folded into the var. dashed reports whether a bare -- ended the flags, i.e.
// the operator explicitly marked what follows as the var.
func parseRunArgs(skillName, rest string) (req runReq, dashed bool, err error) {
	req = runReq{skill: skillName}
	for {
		tok, after := splitToken(rest)
		if tok == "" {
			rest = ""
			break
		}
		if tok == "--" {
			rest = after
			dashed = true
			break
		}
		if !strings.HasPrefix(tok, "--") {
			rest = strings.TrimLeft(rest, " \t")
			break
		}
		name, val, hasVal := strings.Cut(tok, "=")
		switch name {
		case "--no-git", "--no-score", "--no-notify":
			if hasVal {
				return runReq{}, false, fmt.Errorf("%s takes no value", name)
			}
			switch name {
			case "--no-git":
				req.noGit = true
			case "--no-score":
				req.noScore = true
			default:
				req.noNotify = true
			}
		case "--model":
			if !hasVal {
				val, after = splitToken(after)
			}
			if !runner.ValidModelOverride(val) {
				return runReq{}, false, fmt.Errorf("--model %q: want provider/model", val)
			}
			req.model = val
		case "--timeout":
			if !hasVal {
				val, after = splitToken(after)
			}
			if val == "" {
				return runReq{}, false, errors.New("--timeout needs a duration (e.g. 90m, 10h)")
			}
			d, err := time.ParseDuration(val)
			if err != nil || d <= 0 {
				return runReq{}, false, fmt.Errorf("--timeout %q: want a positive duration (e.g. 90m, 10h)", val)
			}
			req.timeout = d
		default:
			return runReq{}, false, fmt.Errorf("unknown flag %s (put -- before a var that starts with --)", tok)
		}
		rest = after
	}
	req.varStr = rest
	req.varSet = rest != ""
	return req, dashed, nil
}

// slashRunSkill launches skillName with the flags and var parsed from rest, the
// shared body of `/run <skill> ...` and a bare `/<skill> ...`. A parse error is a
// red line in the transcript and nothing runs.
func (m model) slashRunSkill(skillName, rest string) (tea.Model, tea.Cmd) {
	req, dashed, err := parseRunArgs(skillName, rest)
	if err != nil {
		m.logErr("run " + skillName + ": " + err.Error())
		m.refreshChatVP()
		m.persistChat()
		return m, nil
	}
	// Flags are only read before the var, so `/run x topic --no-git` runs WITH git
	// and a var of "topic --no-git". Say so rather than let it pass silently; an
	// explicit -- means the operator meant it as var text.
	if f := runFlagInVar(req.varStr); f != "" && !dashed {
		m.chatLog = append(m.chatLog, errStyle.Render(fmt.Sprintf(
			"note: %s after the var is part of the var, not a flag - put flags first (/run %s %s <var>)", f, skillName, f)))
		m.persistChat()
	}
	m.refreshChatVP()
	return m.startOrQueueRun(req)
}

// runFlagInVar returns the first token of a run var that looks like one of the
// /run flags (--model, --no-git, --no-score, --no-notify, --timeout[=D]), or "".
func runFlagInVar(v string) string {
	for _, tok := range strings.Fields(v) {
		name, _, _ := strings.Cut(tok, "=")
		switch name {
		case "--no-git", "--no-score", "--no-notify", "--model", "--timeout":
			return name
		}
	}
	return ""
}

// execRunsSlash handles the run and observability slash commands. It runs before
// execSlash's switch and reports handled=false for anything else, so the switch
// keeps every other command. Commands that only print finish the transcript
// themselves (refresh + persist), the same tail execSlash's switch ends with.
func (m model) execRunsSlash(name string, fields []string, line string) (tea.Model, tea.Cmd, bool) {
	done := func() (tea.Model, tea.Cmd, bool) {
		m.refreshChatVP()
		m.persistChat()
		return m, nil, true
	}
	switch name {
	case "/run":
		if len(fields) < 2 {
			m.logErr("usage: /run <skill> [--model provider/model] [--no-git] [--no-score] [--no-notify] [--timeout D] [--] [var]")
			return done()
		}
		if !m.hasSkill(fields[1]) {
			m.logErr("no such skill: " + fields[1])
			return done()
		}
		// Route through the shared start-or-queue path so a /run launched while the
		// workspace is busy is queued and auto-started when the lock frees; the
		// flags and var travel with the request through the queue and a requeue.
		mm, cmd := m.slashRunSkill(fields[1], rawAfter(line, 2))
		return mm, cmd, true
	case "/run-due":
		if len(fields) > 1 {
			m.logErr("usage: /run-due")
			return done()
		}
		m.refreshChatVP()
		mm, cmd := m.askConfirm("scheduler-tick", "", "Run the full scheduler tick? It pulls, reconciles, runs due skills, checks approvals and heartbeat, dispatches outbound, and syncs.")
		return mm, cmd, true
	case "/run-due-skills":
		if len(fields) > 1 {
			m.logErr("usage: /run-due-skills")
			return done()
		}
		if len(m.snap.dueItems) == 0 {
			m.chatLog = append(m.chatLog, dimStyle.Render("  no skills due"))
			return done()
		}
		m.refreshChatVP()
		mm, cmd := m.askRunDue()
		return mm, cmd, true
	case "/due":
		if len(m.snap.dueItems) == 0 {
			m.chatLog = append(m.chatLog, dimStyle.Render("  no skills due"))
			return done()
		}
		m.chatLog = append(m.chatLog, dueTableLines(m.snap.dueItems, time.Now().UTC())...)
		return done()
	case "/reconcile":
		// Reconcile can re-dispatch stuck skills (paid omp runs that may commit and
		// push), so it waits for a y/n like the other outward actions.
		m.refreshChatVP()
		mm, cmd := m.askConfirm("reconcile", "", reconcilePrompt)
		return mm, cmd, true
	case "/status":
		// `/status <id>` is the CLI's per-run form: the run's full record. Bare
		// /status stays the instance summary.
		if len(fields) >= 2 {
			if r := m.runRef(fields[1]); r != nil {
				mm, cmd := m.openOverlay(overlayRunDetail, "run detail - "+r.Skill, r.ID)
				return mm, cmd, true
			}
			m.logErr(m.noRunMsg(fields[1]))
			return done()
		}
		m.chatLog = append(m.chatLog, m.statusLines()...)
		return done()
	case "/trace":
		// The TUI defaults to the report view (the CLI defaults to brief), so
		// --report is accepted as a no-op for CLI muscle memory; --brief switches.
		brief := false
		var ref []string
		for _, f := range fields[1:] {
			switch {
			case f == "--brief":
				brief = true
			case f == "--report":
			case strings.HasPrefix(f, "-"):
				m.logErr("usage: /trace [id] [--brief|--report]")
				return done()
			default:
				ref = append(ref, f)
			}
		}
		r, err := m.chatRun(ref, 0, nil, "")
		if err != nil {
			m.logErr(err.Error())
			return done()
		}
		which, title := overlayTrace, "trace - "+r.Skill
		if brief {
			which, title = overlayTraceBrief, "trace (brief) - "+r.Skill
		}
		mm, cmd := m.openOverlay(which, title, r.ID)
		return mm, cmd, true
	case "/logs":
		// Default to the newest run, like the CLI's bare `logs`; an explicit id
		// accepts the short handle.
		r, err := m.chatRun(fields, 1, nil, "")
		if err != nil {
			m.logErr(err.Error())
			return done()
		}
		mm, cmd := m.openOverlay(overlayLogs, "logs - "+r.Skill, r.ID)
		return mm, cmd, true
	case "/health":
		mm, cmd := m.openOverlay(overlayHealth, "health - skill ranking", "")
		return mm, cmd, true
	case "/skills":
		mm, cmd := m.openOverlay(overlaySkills, "skills - roster", "")
		return mm, cmd, true
	case "/usage":
		by, since, err := parseUsageArgs(fields[1:])
		if err != nil {
			m.logErr(err.Error())
			return done()
		}
		mm, cmd := m.openOverlay(overlayUsage, "usage - "+since+" by "+by, by+" "+since)
		return mm, cmd, true
	}
	return m, nil, false
}

// runsExtraLoader is overlayLoader's extension for this file's overlays. health
// and skills render the current snapshot (health.Rank over the ledger, never the
// file-writing health.Refresh); logs and the brief trace read the ledger. All are
// pure reads.
func (m model) runsExtraLoader(which overlay, arg string) func() string {
	cfg, width := m.cfg, m.overlayWrapWidth()
	switch which {
	case overlayHealth:
		rows := m.snap.health
		return func() string { return renderHealth(rows, width) }
	case overlaySkills:
		skills := m.snap.skills
		return func() string { return renderSkills(skills, width) }
	case overlayLogs:
		return func() string { return loadLogs(cfg, arg) }
	case overlayTraceBrief:
		return func() string { return loadTraceMode(cfg, arg, false) }
	case overlayUsage:
		by, since, _ := strings.Cut(arg, " ")
		return func() string { return loadUsage(cfg, by, since) }
	}
	return nil
}

// loadTraceMode renders the delegation tree containing id, in report mode (each
// node's why/cost/score/tools/notify lines) or brief. The target is the resolved
// record's full id, so a short or partial id still marks the right node.
func loadTraceMode(cfg *config.File, id string, report bool) string {
	if cfg == nil {
		return errStyle.Render("no config")
	}
	recs, err := ledger.New(cfg.WorkspaceDir).List()
	if err != nil {
		return errStyle.Render("list runs: " + err.Error())
	}
	root, target, err := ledger.BuildTrace(recs, id)
	if err != nil {
		return errStyle.Render("trace " + id + ": " + err.Error())
	}
	return ledger.Format(root, target.ID, report, cfg.WorkspaceDir)
}

// askRunDue opens the confirm for /run-due-skills, naming every due skill so the
// operator sees exactly what will start. The names ride in the confirm arg, so
// what runs is what was shown even if the due list moves before the y.
func (m model) askRunDue() (tea.Model, tea.Cmd) {
	names := make([]string, 0, len(m.snap.dueItems))
	for _, it := range m.snap.dueItems {
		names = append(names, it.Name)
	}
	prompt := fmt.Sprintf("Run %d due skill(s) now as scheduled runs? %s", len(names), strings.Join(names, ", "))
	return m.askConfirm("run-due-skills", strings.Join(names, " "), prompt)
}

// enqueueDue starts the confirmed due skills through the run queue as scheduled
// runs: the first dispatches when the lock is free, the rest queue behind it and
// the pump drains them. Unlike a manual run there is no critical-skill modal; a
// scheduled run carries no confirmation, so the runner skips a critical skill the
// same way the CLI run-due does. It does none of run-due's surrounding work (git
// pull, approvals poll, heartbeat, selfcheck).
func (m model) enqueueDue(names []string) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	started, queued := 0, 0
	for _, n := range names {
		req := runReq{skill: n, scheduled: true}
		if m.runCancel == nil {
			var cmd tea.Cmd
			m, cmd = m.dispatchRun(req)
			cmds = append(cmds, cmd)
			started++
			continue
		}
		if m.queued(n) {
			continue
		}
		m.runQueue = append(m.runQueue, req)
		queued++
	}
	m.status = fmt.Sprintf("run-due-skills: started %d, queued %d", started, queued)
	m.statusErr = false
	return m, tea.Batch(cmds...)
}

// paletteGuarded routes the palette's outward actions through the same y/n
// confirm the keys and slash commands use, so the palette is never a bypass. It
// reports handled=false for the actions that stay immediate.
func (m model) paletteGuarded(it paletteItem) (tea.Model, tea.Cmd, bool) {
	if mm, cmd, ok := m.packPaletteSelect(it); ok {
		return mm, cmd, true
	}
	switch it.kind {
	case "watchdog":
		mm, cmd := m.askConfirm("watchdog", "", watchdogPrompt)
		return mm, cmd, true
	case "sync":
		mm, cmd := m.askConfirm("sync", "", syncPrompt)
		return mm, cmd, true
	case "enable", "disable":
		mm, cmd := m.askConfirm(it.kind, it.arg, it.kind+" skill "+it.arg+"?")
		return mm, cmd, true
	case "reconcile":
		mm, cmd := m.askConfirm("reconcile", "", reconcilePrompt)
		return mm, cmd, true
	case "cu-resume":
		mm, cmd := m.askConfirm("cu-resume", "", cuResumePrompt)
		return mm, cmd, true
	case "scheduler-tick":
		mm, cmd := m.askConfirm("scheduler-tick", "", "Run the full scheduler tick? It pulls, reconciles, runs due skills, checks approvals and heartbeat, dispatches outbound, and syncs.")
		return mm, cmd, true
	case "run-due-skills":
		if len(m.snap.dueItems) == 0 {
			m.status = "no skills due"
			m.statusErr = false
			return m, nil, true
		}
		mm, cmd := m.askRunDue()
		return mm, cmd, true
	}
	return m, nil, false
}

// runsPaletteItems offers the full tick, and the skill-only queue while due.
func (m *model) runsPaletteItems() []paletteItem {
	items := []paletteItem{{label: "run full scheduler tick", kind: "scheduler-tick"}}
	if n := len(m.snap.dueItems); n > 0 {
		items = append(items, paletteItem{label: fmt.Sprintf("run due skills (%d)", n), kind: "run-due-skills"})
	}
	return items
}

// dueTableLines renders the CLI `due` table (skill, slot, lateness, reason,
// policy) as transcript lines: a gold header, then one ink row per due skill.
func dueTableLines(items []due.Item, now time.Time) []string {
	var buf bytes.Buffer
	tw := tabwriter.NewWriter(&buf, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SKILL\tSLOT\tLATE\tREASON\tPOLICY")
	for _, it := range items {
		slot, late := "-", "-"
		if it.Slot != nil {
			slot = it.Slot.UTC().Format("2006-01-02T15:04Z")
			late = formatLateness(now.Sub(*it.Slot))
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", it.Name, slot, late, orDash(it.Reason), orDash(it.Policy))
	}
	_ = tw.Flush()
	return styleTable(buf.String(), "  ")
}

// formatLateness renders how far past its slot a due skill is, e.g. "<1m",
// "12m", "3h", "2h5m"; a copy of the CLI's helper so both tables read the same.
func formatLateness(d time.Duration) string {
	if d < time.Minute {
		return "<1m"
	}
	s := strings.TrimSuffix(d.Truncate(time.Minute).String(), "0s")
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// tableSkillW is the narrowest SKILL column of the /health, /skills, and /rank
// tables, and tableRest the columns the rest of a row takes: an 80-column
// overlay gets the 14-column floor, so one long name never widens every row
// past the screen, and a wider overlay gives the names the room it has.
const (
	tableSkillW = 14
	tableRest   = 66
)

// skillColW sizes the SKILL column for an overlay width columns wide: the
// longest name when it fits, else what is left after the other columns, never
// below tableSkillW. A name longer than the column is cut with an ellipsis.
func skillColW(names []string, width int) int {
	longest := 0
	for _, n := range names {
		longest = max(longest, len([]rune(n)))
	}
	return max(tableSkillW, min(longest, width-tableRest))
}

// renderHealth draws the health ranking the CLI's `health` prints (rank, skill,
// runs, ok, fail, avg score, last score, flags) as an aligned table. Unscored
// skills come last (health.Rank sorts them there) with "-" for rank and avg.
func renderHealth(rows []health.Row, width int) string {
	var b strings.Builder
	ranked, unscored := health.Split(rows)
	title := fmt.Sprintf("skill health  %d ranked", len(ranked))
	if len(unscored) > 0 {
		title += fmt.Sprintf(", %d unscored", len(unscored))
	}
	b.WriteString(titleStyle.Render(title))
	b.WriteByte('\n')
	if len(rows) == 0 {
		b.WriteString(dimStyle.Render("No completed runs yet."))
		return b.String()
	}
	var buf bytes.Buffer
	tw := tabwriter.NewWriter(&buf, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "RANK\tSKILL\tRUNS\tOK\tFAIL\tAVG\tLAST\tAVG $\tAVG TOK\tFLAGS")
	names := make([]string, len(rows))
	for i, r := range rows {
		names[i] = r.Skill
	}
	sw := skillColW(names, width)
	for _, r := range rows {
		avg := "-"
		if r.ScoredRuns > 0 {
			avg = fmt.Sprintf("%.1f", r.AvgScore)
		}
		last := "-"
		if r.LastScore > 0 {
			last = fmt.Sprintf("%d", r.LastScore)
		}
		cost, tok := "-", "-"
		if r.AvgCostUSD > 0 {
			cost = fmt.Sprintf("$%.4f", r.AvgCostUSD)
		}
		if r.AvgTokens > 0 {
			tok = usage.FormatTokens(r.AvgTokens)
		}
		// An unscored skill has no place in the score order: no rank number.
		rank := "-"
		if !r.Unscored && r.Rank > 0 {
			rank = fmt.Sprintf("%d", r.Rank)
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%d\t%s\t%s\t%s\t%s\t%s\n",
			rank, truncate(r.Skill, sw), r.Runs, r.Successes, r.Failures, avg, last, cost, tok, orDash(strings.Join(r.Flags, ",")))
	}
	_ = tw.Flush()
	b.WriteString(strings.Join(styleTable(buf.String(), ""), "\n"))
	return b.String()
}

// renderSkills draws the CLI's `skills` table (name, on, schedule, write scope,
// model, tools); a disabled skill's row is dimmed.
func renderSkills(list []*skill.Skill, width int) string {
	on := 0
	for _, s := range list {
		if s.Enabled {
			on++
		}
	}
	var b strings.Builder
	b.WriteString(titleStyle.Render(fmt.Sprintf("skills  %d/%d on", on, len(list))))
	b.WriteByte('\n')
	if len(list) == 0 {
		b.WriteString(dimStyle.Render("(no skills)"))
		return b.String()
	}
	var buf bytes.Buffer
	tw := tabwriter.NewWriter(&buf, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SKILL\tON\tSCHEDULE\tSCOPE\tMODEL\tTOOLS")
	names := make([]string, len(list))
	for i, s := range list {
		names[i] = s.Name
	}
	sw := skillColW(names, width)
	for _, s := range list {
		enabled := "no"
		if s.Enabled {
			enabled = "yes"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", truncate(s.Name, sw), enabled, orDash(s.Schedule),
			orDash(s.WriteScope), orDash(s.Model), orDash(strings.Join(s.Tools, ",")))
	}
	_ = tw.Flush()
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	for i, ln := range lines {
		switch {
		case i == 0:
			lines[i] = labelStyle.Render(ln)
		case !list[i-1].Enabled:
			lines[i] = dimStyle.Render(ln)
		default:
			lines[i] = inkStyle.Render(ln)
		}
	}
	b.WriteString(strings.Join(lines, "\n"))
	return b.String()
}

// styleTable splits tabwriter output into lines, the header in gold and each
// row in ink, each prefixed with indent.
func styleTable(raw, indent string) []string {
	lines := strings.Split(strings.TrimRight(raw, "\n"), "\n")
	for i, ln := range lines {
		if i == 0 {
			lines[i] = labelStyle.Render(indent + ln)
		} else {
			lines[i] = inkStyle.Render(indent + ln)
		}
	}
	return lines
}

// orDash shows "-" for an empty table cell so columns never collapse.
func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

// loadLogs is the TUI's `logs <id>`: a summary of the run record, its canonical
// result (rec.ResultPath, capped like the output viewer), and the tail of the
// raw omp transcript at .aeon/<id>/omp.jsonl. Pure reads only.
func loadLogs(cfg *config.File, id string) string {
	if cfg == nil {
		return errStyle.Render("no config")
	}
	rec, err := ledger.New(cfg.WorkspaceDir).Load(id)
	if err != nil {
		return errStyle.Render("load run " + id + ": " + err.Error())
	}
	var b strings.Builder
	line := func(label, value string) { b.WriteString(kv(label, value, rdLabelWidth) + "\n") }
	section := func(name string) { b.WriteString("\n" + titleStyle.Render(name) + "\n") }

	b.WriteString(titleStyle.Render(rec.ID) + "\n")
	line("status", ledger.DisplayStatus(rec))
	line("skill", rec.Skill)
	line("trigger", strings.TrimSpace(rec.TriggerKind+" "+rec.TriggerRef))
	line("model", rec.ActualModel)
	line("skill success", rdBoolStr(rec.SkillSuccess))
	line("scope ok", rdBoolStr(rec.ScopeOK))
	line("publish", rec.Publish)
	line("notify", rec.Notify)
	line("cost", fmt.Sprintf("$%.4f", rec.Usage.CostUSD))
	line("created at", rdTimeStr(rec.CreatedAt))
	line("completed at", rdTimePtrStr(rec.CompletedAt))
	if rec.Error != "" {
		b.WriteString(labelStyle.Render("error") + strings.Repeat(" ", rdLabelWidth-len("error")) + errStyle.Render(rec.Error) + "\n")
	}

	section("CANONICAL")
	if rec.ResultPath == "" {
		b.WriteString(dimStyle.Render("(no canonical result)") + "\n")
	} else {
		b.WriteString(readOutput(rec.ResultFile(cfg.WorkspaceDir)) + "\n")
	}

	section(fmt.Sprintf("OMP JSONL (last %d lines)", logsTailLines))
	raw := filepath.Join(cfg.WorkspaceDir, ".aeon", rec.ID, "omp.jsonl")
	tail, err := tailFile(raw, logsTailLines, logsTailBytes)
	switch {
	case err != nil && rec.ActionsRunID != 0:
		b.WriteString(dimStyle.Render("(this run ran on GitHub Actions; get its transcript with: aeon fetch " + rec.ID + ")"))
	case err != nil:
		b.WriteString(dimStyle.Render("(no omp transcript for this run)"))
	case strings.TrimSpace(tail) == "":
		b.WriteString(dimStyle.Render("(omp transcript is empty)"))
	default:
		b.WriteString(tail)
	}
	return b.String()
}

// tailFile returns the last n lines of path, reading at most maxBytes from the
// end so a large transcript is never loaded whole. A line cut by the byte window
// is dropped, and any single line over logsLineCap runes is clipped.
func tailFile(path string, n int, maxBytes int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	off := int64(0)
	if st.Size() > maxBytes {
		off = st.Size() - maxBytes
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if off > 0 && len(lines) > 1 {
		lines = lines[1:] // the window started mid-line
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	for i, ln := range lines {
		lines[i] = truncate(ln, logsLineCap)
	}
	return strings.Join(lines, "\n"), nil
}
