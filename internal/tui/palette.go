package tui

import (
	"context"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// paletteItem is one command in the ctrl+p palette. kind + arg tell dispatch
// which async cmd to fire; label is what the user sees and filters against.
type paletteItem struct {
	label string
	kind  string // run | run-var | enable | disable | setup | reconcile | retry-outbox | watchdog | sync | token | omp-setup | react-up | react-down
	arg   string // skill name for run
}

// buildPalette assembles the command list from the current snapshot: one "run"
// per enabled skill, then the workspace-wide actions, then react on the selected
// run. Rebuilt each time the palette opens so it reflects live state.
func (m *model) buildPalette() []paletteItem {
	var items []paletteItem
	for _, s := range m.snap.skills {
		if s.Enabled {
			items = append(items,
				paletteItem{label: "run " + s.Name, kind: "run", arg: s.Name},
				paletteItem{label: "run " + s.Name + " with var...", kind: "run-var", arg: s.Name},
			)
		}
	}
	if s := m.selectedSkill(); s != nil {
		if s.Enabled {
			items = append(items, paletteItem{label: "disable " + s.Name, kind: "disable", arg: s.Name})
		} else {
			items = append(items, paletteItem{label: "enable " + s.Name, kind: "enable", arg: s.Name})
		}
	}
	items = append(items, m.runsPaletteItems()...)
	items = append(items,
		paletteItem{label: "setup (re-run onboarding wizard)", kind: "setup"},
		paletteItem{label: "reconcile (fix stuck/partial, retry outbox)", kind: "reconcile"},
		paletteItem{label: "retry outbox (requeue dead letters)", kind: "retry-outbox"},
		paletteItem{label: "watchdog (reclaim a wedged run)", kind: "watchdog"},
		paletteItem{label: "sync (pull from origin, then push the workspace)", kind: "sync"},
		paletteItem{label: "token (push a subscription token to CI)", kind: "token"},
		// Always offered: whether the pin matches needs `omp --version`, which must
		// not run on the snapshot poll. A matching omp makes it a no-op.
		paletteItem{label: "omp setup (fetch pinned build)", kind: "omp-setup"},
	)
	items = append(items, m.opsPaletteItems()...)
	items = append(items, m.packPaletteItems()...)
	items = append(items, m.parityPaletteItems()...)
	// Run actions only target a run the operator can see selected: the runs-list
	// cursor is drawn only while that list has focus.
	if r := m.selectedRun(); r != nil && m.focus == focusRuns {
		items = append(items,
			paletteItem{label: "react up on " + r.Skill + " (" + shortRunID(r.ID) + ")", kind: "react-up", arg: r.ID},
			paletteItem{label: "react down on " + r.Skill + " (" + shortRunID(r.ID) + ")", kind: "react-down", arg: r.ID},
		)
	}
	items = append(items, m.feedbackPalette()...)
	return items
}

// filteredPalette returns the palette items whose label contains the current
// filter text (case-insensitive). Labels that START with the filter rank first,
// then the other substring matches, each group in palette order, so typing
// "retry outbox" selects "retry outbox ..." rather than a label that merely
// mentions it ("reconcile (... retry outbox)"). An empty filter shows everything.
func (m *model) filteredPalette() []paletteItem {
	q := strings.ToLower(strings.TrimSpace(m.paletteInput.Value()))
	if q == "" {
		return m.paletteItems
	}
	var prefix, inner []paletteItem
	for _, it := range m.paletteItems {
		label := strings.ToLower(it.label)
		switch {
		case strings.HasPrefix(label, q):
			prefix = append(prefix, it)
		case strings.Contains(label, q):
			inner = append(inner, it)
		}
	}
	return append(prefix, inner...)
}

// dispatchPalette maps the chosen item to its async command. ctx cancels a skill
// run when the operator quits mid-run; the other actions settle quickly and manage
// their own context internally.
func (m *model) dispatchPalette(ctx context.Context, it paletteItem) tea.Cmd {
	switch it.kind {
	// "run" is handled before dispatchPalette is reached (app.go routes it through
	// startOrQueueRun, which applies the critical-skill confirm gate - issue #168),
	// so it never lands here and must not dispatch an unconfirmed run of its own.
	// reconcile, watchdog, sync, enable, and disable likewise never land here:
	// paletteGuarded (runs_extra.go) sends them through the y/n confirm first, and
	// choose A / B / neither, approve, and reject confirm via feedbackPaletteSelect.
	case "retry-outbox":
		return retryOutboxCmd(m.cfg)
	case "cu-stop":
		return computeStopCmd(m.cfg)
	case "react-up":
		return reactCmd(m.cfg, it.arg, "up")
	case "react-down":
		return reactCmd(m.cfg, it.arg, "down")
	}
	return nil
}

// viewPalette renders the centered modal: a filter input over the matching
// commands, styled with the gold focus border.
func (m *model) viewPalette(width, height int) string {
	boxW := modalBoxW(width)
	items := m.filteredPalette()
	var b strings.Builder
	b.WriteString(sectionHeader("commands", boxW, true))
	b.WriteByte('\n')
	b.WriteString(m.paletteInput.View())
	b.WriteByte('\n')
	maxRows := height / 2
	if maxRows < 3 {
		maxRows = 3
	}
	if len(items) == 0 {
		b.WriteString(dimStyle.Render("  no match"))
	}
	// Scroll the visible window so the selection stays on screen; a fixed window
	// anchored at 0 would let the cursor walk off the bottom and lose its marker.
	off := windowOffset(m.paletteCursor, maxRows)
	end := off + maxRows
	if end > len(items) {
		end = len(items)
	}
	for i := off; i < end; i++ {
		it := items[i]
		// Every row is clipped to the box, not just the selected one: an unclipped
		// long label wraps inside the border and breaks the list into ragged rows.
		line := truncate("  "+it.label, boxW)
		if i == m.paletteCursor {
			b.WriteString(selStyle.Width(boxW).Render(line))
		} else {
			b.WriteString(inkStyle.Render(line))
		}
		b.WriteByte('\n')
	}
	if end < len(items) {
		b.WriteString(dimStyle.Render("  ..."))
		b.WriteByte('\n')
	}
	b.WriteString(helpStyle.Render("\n↑↓ move  ⏎ select  esc cancel"))
	box := focusedBorder.Width(boxW).Render(b.String())
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box)
}
