package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// askConfirm opens the y/n confirm modal over the dashboard, arming it with the
// action to fire once the operator says yes. kind + arg are what runConfirmed
// dispatches; prompt is the question shown in the modal.
func (m model) askConfirm(kind, arg, prompt string) (tea.Model, tea.Cmd) {
	if mm, busy := m.refuseBusyConfirm(kind); busy {
		return mm, nil
	}
	m.confirmActive = true
	m.confirmKind = kind
	m.confirmArg = arg
	m.confirmPrompt = prompt
	return m, nil
}

// updateConfirm handles keys while the confirm modal is open: y/enter fires the
// armed action, n/esc cancels it with a status line, ctrl+c quits (or interrupts
// a run), and any other key is swallowed so the modal keeps the operator's focus.
func (m model) updateConfirm(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m.quitOrInterrupt()
	case "y", "enter":
		return m.runConfirmed()
	case "n", "esc":
		if m.confirmKind == "chat-apply" {
			m.chatPending = nil
			m.chatLog = append(m.chatLog, dimStyle.Render("settings: diel.toml change discarded; the file is unchanged"))
			m.refreshChatVP()
		}
		m.confirmActive = false
		m.confirmKind = ""
		m.confirmArg = ""
		m.confirmPrompt = ""
		m.pendingRun = runReq{}
		m.status = "cancelled"
		m.statusErr = false
		return m, nil
	}
	return m, nil
}

// runConfirmed dispatches the armed action with the standard async idiom. It reads
// the kind/arg into locals and clears the modal state first, so the confirm closes
// as the action fires and the captured intent survives the reset.
func (m model) runConfirmed() (tea.Model, tea.Cmd) {
	kind, arg := m.confirmKind, m.confirmArg
	m.confirmActive = false
	m.confirmKind = ""
	m.confirmArg = ""
	m.confirmPrompt = ""
	switch kind {
	case "chat-apply":
		p := m.chatPending
		m.chatPending = nil
		if p == nil || m.chatSession == nil {
			return m, nil
		}
		m.inflight++
		m.status = ""
		return m, tea.Batch(chatApplyCmd(m.cfg, m.chatSession, p), m.spinner.Tick)
	case "run":
		// The operator confirmed a critical skill: relaunch the stashed request
		// (which carries any operator var) through the shared start-or-queue path
		// with the confirmation granted, so it dispatches (or queues, still
		// confirmed) instead of re-prompting (issue #168).
		req := m.pendingRun
		req.confirm = true
		m.pendingRun = runReq{}
		return m.startOrQueueRun(req)
	case "enable", "disable":
		m.inflight++
		m.status = ""
		return m, tea.Batch(toggleSkillCmd(m.cfg, arg, kind), m.spinner.Tick)
	case "watchdog":
		m.inflight++
		m.status = ""
		return m, tea.Batch(watchdogCmd(m.cfg), m.spinner.Tick)
	case "sync":
		m.inflight++
		m.status = ""
		return m, tea.Batch(syncCmd(m.cfg), m.spinner.Tick)
	case "omp-setup":
		m.inflight++
		m.status = ""
		return m, tea.Batch(ompSetupCmd(m.cfg), m.spinner.Tick)
	case "choose-a", "choose-b", "choose-neither", "approve", "reject":
		return m.runFeedbackConfirmed(kind, arg)
	case "tick", "cu-resume", "intent-drop", "source-set", "source-clear":
		return m.runOpsConfirmed(kind, arg) // ops_extra.go
	case "pack-install", "pack-remove", "pack-verify":
		return m.runPackConfirmed(kind, arg)
	case "outbound-approve", "outbound-reject", "update-apply", "pack-update", "scheduler-tick", "fetch-unpublished", "update-continue", "update-abort", "update-rollback", "langfuse-sync", "daemon-install", "daemon-uninstall":
		return m.runParityConfirmed(kind, arg) // cliparity.go
	case "token-mint":
		return m.runTokenMintConfirmed(arg) // authtoken.go
	case "reconcile":
		// A tracked op like a run or a tick, so the pump waits on it (data.go).
		return m.startReconcile()
	case "run-due-skills":
		// arg is the due list the prompt showed, space-joined.
		return m.enqueueDue(strings.Fields(arg))
	}
	return m, nil
}

// viewConfirm renders the centered confirm modal in the palette's gold-bordered
// style: a title, the wrapped prompt, and the y/n hint.
func (m model) viewConfirm(w, h int) string {
	boxW := modalBoxW(w)
	var b strings.Builder
	b.WriteString(sectionHeader("confirm", boxW, true))
	b.WriteByte('\n')
	b.WriteString(inkStyle.Render(m.confirmPrompt))
	b.WriteString("\n\n")
	b.WriteString(helpStyle.Render("y/enter confirm   n/esc cancel"))
	box := focusedBorder.Width(boxW).Render(b.String())
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, box)
}
