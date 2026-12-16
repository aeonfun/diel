package tui

import (
	"context"
	"fmt"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// runReq is a single manual run and everything that must travel with it through
// the queue: the skill, whether the operator already confirmed a critical run,
// and an explicit operator var (a topic/query typed into /run or a bare
// /<skill>). varSet distinguishes a supplied var from "none given", so a run
// with no var still falls back to the per-skill config default in runner.Run
// (issue #166) rather than clearing it. Carrying these as a unit is why the
// queue holds runReq, not a bare name: a double-enter dedupes and a lock-race
// requeue preserves both the confirmation and the var instead of dropping them.
type runReq struct {
	skill   string
	confirm bool
	varStr  string
	varSet  bool
	// Per-run flags from /run (runs_extra.go) and the /run-due-skills marker;
	// runOptions maps them onto runner.Options.
	noGit     bool
	model     string
	noScore   bool
	noNotify  bool
	timeout   time.Duration
	scheduled bool
	// resume is the run id /resume restarts from its checkpoint (runner.Resume)
	// instead of a fresh run; force is its --force.
	resume string
	force  bool
}

// dispatchRun is the actual launch shared by every manual-run entry point: it
// opens the cancelable run context, tracks it as the in-flight run, opens the
// live console over the dashboard, and returns the run + spinner + console-tick
// batch. runCancel is the in-flight indicator, so the pump treats a model with
// it set as busy.
func (m model) dispatchRun(req runReq) (model, tea.Cmd) {
	m.status = ""
	return m.launchRun(req, true)
}

// launchRun starts req; withConsole opens the live console bound to the new
// run. It leaves the footer status alone, so a pumped launch does not wipe the
// notice (a run's completion line) that freed the lock for it.
func (m model) launchRun(req runReq, withConsole bool) (model, tea.Cmd) {
	ctx, cancel := context.WithCancel(context.Background())
	m.runCancel = cancel
	m.inflight++
	cmds := []tea.Cmd{settling(runSkillCmd(ctx, m.cfg, req)), m.spinner.Tick}
	if withConsole {
		mc, ctick := m.openLiveConsole(req.skill)
		m = mc.(model)
		cmds = append(cmds, ctick)
	}
	return m, tea.Batch(cmds...)
}

// onPlainDashboard reports that nothing is drawn over the dashboard/chat - no
// console, output viewer, palette, overlay, modal, wizard, or splash - so an
// auto-started run may open its console without covering what the operator
// is looking at.
func (m model) onPlainDashboard() bool {
	return !m.consoleActive && !m.outputOpen && !m.paletteOpen && m.activeOverlay == overlayNone &&
		!m.confirmActive && !m.varInputActive && !m.tokenPasteActive && !m.wizardActive && !m.splashActive
}

// startOrQueueRun is the entry point for a manual run. A critical skill first
// routes through the confirm modal (the runner skips an unconfirmed critical
// run, so the dashboard could otherwise never launch one - issue #168); the
// pending request is stashed and the confirmed relaunch comes back through here
// with confirm=true, skipping the gate. With a run already in flight (runCancel
// set) it enqueues the request - deduped by skill, so a double-enter does not
// stack it twice, carrying the confirmation and var with it - and reports how
// many runs are ahead; otherwise it dispatches right away. The pump auto-starts
// a queued run once the lock frees.
func (m model) startOrQueueRun(req runReq) (tea.Model, tea.Cmd) {
	// A disabled skill is off on purpose, so a manual launch from any surface (a
	// stray enter, /run, a bare /<skill>) asks first; the same yes also grants a
	// critical skill's confirmation.
	if !req.confirm && req.resume == "" && m.isDisabledSkill(req.skill) {
		m.pendingRun = req
		return m.askConfirm("run", req.skill, disabledRunPrompt(req.skill, m.isCriticalSkill(req.skill)))
	}
	if !req.confirm && m.isCriticalSkill(req.skill) {
		m.pendingRun = req
		return m.askConfirm("run", req.skill, fmt.Sprintf("Run critical skill %q? It is marked risk = critical.", req.skill))
	}
	if m.runCancel != nil {
		if q, ok := m.queuedReq(req.skill); ok {
			// Deduped, but never silently: say so, and when this request's flags or
			// var differ, that the queued one keeps its own.
			m.status = req.skill + " already queued"
			if !sameRunFlags(q, req) {
				m.status += " - the queued run keeps its flags and var"
			}
			m.statusErr = false
			return m, nil
		}
		m.runQueue = append(m.runQueue, req)
		// ahead = the running skill plus anything already queued before this one.
		m.status = fmt.Sprintf("queued %s (%d ahead)", req.skill, len(m.runQueue))
		m.statusErr = false
		return m, nil
	}
	mm, cmd := m.dispatchRun(req)
	return mm, cmd
}

// isCriticalSkill reports whether a skill resolves to risk = critical, mirroring
// the runner's `sk.Risk == "critical"` confirm gate. It loads the skill the same
// way a run does; an unresolvable skill (or nil config) is treated as non-critical
// and left to the runner, which surfaces the real load error.
func (m model) isCriticalSkill(name string) bool {
	sk, err := skResolve(m.cfg, name)
	return err == nil && sk.Risk == "critical"
}

// isDisabledSkill reports whether skill is in the roster and switched off.
func (m model) isDisabledSkill(name string) bool {
	s := m.skillByName(name)
	return s != nil && !s.Enabled
}

// pumpQueue starts the next queued run when the lock is free (runCancel nil).
// dispatchRun sets runCancel, so a second pump in the same Update cycle is a
// no-op; it is also a no-op when nothing is queued or a run is in flight, and
// while a quit is pending: the interrupted run settling clears runCancel, but
// the dashboard is on its way out and must not start the next queued run.
func (m model) pumpQueue() (model, tea.Cmd) {
	if m.quitting || m.runCancel != nil || len(m.runQueue) == 0 {
		return m, nil
	}
	head := m.runQueue[0]
	m.runQueue = m.runQueue[1:]
	// A queued run starts on its own, maybe minutes after it was asked for: open
	// its console only when that covers nothing, else leave a note so the
	// operator's open overlay or viewer is not yanked away.
	if m.onPlainDashboard() {
		return m.launchRun(head, true)
	}
	m, cmd := m.launchRun(head, false)
	note := "started " + head.skill + " - L to watch"
	if m.status == "" || m.status == statusUnset {
		m.status, m.statusErr = note, false
	}
	m.noteStatus(note, false)
	return m, cmd
}

// queued reports whether skill is already waiting in the run queue, so a repeat
// launch of the same skill does not stack duplicate entries.
func (m model) queued(skill string) bool {
	_, ok := m.queuedReq(skill)
	return ok
}

// queuedReq returns the queued request for skill, if any.
func (m model) queuedReq(skill string) (runReq, bool) {
	for _, q := range m.runQueue {
		if q.skill == skill {
			return q, true
		}
	}
	return runReq{}, false
}

// sameRunFlags reports whether two requests for the same skill would run the
// same way: identical per-run flags, var, and trigger. The confirmation is left
// out, since a granted confirm does not change what the run does.
func sameRunFlags(a, b runReq) bool {
	return a.noGit == b.noGit && a.noScore == b.noScore && a.noNotify == b.noNotify &&
		a.timeout == b.timeout && a.scheduled == b.scheduled &&
		a.varSet == b.varSet && a.varStr == b.varStr &&
		a.resume == b.resume && a.force == b.force
}
