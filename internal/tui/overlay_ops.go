package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/daemon"
	"github.com/aeonfun/aeon-next/internal/doctor"
	"github.com/aeonfun/aeon-next/internal/heartbeat"
	"github.com/aeonfun/aeon-next/internal/selfcheck"
)

// This file holds the read-and-render loaders for the operations overlays:
// doctor, selfcheck, the launchd daemon status, the delivery outbox, and the
// open intentions. Each is a pure read that returns a rendered lipgloss string
// for the overlay viewport. None writes files or dirties git, with the single
// documented exception of loadSelfcheck (selfcheck.Run makes memory/outbox and a
// temp probe dir); that is acceptable because it runs on-demand, not on a poll.

// loadDoctor runs the config/environment doctor and renders one finding per line,
// colored by level (ok green-gold, warn gold, error red) behind a per-level glyph,
// under a header that counts each level.
func loadDoctor(cfg *config.File) string {
	if cfg == nil {
		return errStyle.Render("X  no config loaded")
	}
	findings := doctor.Run(cfg)
	var ok, warn, errs int
	for _, f := range findings {
		switch f.Level {
		case "ok":
			ok++
		case "warn":
			warn++
		case "note":
		default:
			errs++
		}
	}
	var b strings.Builder
	b.WriteString(titleStyle.Render(fmt.Sprintf("doctor  %d ok  %d warn  %d error", ok, warn, errs)))
	if len(findings) == 0 {
		b.WriteByte('\n')
		b.WriteString(dimStyle.Render("(no findings)"))
		return b.String()
	}
	for _, f := range findings {
		b.WriteByte('\n')
		switch f.Level {
		case "ok":
			b.WriteString(okStyle.Render("OK " + f.Msg))
		case "warn":
			b.WriteString(labelStyle.Render("!  " + f.Msg))
		case "note":
			b.WriteString(dimStyle.Render("i  " + f.Msg))
		default:
			b.WriteString(errStyle.Render("X  " + f.Msg))
		}
	}
	return b.String()
}

// loadSelfcheck maps every readiness criterion to observable evidence and renders
// one line per result, colored by status (pass green-gold, fail red, needs-live /
// no-data dim), under a header with the pass/fail totals. It touches the workspace
// (selfcheck.Run makes memory/outbox and a temp probe dir); that is expected here.
func loadSelfcheck(cfg *config.File) string {
	if cfg == nil {
		return errStyle.Render("X  no config loaded")
	}
	rep := selfcheck.Run(cfg.WorkspaceDir, cfg, time.Now().UTC())
	var pass, fail int
	for _, r := range rep.Results {
		switch r.Status {
		case selfcheck.Pass:
			pass++
		case selfcheck.Fail:
			fail++
		}
	}
	var b strings.Builder
	b.WriteString(titleStyle.Render(fmt.Sprintf("selfcheck  %d pass  %d fail  (%d criteria)", pass, fail, len(rep.Results))))
	for _, r := range rep.Results {
		b.WriteByte('\n')
		glyph, st := "OK", okStyle
		switch r.Status {
		case selfcheck.Fail:
			glyph, st = "X ", errStyle
		case selfcheck.NeedsLive, selfcheck.NoData:
			glyph, st = "- ", dimStyle
		}
		line := fmt.Sprintf("%s %s", glyph, r.Name)
		if d := strings.TrimSpace(r.Detail); d != "" {
			line += "  " + d
		}
		b.WriteString(st.Render(line))
	}
	return b.String()
}

// loadDaemon shows the workspace's launchd scheduler status (read-only; it
// shells launchctl) under a gold title, or a dim placeholder when the status
// string is empty.
func loadDaemon(cfg *config.File) string {
	title := labelStyle.Render("launchd scheduler")
	if cfg == nil {
		return title + "\n" + errStyle.Render("X  no config loaded")
	}
	status := strings.TrimSpace(daemon.Status(cfg.WorkspaceDir))
	if status == "" {
		return title + "\n" + dimStyle.Render("(no status)")
	}
	return title + "\n" + inkStyle.Render(status)
}

