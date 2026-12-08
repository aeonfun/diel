package tui

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/profile"
	"github.com/aeonfun/aeon-next/internal/retrieval"
	"github.com/aeonfun/aeon-next/internal/rise"
	"github.com/aeonfun/aeon-next/internal/runner"
)

// This file is the TUI face of the operator feedback loop, at parity with the
// CLI's choose / approve / reject / approvals / rank / profile / recall: the
// slash commands, the palette items, the confirm-gated actions, and the
// read-only overlays. The shared tables (slashCmds, execSlash, overlayLoader,
// runConfirmed, buildPalette, the palette enter handler) each carry a one-line
// hook into this file so the feature stays in one place.

// Runs-list markers for a run waiting on the operator: a choose-best awaiting a
// pick, or prepared work awaiting a go/no-go. One column, shown right after the
// status glyph so it survives truncation on a narrow panel.
const (
	markChoice   = "?"
	markApproval = "!"
)

// recallTopK is how many hits the /recall overlay shows, and profileLimit the
// default number of recent signals /profile lists (the CLI's --limit default).
const (
	recallTopK   = 10
	profileLimit = 20
)

// pendingMark returns the one-column marker for a runs-list row: markApproval
// when the run awaits a go/no-go, markChoice when it awaits a choose-best pick,
// else a blank so every row keeps the same column layout.
func pendingMark(r *ledger.Record) string {
	switch {
	case hasPendingApproval(r):
		return markApproval
	case isPendingChoice(r):
		return markChoice
	}
	return " "
}

func isPendingChoice(r *ledger.Record) bool {
	return r != nil && r.Choice == "pending"
}

func hasPendingApproval(r *ledger.Record) bool {
	return r != nil && r.Approval != nil && r.Approval.State == ledger.ApprovalPending
}

// countPendingApprovals counts the runs awaiting a go/no-go in an already-loaded
// ledger slice. It is the pure in-memory twin of runner.PendingApprovals, so the
// 2s poll gets the sidebar count without a second ledger scan.
func countPendingApprovals(recs []*ledger.Record) int {
	n := 0
	for _, r := range recs {
		if hasPendingApproval(r) {
			n++
		}
	}
	return n
}

// isPRApproval mirrors runner.Approve's test for an approval that acts on a PR:
// approve squash-merges it and reject closes it. Anything else is a held
// proposal the decision only records.
func isPRApproval(ap *ledger.Approval) bool {
	return ap != nil && ap.Kind == ledger.ApprovalProposal && strings.HasPrefix(ap.Ref, "http")
}

// approvePrompt is the confirm-modal question for an approve or reject: the
// skill, the approval's own prompt and ref, and what the decision will do to the
// PR when the ref is one. decision is "approve" or "reject".
func approvePrompt(r *ledger.Record, decision string) string {
	ap := r.Approval
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s run %s?", strings.ToUpper(decision[:1])+decision[1:], r.Skill, shortRunID(r.ID))
	// The approval's own question is the run's ("Merge the tuned prompt?"), so it
	// is quoted as such: under a reject it must not read as what the yes does.
	if p := strings.TrimSpace(ap.Prompt); p != "" {
		b.WriteString("\n\nThe run asks: " + p)
	}
	if ap.Ref != "" {
		b.WriteString("\nref: " + ap.Ref)
	}
	b.WriteString("\n\n")
	switch {
	case isPRApproval(ap) && decision == "approve":
		b.WriteString("This will merge the PR.")
	case isPRApproval(ap):
		b.WriteString("This will close the PR.")
	case decision == "approve":
		b.WriteString("This records the approval; the held proposal is applied manually.")
	default:
		b.WriteString("This records the rejection.")
	}
	return b.String()
}

// choosePrompt is the confirm-modal question for a choose-best pick: the skill,
// the run's short id, and what the pick does to output/<skill>/latest.md.
func choosePrompt(r *ledger.Record, pick string) string {
	latest := "output/" + r.Skill + "/latest.md"
	label, effect := "neither", "It deletes "+latest+"."
	if pick == "a" || pick == "b" {
		label = strings.ToUpper(pick)
		effect = fmt.Sprintf("Variant %s becomes %s (overwriting it).", label, latest)
	}
	return fmt.Sprintf("Choose %s on %s run %s? %s The pick is committed and pushed.",
		label, r.Skill, shortRunID(r.ID), effect)
}

