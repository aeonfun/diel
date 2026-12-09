package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/computeruse"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/heartbeat"
	"github.com/aeonfun/aeon-next/internal/runner"
	"github.com/aeonfun/aeon-next/internal/scaffold"
	"github.com/aeonfun/aeon-next/internal/setup"
)

// This file brings the heartbeat / ops / computer-use / source slash commands to
// parity with the CLI (intentions, wake, heartbeat tick, computer-use, outbox
// retry, source). It is kept apart from chat.go so the shared command tables
// only carry one-line hooks into here: execOps for the commands, runOpsConfirmed
// for their confirm kinds, opsSuggestions for argument autocomplete, and
// opsPaletteItems for the palette. Reads print into the transcript or open an
// overlay; writes go through the async actionMsg idiom like every other action.

// computeLogMaxBytes and computeLogMaxLines bound the computer-use action log
// overlay: only the tail is read, so a long-lived log never loads whole.
const (
	computeLogMaxBytes = 64 << 10
	computeLogMaxLines = 200
)

// execOps runs the ops slash commands routed here from execSlash. It owns the
// transcript refresh/persist for the commands that print, mirroring the tail of
// execSlash, and returns the overlay/confirm/action cmd for the rest.
func (m model) execOps(name string, fields []string, line string) (tea.Model, tea.Cmd) {
	sub := ""
	if len(fields) >= 2 {
		sub = strings.ToLower(fields[1])
	}
	if m.cfg == nil {
		m.logErr("no config loaded")
		return m.opsPrinted()
	}
	switch name {
	case "/compute", "/computer-use":
		switch sub {
		case "", "status":
			return m.openOverlay(overlayCompute, "computer-use", "")
		case "stop":
			// The emergency stop is a kill switch, so it fires without a confirm.
			m.inflight++
			m.refreshChatVP()
			return m, tea.Batch(computeStopCmd(m.cfg), m.spinner.Tick)
		case "resume":
			m.refreshChatVP()
			return m.askConfirm("cu-resume", "", cuResumePrompt)
		case "log":
			return m.openOverlay(overlayComputeLog, "computer-use - action log", "")
		}
		m.logErr("usage: " + name + " [status|stop|resume|log]")
	case "/intentions":
		switch sub {
		case "":
			return m.openOverlay(overlayIntentions, "intentions", "")
		case "all":
			return m.openOverlay(overlayIntentions, "intentions - all", "all")
		case "add":
			return m.opsAddIntention(rawAfter(line, 2))
		case "tend", "done", "drop":
			if len(fields) < 3 {
				m.logErr("usage: /intentions " + sub + " <id>")
				break
			}
			id, err := resolveIntentionID(m.snap.intentions, fields[2])
			if err != nil {
				m.logErr(err.Error())
				break
			}
			m.refreshChatVP()
			if sub == "drop" {
				return m.askConfirm("intent-drop", id, "Drop intention "+id+"? It is kept as evidence but leaves the open set.")
			}
			status := heartbeat.Tending
			if sub == "done" {
				status = heartbeat.Done
			}
			m.inflight++
			return m, tea.Batch(intentionStatusCmd(m.cfg, id, status), m.spinner.Tick)
		default:
			m.logErr("usage: /intentions [all|add <note>|tend <id>|done <id>|drop <id>]")
		}
	case "/intend":
		return m.opsAddIntention(rawAfter(line, 1))
	case "/wake":
		switch sub {
		case "":
			if len(fields) != 1 {
				m.logErr("usage: /wake [now | set <duration|HH:MM> [reason]]")
				break
			}
			// One read of next-wake.json feeds both the wake and its due flag.
			nw, ok, err := heartbeat.Next(m.cfg.WorkspaceDir)
			m.chatLog = append(m.chatLog, wakeLines(nw, ok, err, time.Now(), m.cfg.HeartbeatOff())...)
		case "now":
			if len(fields) != 2 {
				m.logErr("usage: /wake now")
				break
			}
			m.inflight++
			m.refreshChatVP()
			return m, tea.Batch(wakeNowCmd(m.cfg), m.spinner.Tick)
		case "set":
			if len(fields) < 3 {
				m.logErr("usage: /wake set <duration|HH:MM> [reason]")
				break
			}
			now := time.Now()
			at, err := parseWakeAt(fields[2], now)
			if err != nil {
				m.logErr(err.Error())
				break
			}
			reason := rawAfter(line, 3)
			if reason == "" {
				reason = "set by operator"
			}
			m.inflight++
			m.refreshChatVP()
			return m, tea.Batch(wakeSetCmd(m.cfg, at, now, reason), m.spinner.Tick)
		default:
			m.logErr("usage: /wake [now | set <duration|HH:MM> [reason]]")
		}
	case "/tick":
		// Respect the loop's enabled flags the same way `heartbeat tick` does: a
		// loop that cannot tick reports why and never reaches the confirm.
		if off := m.cfg.HeartbeatOff(); off != "" {
			m.chatLog = append(m.chatLog, dimStyle.Render("  "+off))
			break
		}
		m.refreshChatVP()
		return m.askConfirm("tick", "", "Run one heartbeat tick? It runs one heartbeat loop step; may call the model and delegate skills.")
	case "/retry-outbox":
		m.inflight++
		m.refreshChatVP()
		if len(fields) >= 2 {
			return m, tea.Batch(retryOneOutboxCmd(m.cfg, fields[1]), m.spinner.Tick)
		}
		return m, tea.Batch(retryOutboxCmd(m.cfg), m.spinner.Tick)
	case "/source":
		switch sub {
		case "", "show":
			m.chatLog = append(m.chatLog, sourceLines(m.cfg)...)
		case "set":
			repo, ref, err := parseSourceSet(fields[2:])
			if err != nil {
				m.logErr(err.Error())
				break
			}
			// Repointing the build source changes what every Actions run compiles,
			// so it confirms like clear does. The ref cannot hold a space (it is
			// validated), so "repo ref" rides in the confirm arg unambiguously.
			m.refreshChatVP()
			return m.askConfirm("source-set", strings.TrimSpace(repo+" "+ref), sourceSetPrompt(repo, ref))
		case "clear":
			m.refreshChatVP()
			return m.askConfirm("source-clear", "", "Clear the Actions source repo? The workflow then builds aeon from this repo.")
		default:
			m.logErr("usage: /source [set <owner/repo> [--ref <ref>]|clear]")
		}
	}
	return m.opsPrinted()
}

