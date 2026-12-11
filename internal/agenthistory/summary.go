package agenthistory

import (
	"fmt"
	"strings"
)

// Summary renders the digest as short plain text for `diel history`.
func (d *Digest) Summary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d sessions over %d active days (window %d days", d.Sessions, d.ActiveDays, d.WindowDays)
	if d.Project != "" {
		fmt.Fprintf(&b, ", project %q", d.Project)
	}
	if d.Headless {
		b.WriteString(", headless included")
	}
	b.WriteString(")\n")
	for _, s := range d.Sources {
		if !s.Found {
			fmt.Fprintf(&b, "  %-12s %s not found\n", s.Name, s.Root)
			continue
		}
		fmt.Fprintf(&b, "  %-12s %s: %d sessions from %d files", s.Name, s.Root, s.Sessions, s.Files)
		if s.SkippedHeadless > 0 {
			fmt.Fprintf(&b, ", %d headless skipped", s.SkippedHeadless)
		}
		if s.Unreadable > 0 {
			fmt.Fprintf(&b, ", %d unreadable", s.Unreadable)
		}
		b.WriteString("\n")
	}
	section := func(title string, n int) bool {
		if n == 0 {
			return false
		}
		fmt.Fprintf(&b, "\n%s\n", title)
		return true
	}
	if section("Recurring themes (sessions/days)", len(d.Themes)) {
		for _, t := range limit(d.Themes, 15) {
			fmt.Fprintf(&b, "  %3d/%-3d %s\n", t.Sessions, t.Days, t.Title)
		}
	}
	if section("Recurring commands (sessions/days)", len(d.Commands)) {
		for _, c := range limit(d.Commands, 15) {
			fmt.Fprintf(&b, "  %3d/%-3d %s\n", c.Sessions, c.Days, c.Key)
		}
	}
	if section("Slash commands and skills (sessions)", len(d.Slash)) {
		for _, c := range limit(d.Slash, 10) {
			fmt.Fprintf(&b, "  %3d  /%s\n", c.Sessions, c.Key)
		}
	}
	if section("MCP tools (sessions)", len(d.MCPTools)) {
		for _, c := range limit(d.MCPTools, 10) {
			fmt.Fprintf(&b, "  %3d  %s\n", c.Sessions, c.Key)
		}
	}
	if section("Projects (sessions)", len(d.Projects)) {
		for _, p := range limit(d.Projects, 10) {
			fmt.Fprintf(&b, "  %3d  %s (last %s)\n", p.Sessions, p.Name, p.LastSeen)
		}
	}
	fmt.Fprintf(&b, "\n%d opening prompts included (see --json).\n", len(d.Prompts))
	return b.String()
}

func limit[T any](s []T, n int) []T {
	if len(s) > n {
		return s[:n]
	}
	return s
}