// execFeedbackSlash runs the feedback slash commands routed here from execSlash:
// /choose, /approve, /reject, /approvals, /rank, /profile, /recall. The command
// echo and input reset already happened in execSlash; a usage error prints into
// the transcript and persists it the same way execSlash's own fallthrough does.
func (m model) execFeedbackSlash(line, name string, fields []string) (tea.Model, tea.Cmd) {
	fail := func(msg string) (tea.Model, tea.Cmd) {
		m.logErr(msg)
		m.refreshChatVP()
		m.persistChat()
		return m, nil
	}
	switch name {
	case "/choose":
		pick := ""
		if len(fields) >= 2 {
			switch strings.ToLower(fields[1]) {
			case "a", "b", "neither":
				pick = strings.ToLower(fields[1])
			}
		}
		if pick == "" {
			return fail("usage: /choose <a|b|neither> [id]")
		}
		// An explicit id (third field) targets any run; otherwise the only run
		// awaiting a pick.
		r, err := m.chatRun(fields, 2, isPendingChoice, "awaiting a pick")
		if err != nil {
			return fail(err.Error())
		}
		if !isPendingChoice(r) {
			return fail(fmt.Sprintf("run %s (%s) is not a choose-best awaiting a pick", shortRunID(r.ID), r.Skill))
		}
		m.refreshChatVP()
		// Every pick waits for a yes: a and b overwrite output/<skill>/latest.md and
		// neither deletes it, and all three commit and push.
		return m.askConfirm("choose-"+pick, r.ID, choosePrompt(r, pick))
	case "/approve", "/reject":
		decision := strings.TrimPrefix(name, "/")
		r, err := m.chatRun(fields, 1, hasPendingApproval, "awaiting approval")
		if err != nil {
			return fail(err.Error())
		}
		if !hasPendingApproval(r) {
			return fail(fmt.Sprintf("run %s (%s) has no pending approval", shortRunID(r.ID), r.Skill))
		}
		// Always confirmed: approve can merge a PR and reject can close one.
		m.refreshChatVP()
		return m.askConfirm(decision, r.ID, approvePrompt(r, decision))
	case "/approvals":
		switch {
		case len(fields) == 1:
			return m.openOverlay(overlayApprovals, "approvals - pending", "")
		case len(fields) == 2 && strings.ToLower(fields[1]) == "poll":
			m.inflight++
			m.refreshChatVP()
			return m, tea.Batch(approvalsPollCmd(m.cfg), m.spinner.Tick)
		}
		return fail("usage: /approvals [poll]")
	case "/rank":
		arg := ""
		if len(fields) >= 2 {
			if n, err := strconv.Atoi(fields[1]); err != nil || n <= 0 {
				return fail("usage: /rank [N] (N a positive integer)")
			}
			arg = fields[1]
		}
		return m.openOverlay(overlayRank, "rank - RISE candidates", arg)
	case "/profile":
		arg := ""
		if len(fields) >= 2 {
			if n, err := strconv.Atoi(fields[1]); err != nil || n <= 0 {
				return fail("usage: /profile [N] (N a positive integer)")
			}
			arg = fields[1]
		}
		return m.openOverlay(overlayProfile, "profile - operator signals", arg)
	case "/recall":
		q := strings.TrimSpace(rawAfter(line, 1))
		if q == "" {
			return fail("usage: /recall <query>")
		}
		return m.openOverlay(overlayRecall, "recall - "+q, q)
	}
	return fail("unknown command " + name + " - type /help")
}