// sourceSetUsage is the /source set usage line; the CLI's --ref form and a bare
// positional ref are both accepted.
const sourceSetUsage = "usage: /source set <owner/repo> [--ref <ref> | <ref>]"

// parseSourceSet reads the arguments after `/source set`: the owner/repo slug,
// then an optional ref given as `--ref <ref>` (the CLI's form), `--ref=<ref>`,
// or positionally. The slug and the ref are validated here so a bad value never
// reaches aeon.toml.
func parseSourceSet(args []string) (repo, ref string, err error) {
	if len(args) == 0 || !setup.ValidRepoSlug(args[0]) {
		return "", "", errors.New(sourceSetUsage)
	}
	repo = args[0]
	rest := args[1:]
	switch {
	case len(rest) == 0:
	case rest[0] == "--ref" && len(rest) == 2:
		ref = rest[1]
	case strings.HasPrefix(rest[0], "--ref=") && len(rest) == 1:
		ref = strings.TrimPrefix(rest[0], "--ref=")
	case len(rest) == 1 && !strings.HasPrefix(rest[0], "-"):
		ref = rest[0]
	default:
		return "", "", errors.New(sourceSetUsage)
	}
	if ref != "" && !setup.ValidSourceRef(ref) {
		return "", "", fmt.Errorf("source: invalid ref %q (want a git ref: letters, digits, . _ / -, no leading -, no ..)", ref)
	}
	return repo, ref, nil
}

