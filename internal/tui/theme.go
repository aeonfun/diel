package tui

import (
	"math"
	"strings"

	"github.com/charmbracelet/lipgloss"
	colorful "github.com/lucasb-eyer/go-colorful"
)

// The Diel palette: a warm brand ramp from red-orange (#D45349) down to
// black, with gold (#DEA73C) as the single accent. Status is on-brand too - gold
// reads as good, red as bad, dim gray as inert - so nothing green or blue ever
// breaks the ramp. The *structure* is copied from Charm's Crush - a `title ────`
// rule on every section, a full-width solid-accent selected row, a bottom status
// bar with a mode badge, a `╱`-diagonal logo strip, and Crush's icon set - with
// only the hues swapped for the warm brand.
const (
	brandRed  = "#D45349" // primary; logo tail, failures, focused error text
	brandGold = "#DEA73C" // accent; focused borders, headers, selection, "ok"
	inkGray   = "#C4AFA5" // warm light gray for body/detail text - readable on black
	dimGray   = "#5A4642" // unfocused borders, help, inert rows, rule fills
	fgBright  = "#F2E6DF" // near-white warm foreground for selected rows

	// badgeText is the near-black text that sits on a gold badge or the selected
	// row - the one place a dark-on-warm inversion reads cleanly.
	badgeText = "#1A0E0A"

	// The slash-command completion popup gets its own lifted surface and a
	// lighter foreground, distinct from the transcript's ink tone, so it reads as
	// a floating menu over the chat rather than more chat text (Crush's
	// completion popup uses a surface bg / brighter fg the same way).
	surfPopup = "#33241D" // popup fill (a touch lighter than the bars)
	fgPopup   = "#CBB6AC" // popup text; lighter than inkGray so it lifts off chat
)

// Crush's icon vocabulary (internal/ui/styles/styles.go), reused verbatim so the
// glyphs match. Palette-agnostic - only the color they are rendered in is ours.
const (
	iconRadioOn  = "◉" // skill enabled
	iconRadioOff = "○" // skill disabled / inert run
	iconOk       = "✓" // run success (Crush ToolSuccess)
	iconErr      = "×" // run failure (Crush ToolError)
	iconBusy     = "●" // run in flight (Crush ToolPending)
	iconDiamond  = "◆" // logo mark (Crush HypercreditIcon)
	iconStar     = "★" // human score
	diagGlyph    = "╱" // logo / header diagonal fill (Crush)
	ruleGlyph    = "─" // section-header + separator rule (Crush SectionSeparator)
)

var (
	titleStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(fgBright))
	dimStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color(dimGray))
	inkStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color(inkGray))
	okStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color(brandGold))
	errStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color(brandRed))
	helpStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color(dimGray))
	labelStyle = lipgloss.NewStyle().Foreground(lipgloss.Color(brandGold)).Bold(true)
	diagStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color(dimGray))

	// popupStyle backs the non-selected slash-command rows so the whole popup
	// reads as a lifted menu, visually separate from the transcript.
	popupStyle = lipgloss.NewStyle().Foreground(lipgloss.Color(fgPopup)).Background(lipgloss.Color(surfPopup))

	// selStyle is the selected list row: a full-width solid gold fill with
	// near-black text, the direct analog of Crush's SelectedItem (Charple bg /
	// Butter fg). Callers set .Width(innerW) so the fill spans the whole row.
	selStyle = lipgloss.NewStyle().Foreground(lipgloss.Color(badgeText)).Background(lipgloss.Color(brandGold)).Bold(true)

	// badgeStyle is the gold mode pill at the left of the status bar (the Crush
	// "mode block"), near-black text on gold.
	badgeStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(badgeText)).Background(lipgloss.Color(brandGold)).Padding(0, 1)

	focusedBorder = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color(brandGold))
	blurredBorder = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color(dimGray))
)

// borderBox wraps content in a rounded border of exact outer size w x h, with padX
// columns of gutter inside. The focused panel gets a gold-to-red diagonal gradient
// frame (Crush-style), so the active pane glows; blurred panels keep the flat dim
// border. padX lets the chat panel keep its inner gutter under the gradient frame.
func borderBox(content string, w, h, padX int, focused bool) string {
	iw, ih := w-2, h-2
	if iw < 1 {
		iw = 1
	}
	if ih < 1 {
		ih = 1
	}
	box := lipgloss.NewStyle().Padding(0, padX).Width(iw).Height(ih).Render(content)
	if !focused {
		return blurredBorder.Render(box)
	}
	return gradientFrame(box, iw, ih)
}

// gradientFrame draws a rounded border around an already-sized inner box (iw x ih),
// coloring every frame cell along a top-left gold to bottom-right red diagonal so
// the border reads as a single flowing gradient rather than a flat rule.
func gradientFrame(box string, iw, ih int) string {
	lines := strings.Split(box, "\n")
	outerW, outerH := iw+2, ih+2
	c1, _ := colorful.Hex(brandGold)
	c2, _ := colorful.Hex(brandRed)
	denom := float64((outerW - 1) + (outerH - 1))
	cell := func(x, y int, glyph string) string {
		t := 0.0
		if denom > 0 {
			t = (float64(x) + float64(y)) / denom
		}
		hex := c1.BlendLuv(c2, t).Clamped().Hex()
		return lipgloss.NewStyle().Foreground(lipgloss.Color(hex)).Render(glyph)
	}
	horiz := func(y int, left, right string) string {
		var b strings.Builder
		b.WriteString(cell(0, y, left))
		for x := 1; x <= iw; x++ {
			b.WriteString(cell(x, y, "─"))
		}
		b.WriteString(cell(outerW-1, y, right))
		return b.String()
	}
	var b strings.Builder
	b.WriteString(horiz(0, "╭", "╮"))
	b.WriteByte('\n')
	for i, line := range lines {
		y := i + 1
		b.WriteString(cell(0, y, "│"))
		b.WriteString(line)
		b.WriteString(cell(outerW-1, y, "│"))
		b.WriteByte('\n')
	}
	b.WriteString(horiz(outerH-1, "╰", "╯"))
	return b.String()
}