// feedbackSuggestions is the argument autocomplete for the feedback commands:
// the a|b|neither pick after "/choose ", then pending-choice run handles; and
// pending-approval run handles after "/approve " and "/reject ". ok is false
// when v is not one of these commands, so chatSuggestions carries on.
func (m model) feedbackSuggestions(v string) ([]suggestion, bool) {
	if strings.HasPrefix(v, "/choose ") {
		rest := strings.TrimPrefix(v, "/choose ")
		var out []suggestion
		if !strings.Contains(rest, " ") {
			for _, opt := range []string{"a", "b", "neither"} {
				if strings.HasPrefix(opt, strings.ToLower(rest)) {
					out = append(out, suggestion{insert: "/choose " + opt, label: opt, desc: "pick"})
				}
			}
			return out, true
		}
		pick, arg, _ := strings.Cut(rest, " ")
		arg = strings.ToLower(strings.TrimSpace(arg))
		for _, r := range m.snap.runs {
			id := shortRunID(r.ID)
			if isPendingChoice(r) && (arg == "" || strings.HasPrefix(strings.ToLower(id), arg)) {
				out = append(out, suggestion{insert: "/choose " + pick + " " + id, label: id + "  " + r.Skill, desc: "pending pick"})
			}
		}
		return out, true
	}
	for _, prefix := range []string{"/approve ", "/reject "} {
		if strings.HasPrefix(v, prefix) {
			arg := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(v, prefix)))
			var out []suggestion
			for _, r := range m.snap.runs {
				id := shortRunID(r.ID)
				if hasPendingApproval(r) && (arg == "" || strings.HasPrefix(strings.ToLower(id), arg)) {
					out = append(out, suggestion{insert: prefix + id, label: id + "  " + r.Skill, desc: "pending approval"})
				}
			}
			return out, true
		}
	}
	return nil, false
}

// feedbackPalette is the palette items for the selected run while the runs list
// has focus: choose A / B / neither when it awaits a choose-best pick, approve /
// reject when it awaits a go/no-go. Empty otherwise, so the palette only offers
// what applies.
func (m *model) feedbackPalette() []paletteItem {
	if m.focus != focusRuns {
		return nil
	}
	r := m.selectedRun()
	var items []paletteItem
	if isPendingChoice(r) {
		items = append(items,
			paletteItem{label: "choose A on " + r.Skill + " (" + shortRunID(r.ID) + ")", kind: "choose-a", arg: r.ID},
			paletteItem{label: "choose B on " + r.Skill + " (" + shortRunID(r.ID) + ")", kind: "choose-b", arg: r.ID},
			paletteItem{label: "choose neither on " + r.Skill + " (" + shortRunID(r.ID) + ")", kind: "choose-neither", arg: r.ID},
		)
	}
	if hasPendingApproval(r) {
		items = append(items,
			paletteItem{label: "approve " + r.Skill + " (" + shortRunID(r.ID) + ")", kind: "approve", arg: r.ID},
			paletteItem{label: "reject " + r.Skill + " (" + shortRunID(r.ID) + ")", kind: "reject", arg: r.ID},
		)
	}
	return items
}

// feedbackPaletteSelect handles the feedback palette items, all of which confirm
// before they fire (choose A / B / neither, approve, reject), by opening the
// confirm modal. ok is false for every other kind so the palette's own dispatch
// carries on.
func (m model) feedbackPaletteSelect(it paletteItem) (tea.Model, tea.Cmd, bool) {
	switch it.kind {
	case "choose-a", "choose-b", "choose-neither", "approve", "reject":
	default:
		return m, nil, false
	}
	r := m.runRef(it.arg)
	if r == nil {
		m.status = "no such run"
		m.statusErr = true
		return m, nil, true
	}
	if pick, ok := strings.CutPrefix(it.kind, "choose-"); ok {
		if !isPendingChoice(r) {
			m.status = "run " + shortRunID(r.ID) + " is not awaiting a pick"
			m.statusErr = true
			return m, nil, true
		}
		next, cmd := m.askConfirm(it.kind, r.ID, choosePrompt(r, pick))
		return next, cmd, true
	}
	if !hasPendingApproval(r) {
		m.status = "run " + shortRunID(r.ID) + " has no pending approval"
		m.statusErr = true
		return m, nil, true
	}
	next, cmd := m.askConfirm(it.kind, r.ID, approvePrompt(r, it.kind))
	return next, cmd, true
}

// runFeedbackConfirmed fires a confirmed feedback action with the standard async
// idiom. kind is the confirm kind (choose-a, choose-b, choose-neither, approve,
// reject), arg the run id.
func (m model) runFeedbackConfirmed(kind, arg string) (tea.Model, tea.Cmd) {
	m.inflight++
	m.status = ""
	if pick, ok := strings.CutPrefix(kind, "choose-"); ok {
		return m, tea.Batch(chooseCmd(m.cfg, arg, pick), m.spinner.Tick)
	}
	return m, tea.Batch(approveCmd(m.cfg, arg, kind), m.spinner.Tick)
}