// loadOutbox renders the durable delivery queue in two sections - pending and
// dead-letter - one line per item (skill, title, attempts, last error). Each list
// is dim when empty; a read error becomes a red line.
func loadOutbox(cfg *config.File) string {
	if cfg == nil {
		return errStyle.Render("X  no config loaded")
	}
	var b strings.Builder
	b.WriteString(titleStyle.Render("outbox"))

	b.WriteByte('\n')
	b.WriteByte('\n')
	b.WriteString(labelStyle.Render("pending"))
	pending, err := channels.ListOutbox(cfg.WorkspaceDir)
	switch {
	case err != nil:
		b.WriteByte('\n')
		b.WriteString(errStyle.Render("X  " + err.Error()))
	case len(pending) == 0:
		b.WriteByte('\n')
		b.WriteString(dimStyle.Render("(empty)"))
	default:
		for _, it := range pending {
			b.WriteByte('\n')
			b.WriteString(opsOutboxLine(it))
		}
	}

	b.WriteByte('\n')
	b.WriteByte('\n')
	b.WriteString(labelStyle.Render("dead-letter"))
	dead, err := channels.ListDead(cfg.WorkspaceDir)
	switch {
	case err != nil:
		b.WriteByte('\n')
		b.WriteString(errStyle.Render("X  " + err.Error()))
	case len(dead) == 0:
		b.WriteByte('\n')
		b.WriteString(dimStyle.Render("(empty)"))
	default:
		for _, it := range dead {
			b.WriteByte('\n')
			b.WriteString(opsOutboxLine(it))
		}
	}
	return b.String()
}

// opsOutboxLine renders one outbox item: the short run id (what /retry-outbox
// takes), skill, truncated title, attempt count, and its last error when present. An item that has exhausted its attempts is
// drawn in red so a stuck delivery stands out.
func opsOutboxLine(it channels.OutboxItem) string {
	line := fmt.Sprintf("%-8s %-16s %-40s attempts=%d", shortRunID(it.RunID), truncate(it.Skill, 16), truncate(it.Title, 40), it.Attempts)
	if e := strings.TrimSpace(it.LastErr); e != "" {
		line += "  " + truncate(e, 60)
	}
	if it.Attempts >= channels.MaxOutboxAttempts {
		return errStyle.Render(line)
	}
	return inkStyle.Render(line)
}

// loadIntentions lists the open (open or tending) intentions the self-directed
// loop chooses among: one line per intention as status, note, and a short id.
// A dim placeholder shows when none are open; a read error becomes a red line.
func loadIntentions(cfg *config.File) string {
	if cfg == nil {
		return errStyle.Render("X  no config loaded")
	}
	ins, err := heartbeat.OpenIntentions(cfg.WorkspaceDir)
	if err != nil {
		return titleStyle.Render("intentions") + "\n" + errStyle.Render("X  "+err.Error())
	}
	var b strings.Builder
	b.WriteString(titleStyle.Render(fmt.Sprintf("intentions  %d open", len(ins))))
	if len(ins) == 0 {
		b.WriteByte('\n')
		b.WriteString(dimStyle.Render("(no open intentions)"))
		return b.String()
	}
	for _, in := range ins {
		b.WriteByte('\n')
		line := fmt.Sprintf("%-8s %s  [%s]", string(in.Status), truncate(in.Note, 56), in.ID)
		b.WriteString(inkStyle.Render(line))
	}
	return b.String()
}

// opsShortID is an intention id without its fixed "int-" head, i.e.
// "<timestamp>-<hash>". The TUI shows and suggests the full id (the CLI's
// aeon intentions done|tend|drop needs it), but still accepts this shorter
// form, or any prefix of it, when one is typed. The hash alone is not unique
// (it is derived from the note text, so two identical notes share it); the
// timestamp keeps the handle as unique as the id itself.
func opsShortID(id string) string {
	return strings.TrimPrefix(id, intentionPrefix)
}