// sourceSetPrompt is the confirm question for /source set.
func sourceSetPrompt(repo, ref string) string {
	target := repo
	if ref != "" {
		target += "@" + ref
	} else {
		target += " (default branch)"
	}
	return "Point the Actions source at " + target + "? The workflow then builds aeon from that repo."
}

// opsPrinted is the shared tail for an ops command that printed into the
// transcript: refresh the viewport and persist, like the end of execSlash.
func (m model) opsPrinted() (tea.Model, tea.Cmd) {
	m.refreshChatVP()
	m.persistChat()
	return m, nil
}

// opsAddIntention stores note as a new open intention (the raw text after the
// command, spacing kept), or prints usage when it is empty.
func (m model) opsAddIntention(note string) (tea.Model, tea.Cmd) {
	if strings.TrimSpace(note) == "" {
		m.logErr("usage: /intend <note>")
		return m.opsPrinted()
	}
	m.inflight++
	m.refreshChatVP()
	return m, tea.Batch(addIntentionCmd(m.cfg, note), m.spinner.Tick)
}

// runOpsConfirmed fires the ops actions armed through askConfirm. runConfirmed
// has already cleared the modal state before routing here.
func (m model) runOpsConfirmed(kind, arg string) (tea.Model, tea.Cmd) {
	switch kind {
	case "tick":
		return m.startTick()
	case "cu-resume":
		m.inflight++
		m.status = ""
		return m, tea.Batch(computeResumeCmd(m.cfg), m.spinner.Tick)
	case "intent-drop":
		m.inflight++
		m.status = ""
		return m, tea.Batch(intentionStatusCmd(m.cfg, arg, heartbeat.Dropped), m.spinner.Tick)
	case "source-set":
		repo, ref, _ := strings.Cut(arg, " ")
		m.inflight++
		m.status = ""
		return m, tea.Batch(sourceSetCmd(m.cfg, repo, ref), m.spinner.Tick)
	case "source-clear":
		m.inflight++
		m.status = ""
		return m, tea.Batch(sourceSetCmd(m.cfg, "", ""), m.spinner.Tick)
	}
	return m, nil
}