// chooseCmd records a choose-best pick (a, b, or neither) on a pending run and
// commits + pushes it like a reaction.
func chooseCmd(cfg *config.File, runID, pick string) tea.Cmd {
	return chooseWith(cfg, runID, pick, gitpub.Git{})
}

// chooseWith is chooseCmd with the publisher injected, so a test can drive the
// real runner.Choose path without committing or pushing. It holds the run lock:
// a live run would revert the ledger edit and the promoted latest.md.
func chooseWith(cfg *config.File, runID, pick string, git gitpub.Publisher) tea.Cmd {
	if runID == "" {
		return func() tea.Msg { return actionMsg{status: "choose: no run selected", isErr: true} }
	}
	return lockedCfg(cfg, func() tea.Msg {
		rec, err := runner.Choose(cfg, runID, pick, git, false)
		if err != nil {
			return actionMsg{status: "choose: " + err.Error(), isErr: true}
		}
		return actionMsg{status: fmt.Sprintf("chose %s on %s", pick, shortRunID(rec.ID))}
	})
}

// approveCmd records an approve or reject on a pending approval: approve merges a
// proposal PR, reject closes it, and the ledger record is committed + pushed.
func approveCmd(cfg *config.File, runID, decision string) tea.Cmd {
	return approveWith(cfg, runID, decision, gitpub.Git{}, gitpub.Git{})
}

// approveWith is approveCmd with the merger and publisher injected, so a test can
// drive the real runner.Approve path without touching GitHub or git. It holds
// the run lock: a live run would revert the ledger edit after the PR was already
// merged or closed, flipping the approval back to pending.
func approveWith(cfg *config.File, runID, decision string, merger gitpub.Merger, git gitpub.Publisher) tea.Cmd {
	if runID == "" {
		return func() tea.Msg { return actionMsg{status: decision + ": no run selected", isErr: true} }
	}
	return lockedCfg(cfg, func() tea.Msg {
		rec, err := runner.Approve(cfg, runID, decision, "", time.Now(), merger, git, false)
		if err != nil {
			return actionMsg{status: decision + ": " + err.Error(), isErr: true}
		}
		status := fmt.Sprintf("%s %s", rec.Approval.State, shortRunID(rec.ID))
		if rec.Approval.Detail != "" {
			status += " - " + rec.Approval.Detail
		}
		return actionMsg{status: status}
	})
}

// feedbackLoader returns the read-only loader for a feedback overlay, or nil when
// which is not one, so overlayLoader can fall through to it.
func feedbackLoader(cfg *config.File, which overlay, arg string, width int) func() string {
	switch which {
	case overlayApprovals:
		return func() string { return loadApprovals(cfg) }
	case overlayRank:
		return func() string { return loadRank(cfg, arg, width) }
	case overlayProfile:
		return func() string { return loadProfile(cfg, arg) }
	case overlayRecall:
		return func() string { return loadRecall(cfg, arg) }
	}
	return nil
}

// approvalSection renders the run-detail APPROVAL section in loadRunDetail's
// kv layout, or "" when the run carries no approval.
func approvalSection(ap *ledger.Approval) string {
	if ap == nil {
		return ""
	}
	var b strings.Builder
	line := func(label, value string) { b.WriteString(kv(label, value, rdLabelWidth) + "\n") }
	b.WriteString("\n" + titleStyle.Render("APPROVAL") + "\n")
	line("state", ap.State)
	line("kind", ap.Kind)
	line("ref", ap.Ref)
	line("prompt", ap.Prompt)
	line("detail", ap.Detail)
	line("operator", ap.Operator)
	line("at", rdTimeStr(ap.At))
	return b.String()
}

// loadApprovals lists the runs awaiting a go/no-go, newest first: short id and
// skill, then the approval's prompt and ref. A pure ledger read.
func loadApprovals(cfg *config.File) string {
	if cfg == nil {
		return errStyle.Render("no config")
	}
	recs, err := runner.PendingApprovals(cfg)
	if err != nil {
		return errStyle.Render("list approvals: " + err.Error())
	}
	var b strings.Builder
	b.WriteString(titleStyle.Render(fmt.Sprintf("%d pending", len(recs))))
	if len(recs) == 0 {
		b.WriteString("\n" + dimStyle.Render("(nothing awaiting a decision)"))
		return b.String()
	}
	for _, r := range recs {
		b.WriteString("\n\n" + labelStyle.Render(shortRunID(r.ID)+"  "+r.Skill))
		b.WriteString("\n" + kv("prompt", r.Approval.Prompt, 8))
		b.WriteString("\n" + kv("ref", r.Approval.Ref, 8))
	}
	b.WriteString("\n\n" + dimStyle.Render("/approve <id> or /reject <id> to decide"))
	return b.String()
}