// sectionHeader renders a panel/section title the way Crush heads each pane
// (common/elements.go): the bold title, a space, then a `─` rule filling the rest
// of the width. Focused sections get the gold title; blurred ones a muted ink
// title, so the active pane is legible by its header as well as its border.
func sectionHeader(title string, width int, focused bool) string {
	t := inkStyle.Bold(true).Render(title)
	if focused {
		t = labelStyle.Render(title)
	}
	fill := width - lipgloss.Width(t) - 1
	if fill < 0 {
		fill = 0
	}
	return t + " " + dimStyle.Render(strings.Repeat(ruleGlyph, fill))
}

// gradient renders s with a per-rune foreground blend from `from` to `to` in Luv
// space, the same treatment behind Crush's wordmark. Bad hex or empty input
// degrades to the plain string.
func gradient(s, from, to string) string {
	c1, err1 := colorful.Hex(from)
	c2, err2 := colorful.Hex(to)
	runes := []rune(s)
	if err1 != nil || err2 != nil || len(runes) == 0 {
		return s
	}
	var b strings.Builder
	for i, r := range runes {
		t := 0.0
		if len(runes) > 1 {
			t = float64(i) / float64(len(runes)-1)
		}
		hex := c1.BlendLuv(c2, t).Clamped().Hex()
		b.WriteString(lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(hex)).Render(string(r)))
	}
	return b.String()
}

// shimmer renders s with a bright band that travels across it as phase advances -
// the moving gold-to-red gradient Crush uses for its "working" indicator. Each
// tick bumps phase, so the highlight glides letter to letter. Bold throughout.
func shimmer(s string, phase int) string {
	runes := []rune(s)
	if len(runes) == 0 {
		return s
	}
	c1, _ := colorful.Hex(brandGold)
	c2, _ := colorful.Hex(brandRed)
	var b strings.Builder
	for i := range runes {
		t := (math.Sin(float64(i)*0.7-float64(phase)*0.35) + 1) / 2 // 0..1 wave, glides with phase
		hex := c1.BlendLuv(c2, t).Clamped().Hex()
		b.WriteString(lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(hex)).Render(string(runes[i])))
	}
	return b.String()
}

// dots is an animated "" -> "." -> ".." -> "..." ellipsis cycling with the frame,
// the trailing pulse on Crush's working line.
func dots(frame int) string {
	return strings.Repeat(".", (frame/3)%4)
}

// logo is the gold-to-red wordmark shown in the header, led by the diamond mark
// the way Crush leads its wordmark, so the header reads as a branded strip.
func logo() string {
	return okStyle.Render(iconDiamond+" ") + gradient("Diel", brandGold, brandRed)
}

// blockFont is a 5x7 pixel font (rows top to bottom, '#' = filled) for the splash
// wordmark. Only the glyphs the banner needs are defined; an unknown rune renders
// as a blank cell so a typo degrades to spaces rather than panicking.
var blockFont = map[rune][]string{
	'A': {".###.", "#...#", "#...#", "#####", "#...#", "#...#", "#...#"},
	'E': {"#####", "#....", "#....", "####.", "#....", "#....", "#####"},
	'O': {".###.", "#...#", "#...#", "#...#", "#...#", "#...#", ".###."},
	'D': {"####.", "#...#", "#...#", "#...#", "#...#", "#...#", "####."},
	'I': {"#####", "..#..", "..#..", "..#..", "..#..", "..#..", "#####"},
	'L': {"#....", "#....", "#....", "#....", "#....", "#....", "#####"},
	'N': {"#...#", "##..#", "#.#.#", "#.#.#", "#..##", "#...#", "#...#"},
}

// banner renders word as a big block-letter wordmark: each font pixel becomes a
// 2-column cell ("██" filled, blank otherwise), and every filled cell is tinted
// along a top-left gold to bottom-right red diagonal so the wordmark reads as one
// flowing brand gradient - the SUBCORTEX-style splash title, warm-branded.
func banner(word string) string {
	const rows = 7
	var glyphs [][]string
	for _, ch := range word {
		g, ok := blockFont[ch]
		if !ok {
			g = []string{".....", ".....", ".....", ".....", ".....", ".....", "....."}
		}
		glyphs = append(glyphs, g)
	}
	// grid[y] is the assembled '#'/'.' row across every glyph, one blank column
	// between letters, so a single color pass can walk it cell by cell.
	grid := make([]string, rows)
	for y := 0; y < rows; y++ {
		var b strings.Builder
		for gi, g := range glyphs {
			if gi > 0 {
				b.WriteByte('.') // inter-letter gap
			}
			b.WriteString(g[y])
		}
		grid[y] = b.String()
	}
	c1, _ := colorful.Hex(brandGold)
	c2, _ := colorful.Hex(brandRed)
	width := len(grid[0])
	denom := float64((width - 1) + (rows - 1))
	var out strings.Builder
	for y := 0; y < rows; y++ {
		for x, r := range grid[y] {
			if r != '#' {
				out.WriteString("  ")
				continue
			}
			t := 0.0
			if denom > 0 {
				t = (float64(x) + float64(y)) / denom
			}
			hex := c1.BlendLuv(c2, t).Clamped().Hex()
			out.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color(hex)).Render("██"))
		}
		if y < rows-1 {
			out.WriteByte('\n')
		}
	}
	return out.String()
}