// startTick dispatches one heartbeat tick as a tracked run: it owns runCancel so
// quit and ctrl+x interrupt it, and the queue pump waits on it like any run. A
// run already in flight means the workspace lock is taken, so it reports busy
// instead of stacking a second holder.
func (m model) startTick() (tea.Model, tea.Cmd) {
	if m.runCancel != nil {
		m.status = "workspace busy - heartbeat tick not started"
		m.statusErr = false
		return m, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.runCancel = cancel
	m.inflight++
	m.status = ""
	return m, tea.Batch(settling(heartbeatTickCmd(ctx, m.cfg)), m.spinner.Tick)
}

// heartbeatTickCmd runs one iteration of the self-directed loop under the shared
// run lock, through the same runner wiring as `aeon heartbeat tick`. A busy
// lock is reported, never waited on, so the tick cannot block the dashboard.
func heartbeatTickCmd(ctx context.Context, cfg *config.File) tea.Cmd {
	return func() tea.Msg {
		if off := cfg.HeartbeatOff(); off != "" {
			return actionMsg{status: off}
		}
		lockToken, release, ok, err := runner.AcquireRunLockToken(cfg.WorkspaceDir, time.Now())
		if err != nil {
			return actionMsg{status: "heartbeat: " + err.Error(), isErr: true}
		}
		if !ok {
			return actionMsg{status: "workspace busy - heartbeat tick not run"}
		}
		defer release()
		defer runner.StartLockRenewal(cfg.WorkspaceDir, lockToken)()
		tc, deps := runner.HeartbeatWiring(cfg)
		out, err := heartbeat.Tick(ctx, cfg.WorkspaceDir, tc, deps)
		if err != nil {
			return actionMsg{status: "heartbeat: " + err.Error(), isErr: true}
		}
		return actionMsg{status: tickStatus(cfg.WorkspaceDir, out)}
	}
}

// tickStatus renders a tick outcome as one status line, carrying the same facts
// `heartbeat tick` prints: not due (with the wake), a skipped tick, or the
// decision, its idle-honesty judgment, what was done, and the next wake.
func tickStatus(workspace string, out heartbeat.Outcome) string {
	if !out.Ran {
		if out.Action != "" {
			return "heartbeat: " + out.Action
		}
		if nw, ok, _ := heartbeat.Next(workspace); ok {
			return "heartbeat: not due; " + nw.String()
		}
		return "heartbeat: not due"
	}
	next := out.NextWake.Format(time.RFC3339)
	if out.RunFailure != "" {
		return fmt.Sprintf("heartbeat: tick skipped - %s; next wake %s", out.RunFailure, next)
	}
	score := out.Score.Kind + " (honest)"
	if !out.Score.Honest {
		score = out.Score.Kind + " (" + strings.Join(out.Score.Flags, "; ") + ")"
	}
	return fmt.Sprintf("heartbeat: %s [%s] (%s); next wake %s", out.Decision.Function, score, out.Action, next)
}

// intentionPrefix is the fixed head of every intention id ("int-<ts>-<hash>");
// the handle the TUI shows is the id without it.
const intentionPrefix = "int-"

// resolveIntentionID maps a typed reference to an intention id. It resolves
// against the open intentions (the snapshot's list, so no file read on the UI
// goroutine) by the same handle the overlays and autocomplete show: an exact id,
// or a unique prefix of the handle or the id, or a unique suffix (the hash), the
// way run ids resolve by their short handle. Two notes that share a text share
// the hash, so the handle keeps the timestamp to stay unique. A reference that
// matches no open intention may still be the exact id (or full handle) of a done
// or dropped one; that is passed through as the id and the store rejects it if
// it does not exist. No match or several matches is an error listing candidates.
func resolveIntentionID(open []heartbeat.Intention, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", errors.New("intentions: empty id")
	}
	var hits []heartbeat.Intention
	low := strings.ToLower(ref)
	for _, in := range open {
		if in.ID == ref {
			return in.ID, nil
		}
		id := strings.ToLower(in.ID)
		if strings.HasPrefix(strings.ToLower(opsShortID(in.ID)), low) || strings.HasPrefix(id, low) || strings.HasSuffix(id, low) {
			hits = append(hits, in)
		}
	}
	switch len(hits) {
	case 1:
		return hits[0].ID, nil
	case 0:
		if id := intentionPrefix + strings.TrimPrefix(ref, intentionPrefix); isFullIntentionID(id) {
			return id, nil
		}
		return "", fmt.Errorf("no such intention: %s is not an open intention's id (/intentions all lists every id)", ref)
	}
	names := make([]string, 0, len(hits))
	for _, in := range hits {
		names = append(names, in.ID+" "+truncate(in.Note, 24))
	}
	return "", fmt.Errorf("ambiguous intention id %s (matches %s)", ref, strings.Join(names, ", "))
}