// loadRank renders the RISE-ranked candidates like the CLI's rank: impact n/10,
// RISE total, skill, title, and the operator var when one is set. arg is the
// optional top-N limit ("" for all). A pure read of memory/candidates/.
func loadRank(cfg *config.File, arg string, width int) string {
	if cfg == nil {
		return errStyle.Render("no config")
	}
	n, _ := strconv.Atoi(arg)
	cands, err := rise.Load(cfg.WorkspaceDir)
	if err != nil {
		return errStyle.Render("load candidates: " + err.Error())
	}
	if len(cands) == 0 {
		return dimStyle.Render("no candidates in " + rise.CandidatesDir(cfg.WorkspaceDir))
	}
	cands = rise.Top(cands, n)
	names := make([]string, len(cands))
	for i, c := range cands {
		names[i] = c.Skill
	}
	sw := skillColW(names, width)
	var b strings.Builder
	b.WriteString(labelStyle.Render(fmt.Sprintf("%-7s %-5s %-*s %s", "IMPACT", "RISE", sw, "SKILL", "TITLE")))
	for _, c := range cands {
		skillName := c.Skill
		if skillName == "" {
			skillName = "-"
		}
		// hangMark: a long title wraps under the TITLE column, not column 0.
		row := fmt.Sprintf("%-7s %-5d %-*s %s%s", fmt.Sprintf("%d/10", c.Score.ImpactPoints()), c.Score.Total(), sw, truncate(skillName, sw), hangMark, c.Title)
		b.WriteString("\n" + inkStyle.Render(row))
		if c.Var != "" {
			b.WriteString(dimStyle.Render("  var: " + c.Var))
		}
	}
	return b.String()
}

// loadProfile renders the operator's reaction/approval history summary, the same
// text as the CLI's profile. arg is the optional recent-signal limit.
func loadProfile(cfg *config.File, arg string) string {
	if cfg == nil {
		return errStyle.Render("no config")
	}
	limit := profileLimit
	if n, err := strconv.Atoi(arg); err == nil && n > 0 {
		limit = n
	}
	recs, err := ledger.New(cfg.WorkspaceDir).List()
	if err != nil {
		return errStyle.Render("list runs: " + err.Error())
	}
	var lines []string
	for _, ln := range strings.Split(strings.TrimRight(profile.Summarize(recs, limit).Text(), "\n"), "\n") {
		lines = append(lines, inkStyle.Render(ln))
	}
	return strings.Join(lines, "\n")
}

// loadRecall builds the workspace's keyword index (memory/, skills/, soul/, the
// root contract files) and renders the top hits for query: score and title, then
// the workspace-relative path and a snippet. The index build is the slow part and
// runs here, on the overlay goroutine, never on the UI one.
func loadRecall(cfg *config.File, query string) string {
	if cfg == nil {
		return errStyle.Render("no config")
	}
	ws := cfg.WorkspaceDir
	idx, err := retrieval.Index(retrieval.DefaultRoots(ws)...)
	if err != nil {
		return errStyle.Render("index: " + err.Error())
	}
	hits := idx.Search(query, recallTopK)
	if len(hits) == 0 {
		return dimStyle.Render(fmt.Sprintf("no matches for %q across %d indexed docs", query, idx.Len()))
	}
	var b strings.Builder
	for i, h := range hits {
		rel := h.Path
		if r, err := filepath.Rel(ws, h.Path); err == nil {
			rel = r
		}
		if i > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(labelStyle.Render(fmt.Sprintf("%.2f", h.Score)) + "  " + hangMark + titleStyle.Render(h.Title))
		b.WriteString("\n" + dimStyle.Render("      "+rel))
		b.WriteString("\n" + inkStyle.Render("      "+h.Snippet))
	}
	return b.String()
}
