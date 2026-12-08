package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// openVarInput opens the one-line var prompt over the dashboard, armed to launch
// skill on submit. It is the skills-list / palette "input route" into the same
// run path as `/run <skill> <var>`: the operator types a topic/query, or submits
// empty to fall back to the per-skill config default (issue #166).
func (m model) openVarInput(skill string) (tea.Model, tea.Cmd) {
	ti := textinput.New()
	ti.Placeholder = "topic / query (empty = skill default)"
	ti.Focus()
	m.varInput = ti
	m.sizeInputs()
	m.varInputActive = true
	m.varInputSkill = skill
	return m, textinput.Blink
}

// updateVarInput handles keys while the var prompt is open: enter launches the
// skill with the typed var, esc cancels, ctrl+c quits (or interrupts a run), and
// everything else edits the field. A blank (whitespace-only) entry is treated as
// "no var given" so the run still uses the config default rather than clearing it.
func (m model) updateVarInput(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m.quitOrInterrupt()
	case "esc":
		m.varInputActive = false
		m.varInput.Blur()
		m.varInputSkill = ""
		m.status = "cancelled"
		m.statusErr = false
		return m, nil
	case "enter":
		v := m.varInput.Value()
		skill := m.varInputSkill
		m.varInputActive = false
		m.varInput.Blur()
		m.varInputSkill = ""
		return m.startOrQueueRun(runReq{skill: skill, varStr: v, varSet: strings.TrimSpace(v) != ""})
	}
	var cmd tea.Cmd
	m.varInput, cmd = m.varInput.Update(msg)
	return m, cmd
}

// viewVarInput renders the centered var prompt in the palette's gold-bordered
// modal style: a title naming the skill, the text field, and the key hint.
func (m model) viewVarInput(w, h int) string {
	boxW := modalBoxW(w)
	var b strings.Builder
	b.WriteString(sectionHeader("run "+m.varInputSkill, boxW, true))
	b.WriteByte('\n')
	b.WriteString(inkStyle.Render(fmt.Sprintf("Operator var for %q:", m.varInputSkill)))
	b.WriteString("\n\n")
	b.WriteString(m.varInput.View())
	b.WriteString("\n\n")
	b.WriteString(helpStyle.Render("enter run   esc cancel   ctrl+c quit"))
	box := focusedBorder.Width(boxW).Render(b.String())
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, box)
}