// isFullIntentionID reports whether id has the complete shape heartbeat.NewID
// produces: "int-" + a 16-char UTC timestamp + "-" + 6 hex digits.
func isFullIntentionID(id string) bool {
	rest, ok := strings.CutPrefix(id, intentionPrefix)
	if !ok {
		return false
	}
	ts, hash, ok := strings.Cut(rest, "-")
	if !ok || len(hash) != 6 {
		return false
	}
	if _, err := time.Parse("20060102T150405Z", ts); err != nil {
		return false
	}
	for _, c := range hash {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

// addIntentionCmd stores a new open intention, the same call as
// `intentions add`. The store is under memory/, so it holds the run lock.
func addIntentionCmd(cfg *config.File, note string) tea.Cmd {
	return lockedCfg(cfg, func() tea.Msg {
		in, err := heartbeat.Add(cfg.WorkspaceDir, note, "", time.Now())
		if err != nil {
			return actionMsg{status: "intentions: " + err.Error(), isErr: true}
		}
		return actionMsg{status: fmt.Sprintf("added intention %s (%s)", in.ID, in.Status)}
	})
}

// intentionStatusCmd transitions one intention (tend, done, or drop), under the
// run lock like every other workspace write.
func intentionStatusCmd(cfg *config.File, id string, status heartbeat.Status) tea.Cmd {
	return lockedCfg(cfg, func() tea.Msg {
		in, err := heartbeat.SetStatus(cfg.WorkspaceDir, id, status, time.Now())
		if err != nil {
			return actionMsg{status: "intentions: " + err.Error(), isErr: true}
		}
		return actionMsg{status: fmt.Sprintf("intention %s is now %s", in.ID, in.Status)}
	})
}

// loadIntentionsAll lists every intention, including done and dropped ones,
// newest first: status column, note, and the short id the edit commands take.
func loadIntentionsAll(cfg *config.File) string {
	if cfg == nil {
		return errStyle.Render("X  no config loaded")
	}
	ins, err := heartbeat.List(cfg.WorkspaceDir)
	if err != nil {
		return titleStyle.Render("intentions") + "\n" + errStyle.Render("X  "+err.Error())
	}
	var b strings.Builder
	b.WriteString(titleStyle.Render(fmt.Sprintf("intentions  %d total", len(ins))))
	if len(ins) == 0 {
		b.WriteByte('\n')
		b.WriteString(dimStyle.Render("(no intentions)"))
		return b.String()
	}
	for _, in := range ins {
		b.WriteByte('\n')
		line := fmt.Sprintf("%-8s %s  [%s]", string(in.Status), truncate(in.Note, 56), in.ID)
		if in.Status == heartbeat.Done || in.Status == heartbeat.Dropped {
			b.WriteString(dimStyle.Render(line))
		} else {
			b.WriteString(inkStyle.Render(line))
		}
	}
	return b.String()
}

// wakeLines renders the self-scheduled wake for the transcript: when it fires,
// what was requested before the floor clamp, why, and whether it is due now. It
// takes one heartbeat.Next result and derives the due flag from it the way
// heartbeat.Due does (no wake scheduled is due), instead of reading the file a
// second time. off is cfg.HeartbeatOff(): a loop that is off is never due, and
// the line says why.
func wakeLines(nw heartbeat.NextWake, ok bool, err error, now time.Time, off string) []string {
	if err != nil {
		return []string{errStyle.Render("wake: " + err.Error())}
	}
	dueNow := fmt.Sprint(!ok || !now.Before(nw.At))
	if off != "" {
		dueNow = "false; " + off
	}
	if !ok {
		return []string{
			dimStyle.Render("  no wake scheduled"),
			inkStyle.Render("  due now: " + dueNow),
		}
	}
	clamped := "no"
	if nw.At.After(nw.Requested) {
		clamped = fmt.Sprintf("yes (floor %s)", nw.Floor)
	}
	return []string{
		inkStyle.Render("  next wake  " + wakeTime(nw.At, now)),
		inkStyle.Render("  requested  " + wakeTime(nw.Requested, now)),
		inkStyle.Render("  clamped    " + clamped),
		inkStyle.Render("  reason     " + opsDash(nw.Reason)),
		inkStyle.Render("  due now    " + dueNow),
	}
}

// wakeTime renders a wake instant as RFC3339 plus how far it is from now.
func wakeTime(t, now time.Time) string {
	d := t.Sub(now).Round(time.Second)
	if d >= 0 {
		return fmt.Sprintf("%s (in %s)", t.Format(time.RFC3339), d)
	}
	return fmt.Sprintf("%s (%s ago)", t.Format(time.RFC3339), -d)
}

// opsDash renders a blank value as a dash.
func opsDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

// parseWakeAt reads a /wake set target: a positive Go duration from now ("45m",
// "2h"), or a wall-clock "HH:MM" in now's location, rolled to tomorrow when that
// time has already passed today.
func parseWakeAt(s string, now time.Time) (time.Time, error) {
	if d, err := time.ParseDuration(s); err == nil {
		if d <= 0 {
			return time.Time{}, fmt.Errorf("wake: duration must be positive, got %s", s)
		}
		return now.Add(d), nil
	}
	hm, err := time.ParseInLocation("15:04", s, now.Location())
	if err != nil {
		return time.Time{}, fmt.Errorf("wake: %q is neither a duration (45m) nor a time (HH:MM)", s)
	}
	at := time.Date(now.Year(), now.Month(), now.Day(), hm.Hour(), hm.Minute(), 0, 0, now.Location())
	if !at.After(now) {
		at = at.AddDate(0, 0, 1)
	}
	return at, nil
}

// wakeSetCmd schedules the loop's next wake, clamped by the same WakeFloor the
// loop itself obeys, and reports the effective time. next-wake.json is under
// memory/, so the write holds the run lock.
func wakeSetCmd(cfg *config.File, requested, now time.Time, reason string) tea.Cmd {
	return lockedCfg(cfg, func() tea.Msg {
		at, err := heartbeat.Schedule(cfg.WorkspaceDir, requested, now, heartbeat.WakeFloor, reason)
		if err != nil {
			return actionMsg{status: "wake: " + err.Error(), isErr: true}
		}
		status := "wake set for " + at.Format(time.RFC3339)
		if at.After(requested) {
			status += " (floored up from " + requested.UTC().Format(time.RFC3339) + ")"
		}
		return actionMsg{status: status}
	})
}

// wakeNowCmd clears the scheduled wake so the next tick runs, the TUI form of
// `aeon wake now`. next-wake.json is under memory/, so the write holds the
// run lock.
func wakeNowCmd(cfg *config.File) tea.Cmd {
	return lockedCfg(cfg, func() tea.Msg {
		if err := heartbeat.WakeNow(cfg.WorkspaceDir); err != nil {
			return actionMsg{status: "wake: " + err.Error(), isErr: true}
		}
		if off := cfg.HeartbeatOff(); off != "" {
			return actionMsg{status: "wake cleared, but no tick runs: " + off}
		}
		return actionMsg{status: "wake cleared; the next heartbeat tick runs (/tick, or the daemon's next run-due)"}
	})
}

// computeStopCmd engages the computer-use emergency stop. It deliberately does
// NOT take the run lock: a kill switch must land while a computer-use run is
// live, and the stop file lives under .aeon/, which scope never reverts.
func computeStopCmd(cfg *config.File) tea.Cmd {
	return func() tea.Msg {
		if err := computeruse.Stop(cfg.WorkspaceDir); err != nil {
			return actionMsg{status: "computer-use: " + err.Error(), isErr: true}
		}
		return actionMsg{status: "computer-use emergency stop engaged"}
	}
}

// computeResumeCmd clears the computer-use emergency stop.
func computeResumeCmd(cfg *config.File) tea.Cmd {
	return func() tea.Msg {
		if err := computeruse.Resume(cfg.WorkspaceDir); err != nil {
			return actionMsg{status: "computer-use: " + err.Error(), isErr: true}
		}
		return actionMsg{status: "computer-use emergency stop cleared"}
	}
}

// loadComputeLog tails the computer-use action log: at most the last
// computeLogMaxBytes, then the last computeLogMaxLines of that. A missing log is
// a dim placeholder, not an error.
func loadComputeLog(cfg *config.File) string {
	if cfg == nil {
		return errStyle.Render("X  no config loaded")
	}
	p := computeruse.LogPath(cfg.WorkspaceDir)
	lines, cut, err := opsTailLines(p, computeLogMaxBytes, computeLogMaxLines)
	title := titleStyle.Render("computer-use action log")
	switch {
	case os.IsNotExist(err):
		return title + "\n" + dimStyle.Render("(no computer-use actions logged)")
	case err != nil:
		return title + "\n" + errStyle.Render("X  "+err.Error())
	case len(lines) == 0:
		return title + "\n" + dimStyle.Render("(empty)")
	}
	var b strings.Builder
	b.WriteString(title)
	if cut {
		b.WriteByte('\n')
		b.WriteString(dimStyle.Render(fmt.Sprintf("(last %d lines of %s)", len(lines), p)))
	}
	for _, ln := range lines {
		b.WriteByte('\n')
		b.WriteString(inkStyle.Render(ln))
	}
	return b.String()
}

// opsTailLines reads the last maxBytes of path and returns its last maxLines
// lines. cut reports that older content was left out. A partial first line (the
// read began mid-line) is dropped so no line is shown half.
func opsTailLines(path string, maxBytes int64, maxLines int) (lines []string, cut bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	off := int64(0)
	if st.Size() > maxBytes {
		off = st.Size() - maxBytes
		cut = true
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, false, err
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, false, err
	}
	all := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if cut && len(all) > 0 {
		all = all[1:]
	}
	if len(all) == 1 && all[0] == "" {
		all = nil
	}
	if len(all) > maxLines {
		all = all[len(all)-maxLines:]
		cut = true
	}
	return all, cut, nil
}

// resolveDeadRunID maps a typed reference to a dead-letter item's run id: an
// exact id, then the short hex handle or a unique id prefix/suffix. No match or
// an ambiguous reference is an error.
func resolveDeadRunID(dead []channels.OutboxItem, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	var hits []string
	for _, it := range dead {
		if it.RunID == ref {
			return it.RunID, nil
		}
		if shortRunID(it.RunID) == ref || strings.HasPrefix(it.RunID, ref) || strings.HasSuffix(it.RunID, ref) {
			hits = append(hits, it.RunID)
		}
	}
	switch len(hits) {
	case 0:
		return "", fmt.Errorf("no dead letter for run %s", ref)
	case 1:
		return hits[0], nil
	}
	return "", fmt.Errorf("ambiguous run id %s (matches %d dead letters)", ref, len(hits))
}

// retryOneOutboxCmd requeues a single dead-letter notification, the targeted
// form of `outbox retry <run-id>`, under the run lock like retryOutboxCmd.
func retryOneOutboxCmd(cfg *config.File, ref string) tea.Cmd {
	return lockedCfg(cfg, func() tea.Msg {
		dead, err := channels.ListDead(cfg.WorkspaceDir)
		if err != nil {
			return actionMsg{status: "outbox: " + err.Error(), isErr: true}
		}
		id, err := resolveDeadRunID(dead, ref)
		if err != nil {
			return actionMsg{status: "outbox: " + err.Error(), isErr: true}
		}
		before, _ := gitpub.Git{}.HeadSHA(cfg.WorkspaceDir)
		if err := channels.RetryDead(cfg.WorkspaceDir, id); err != nil {
			return actionMsg{status: "outbox: " + err.Error(), isErr: true}
		}
		// Committed and pushed like `outbox retry`, so an item Actions
		// queued reaches the Actions tick that sends it.
		if _, err := runner.PublishRequeue(context.Background(), cfg, runner.Defaults(), before); err != nil {
			return actionMsg{status: "outbox: requeued " + shortRunID(id) + "; " + err.Error(), isErr: true}
		}
		return actionMsg{status: "outbox: requeued " + shortRunID(id)}
	})
}

// sourceLines renders the Actions source the workflow builds aeon from.
func sourceLines(cfg *config.File) []string {
	repo := strings.TrimSpace(cfg.Actions.SourceRepo)
	if repo == "" {
		return []string{inkStyle.Render("  source: this repo (aeon source co-located with the workspace)")}
	}
	ref := strings.TrimSpace(cfg.Actions.SourceRef)
	if ref == "" {
		ref = "(default branch)"
	}
	return []string{inkStyle.Render(fmt.Sprintf("  source: %s  ref %s", repo, ref))}
}

// sourceSetCmd points the Actions workflow at a source repo (or clears it with
// an empty repo) and commits aeon.toml and the workflow alone, the same edit-and-commit path as
// toggleSkillCmd, under the run lock (a live run would revert the edit).
// reloadCfg is set so the model picks up the new source.
func sourceSetCmd(cfg *config.File, repo, ref string) tea.Cmd {
	return lockedCfg(cfg, func() tea.Msg {
		if err := setup.SetActionsSource(cfg.WorkspaceDir, repo, ref); err != nil {
			return actionMsg{status: "source: " + err.Error(), isErr: true}
		}
		msg, status := "tui: set actions source", "source set to "+repo
		if ref != "" {
			status += "@" + ref
		}
		if repo == "" {
			msg, status = "tui: clear actions source", "source cleared - the workflow builds from this repo"
		}
		// The workflow carries the engine pin SetActionsSource moved.
		paths := []string{"aeon.toml"}
		if wf := scaffold.WorkflowPath(cfg.WorkspaceDir); fileExists(wf) {
			paths = append(paths, wf)
		}
		committed, cerr := (gitpub.Git{}).CommitPaths(cfg.WorkspaceDir, paths, msg)
		status, isErr := commitNote(status, committed, cerr)
		if repo != "" {
			status += "; a private source repo needs a AEON_SOURCE_TOKEN secret that can read " + repo + " (not this instance repo)"
		}
		return actionMsg{status: status, isErr: isErr, reloadCfg: true}
	})
}

// opsSuggestions is the argument autocomplete for the ops commands: their
// subcommands, and the open intentions' short ids after tend/done/drop. ok is
// false when v is not one of these commands, so chatSuggestions falls through.
func (m model) opsSuggestions(v string) ([]suggestion, bool) {
	subs := map[string][]string{
		"/compute ":      {"stop", "resume", "log", "status"},
		"/computer-use ": {"stop", "resume", "log", "status"},
		"/intentions ":   {"all", "tend ", "done ", "drop ", "add "},
		"/wake ":         {"now", "set "},
		"/source ":       {"set ", "clear"},
	}
	for _, verb := range []string{"tend ", "done ", "drop "} {
		prefix := "/intentions " + verb
		if strings.HasPrefix(v, prefix) {
			arg := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(v, prefix)))
			var out []suggestion
			for _, in := range m.snap.intentions {
				// The full id the CLI takes, matched by the same prefix rule
				// resolveIntentionID uses (with or without the "int-" head).
				id := in.ID
				if arg == "" || strings.HasPrefix(strings.ToLower(id), arg) || strings.HasPrefix(strings.ToLower(opsShortID(id)), arg) {
					out = append(out, suggestion{insert: prefix + id, label: id + "  " + truncate(in.Note, 40), desc: "intention"})
				}
			}
			return out, true
		}
	}
	for prefix, opts := range subs {
		if !strings.HasPrefix(v, prefix) {
			continue
		}
		arg := strings.ToLower(strings.TrimPrefix(v, prefix))
		if strings.Contains(arg, " ") {
			return nil, true // past the subcommand; free-form argument
		}
		var out []suggestion
		for _, o := range opts {
			if strings.HasPrefix(o, arg) {
				out = append(out, suggestion{insert: prefix + o, label: strings.TrimSpace(o), desc: "subcommand"})
			}
		}
		return out, true
	}
	return nil, false
}

// opsPaletteItems are the ops palette entries: the computer-use kill switch,
// and its release only while the stop is actually engaged. The engaged state
// comes from the snapshot, so a palette rebuild never stats the stop file.
func (m *model) opsPaletteItems() []paletteItem {
	items := []paletteItem{{label: "computer-use: emergency stop", kind: "cu-stop"}}
	if m.snap.cuStopped {
		items = append(items, paletteItem{label: "computer-use: clear emergency stop", kind: "cu-resume"})
	}
	return items
}

// cuResumePrompt is the y/n question before clearing the computer-use emergency
// stop, shared by /compute resume and the palette item.
const cuResumePrompt = "Clear the computer-use emergency stop? Computer-use skills can act again."

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
