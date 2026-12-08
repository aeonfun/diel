package tui

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/pack"
	"github.com/aeonfun/aeon-next/internal/skill"
	"github.com/aeonfun/aeon-next/internal/toolchain"
)

// This file holds the packs, skills, and toolchain surface, the TUI side of
// `aeon pack`: the /packs and /toolchain overlays (pure reads), and the
// /pack install|verify|remove and /enable|/disable actions. Install, verify and
// remove change aeon.toml, packs/ or skills/, so they go through the y/n
// confirm and commit only the paths they touched (gitpub CommitPaths), leaving
// anything else the operator staged alone.

// packResultMsg reports a finished pack action: detail lines for the chat
// transcript (installed settings, scan findings, verify steps) plus the usual
// one-line actionMsg, which Update then handles as for any other action.
type packResultMsg struct {
	lines  []string
	action actionMsg
}

// handlePackResult appends a pack action's detail to the transcript, then hands
// its actionMsg to Update so the in-flight count, status, and config reload all
// follow the standard action path.
func (m model) handlePackResult(msg packResultMsg) (tea.Model, tea.Cmd) {
	m.chatLog = append(m.chatLog, msg.lines...)
	m.refreshChatVP()
	m.persistChat()
	return m.Update(msg.action)
}

// packInstallReq is one parsed /pack install: the name, path, or URL the
// operator typed, the source it resolves to, and the install flags.
type packInstallReq struct {
	name string
	src  string
	ref  string
	wide bool
}

// parsePackInstall reads "<name|path|url> [--ref r] [--allow-wide-scope]" the
// same way the CLI does. A catalog name resolves to its vendored path, else to
// its directory in the engine source the workspace pins.
func parsePackInstall(args []string, workspace string) (packInstallReq, error) {
	var req packInstallReq
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--ref":
			if i+1 >= len(args) {
				return req, fmt.Errorf("--ref needs a value")
			}
			i++
			req.ref = args[i]
		case "--allow-wide-scope":
			req.wide = true
		default:
			if strings.HasPrefix(args[i], "--") {
				return req, fmt.Errorf("unknown flag %s", args[i])
			}
			if req.name != "" {
				return req, fmt.Errorf("one pack at a time (got %s and %s)", req.name, args[i])
			}
			req.name = args[i]
		}
	}
	if req.name == "" {
		return req, fmt.Errorf("usage: /pack install <name|path|url> [--ref r] [--allow-wide-scope]")
	}
	req.src = pack.ResolveSource(req.name, workspace)
	if req.src == req.name {
		// Not a catalog name: it must be an engine source, a path that exists
		// or a git remote, or git would only fail on it after the confirm, as a
		// bare word. The shape check is the one the install itself runs, so the
		// TUI refuses exactly what the pack package would.
		if _, engine := pack.ParseEngineSource(req.src); !engine {
			if err := pack.CheckSourceShape(req.src); err != nil {
				return req, fmt.Errorf("pack install: %w", err)
			}
		}
	}
	return req, nil
}

// installPrompt is the confirm text for an install: the source, the ref, that
// skills land disabled, and a loud warning when --allow-wide-scope lifts the
// pack scope cap.
func installPrompt(req packInstallReq) string {
	ref, src := req.ref, req.src
	// An engine source (owner/repo@ref#dir) carries its ref; --ref moves it, as
	// pack.InstallWith does, so the prompt shows the ref that is fetched.
	if es, ok := pack.ParseEngineSource(src); ok {
		if ref != "" {
			es.Ref = ref
		}
		ref, src = es.Ref, es.String()
	}
	if ref == "" {
		ref = "default"
	}
	// A pack given by path or URL resolves to itself, so name it once ("Install
	// pack ./p from ./p" read as a repeat); a catalog name also shows its source.
	what := "pack " + req.name + " from " + src
	if req.src == req.name {
		what = "the pack at " + src
	}
	p := fmt.Sprintf("Install %s (ref %s)? Its skills install disabled; enable them with /enable.", what, ref)
	if req.wide {
		p = "WARNING --allow-wide-scope: its skills keep any write scope or verifier role they declare, beyond what a pack gets by default.\n\n" + p
	}
	return p
}

// execPackSlash runs /packs, /pack, /enable, /disable, and /toolchain. execSlash
// has already echoed the line; this returns through the same refresh-and-persist
// tail for anything it prints synchronously.
func (m model) execPackSlash(line string, fields []string) (tea.Model, tea.Cmd) {
	name := strings.ToLower(fields[0])
	switch name {
	case "/packs":
		return m.openOverlay(overlayPacks, "packs - installed and catalog", "")
	case "/toolchain":
		return m.openOverlay(overlayToolchain, "toolchain - enabled skills' tools", "")
	case "/enable", "/disable":
		want := strings.TrimPrefix(name, "/")
		sk := m.argOrSelectedSkill(fields)
		if sk == "" {
			m.logErr("usage: " + name + " <skill> (or select one)")
			break
		}
		s := m.skillByName(sk)
		if s == nil {
			m.logErr("no such skill: " + sk)
			break
		}
		if s.Enabled == (want == "enable") {
			m.chatLog = append(m.chatLog, dimStyle.Render("  "+sk+" is already "+want+"d"))
			break
		}
		m.refreshChatVP()
		return m.askConfirm(want, sk, want+" skill "+sk+"?")
	case "/pack":
		sub := ""
		if len(fields) >= 2 {
			sub = strings.ToLower(fields[1])
		}
		switch sub {
		case "", "list", "catalog":
			return m.openOverlay(overlayPacks, "packs - installed and catalog", "")
		case "install":
			if m.cfg == nil {
				m.logErr("no config loaded")
				break
			}
			req, err := parsePackInstall(fields[2:], m.cfg.WorkspaceDir)
			if err != nil {
				m.logErr(err.Error())
				break
			}
			m.refreshChatVP()
			return m.askConfirm("pack-install", strings.Join(fields[2:], " "), installPrompt(req))
		case "verify":
			if len(fields) < 3 {
				m.logErr("usage: /pack verify <name>")
				break
			}
			ent := m.installedPack(fields[2])
			if ent == nil {
				m.logErr("pack " + fields[2] + " is not installed")
				break
			}
			m.refreshChatVP()
			return m.askConfirm("pack-verify", ent.Name, verifyPrompt(*ent))
		case "remove":
			if len(fields) < 3 {
				m.logErr("usage: /pack remove <name>")
				break
			}
			ent := m.installedPack(fields[2])
			if ent == nil {
				m.logErr("pack " + fields[2] + " is not installed")
				break
			}
			m.refreshChatVP()
			return m.askConfirm("pack-remove", ent.Name, removePrompt(*ent))
		case "update":
			if m.cfg == nil {
				m.logErr("no config loaded")
				break
			}
			if len(m.snap.packs) == 0 {
				m.logErr("no packs installed")
				break
			}
			names := fields[2:]
			dry := false
			if len(names) > 0 && names[len(names)-1] == "--dry-run" {
				dry = true
				names = names[:len(names)-1]
			}
			for _, n := range names {
				if m.installedPack(n) == nil {
					m.logErr("pack " + n + " is not installed")
					return m.opsPrinted()
				}
			}
			if dry {
				return m.openCLI("pack update - dry run", append([]string{"pack", "update"}, fields[2:]...)...)
			}
			m.refreshChatVP()
			return m.askConfirm("pack-update", strings.Join(names, " "), packUpdatePrompt(names, m.cfg.WorkspaceDir))
		default:
			m.logErr("usage: /pack <install|verify|remove|update> <name>")
		}
	}
	m.refreshChatVP()
	m.persistChat()
	return m, nil
}

// runPackConfirmed fires a confirmed pack install, verify or remove. The
// install arg is the raw argument text, re-parsed here so the confirm needs no
// extra state; verify and remove carry the pack name.
func (m model) runPackConfirmed(kind, arg string) (tea.Model, tea.Cmd) {
	if m.cfg == nil {
		return m, nil
	}
	switch kind {
	case "pack-install":
		req, err := parsePackInstall(strings.Fields(arg), m.cfg.WorkspaceDir)
		if err != nil {
			m.status = err.Error()
			m.statusErr = true
			return m, nil
		}
		m.inflight++
		m.status = ""
		return m, tea.Batch(installPackCmd(m.cfg, req), m.spinner.Tick)
	case "pack-remove":
		ent := m.installedPack(arg)
		if ent == nil {
			m.status = "pack " + arg + " is not installed"
			m.statusErr = true
			return m, nil
		}
		m.inflight++
		m.status = ""
		return m, tea.Batch(removePackCmd(m.cfg, *ent), m.spinner.Tick)
	case "pack-verify":
		if m.installedPack(arg) == nil {
			m.status = "pack " + arg + " is not installed"
			m.statusErr = true
			return m, nil
		}
		m.chatLog = append(m.chatLog, dimStyle.Render("verifying pack "+arg+" (full lifecycle in a temp workspace)..."))
		m.refreshChatVP()
		m.inflight++
		m.status = ""
		return m, tea.Batch(verifyPackCmd(m.cfg, arg), m.spinner.Tick)
	}
	return m, nil
}

// verifyPrompt names what a verify does before it runs: it fetches the pinned
// source again (network, for a git source) and commits the verified mark.
func verifyPrompt(ent pack.Entry) string {
	at := ""
	if c := ent.Commit; c != "" {
		if len(c) > 12 {
			c = c[:12]
		}
		at = " at " + c
	}
	return fmt.Sprintf("Verify pack %s? It fetches %s%s again, runs add through remove in a temp workspace, and on a pass marks it verified in packs/lock.json and commits that.",
		ent.Name, ent.Source, at)
}

// packUpdatePrompt names what an update moves: the packs (all installed when
// none is named) and the engine pin a pack from the engine source follows.
func packUpdatePrompt(names []string, workspace string) string {
	which := "every installed pack"
	if len(names) > 0 {
		which = "pack " + strings.Join(names, ", ")
	}
	repo, ref := pack.EnginePin(workspace)
	return fmt.Sprintf("Update %s from its source? A pack from the engine source follows the pin %s@%s. Changed files are merged with your edits and left uncommitted for review; a clash gets conflict markers.", which, repo, ref)
}

// removePrompt names everything a remove deletes, so the operator sees the
// skills and dirs before saying yes.
func removePrompt(ent pack.Entry) string {
	dirs := []string{"packs/" + ent.Name}
	for _, sk := range ent.Skills {
		dirs = append(dirs, "skills/"+sk)
	}
	return fmt.Sprintf("Remove pack %s? It deletes skills %s: their [skills.*] blocks in aeon.toml and %s.",
		ent.Name, strings.Join(ent.Skills, ", "), strings.Join(dirs, ", "))
}

// installPackCmd installs a pack and commits what it wrote: aeon.toml, the lock,
// the pack copy, and each skill dir the install created (a skill dir that was
// already there is not the install's to commit). Only those paths are
// committed, so anything else the operator staged stays out. A pack the secret
// scan flagged is left uncommitted for the operator to review. The transcript
// gets the CLI's install report (skills, capabilities, scan findings, installed
// settings). git never prompts: a prompt would block behind the TUI. It runs
// under the run lock so a live run cannot revert what it writes.
func installPackCmd(cfg *config.File, req packInstallReq) tea.Cmd {
	return lockedCfg(cfg, func() tea.Msg {
		ws := cfg.WorkspaceDir
		ent, err := pack.InstallWith(ws, req.src, req.ref, pack.InstallOptions{AllowWideScope: req.wide, NonInteractive: true})
		if err != nil {
			return packResultMsg{action: actionMsg{status: "pack install: " + err.Error(), isErr: true}}
		}
		state := packSkillState(ws, ent)
		lines := []string{
			okStyle.Render(fmt.Sprintf("  installed pack %s %s (%s)", ent.Name, ent.Version, state)),
			inkStyle.Render("  skills: " + strings.Join(ent.Skills, ", ")),
		}
		if len(ent.Capabilities) > 0 {
			lines = append(lines, inkStyle.Render("  capabilities: "+strings.Join(ent.Capabilities, ", ")))
		}
		for _, s := range ent.Scan {
			lines = append(lines, errStyle.Render("  scan: "+s))
		}
		for _, sk := range ent.Installed {
			if sk.Kept {
				lines = append(lines, dimStyle.Render(fmt.Sprintf("  %s: [skills.%s] already existed and was kept as is; edit it by hand", sk.Name, sk.Name)))
				continue
			}
			grants := "none"
			if len(sk.Write) > 0 {
				grants = strings.Join(sk.Write, ", ")
			}
			lines = append(lines, inkStyle.Render(fmt.Sprintf("  %s: write_scope=%s role=%s risk=%s model=%s grants=%s", sk.Name, sk.WriteScope, sk.Role, sk.Risk, sk.Model, grants)))
		}
		status := fmt.Sprintf("installed pack %s: %s (%s), %d scan finding(s)", ent.Name, strings.Join(ent.Skills, ", "), state, len(ent.Scan))
		if n := len(ent.Scan); n > 0 {
			note := fmt.Sprintf("not committed: %d scan finding(s) - review, then commit", n)
			lines = append(lines, errStyle.Render("  "+note))
			return packResultMsg{lines: lines, action: actionMsg{status: status + "; " + note, isErr: true, reloadCfg: true}}
		}
		paths := []string{"aeon.toml", "packs/lock.json", "packs/" + ent.Name}
		for _, sk := range ent.Installed {
			if sk.DirCopied {
				paths = append(paths, "skills/"+sk.Name)
			}
		}
		committed, cerr := (gitpub.Git{}).CommitPaths(ws, paths, "tui: install pack "+ent.Name)
		status, isErr := commitNote(status, committed, cerr)
		return packResultMsg{lines: lines, action: actionMsg{status: status, isErr: isErr, reloadCfg: true}}
	})
}

// packSkillState is the enabled state of a just-installed pack's skills, read
// back from aeon.toml. A fresh install writes every skill disabled, but a
// reinstall keeps an existing [skills.<name>] block (Kept), enabled flag and
// all, so "disabled" is only claimed when it is true. When aeon.toml does not
// load, a kept skill is reported as kept rather than guessed.
func packSkillState(ws string, ent pack.Entry) string {
	var on, off, kept []string
	cfg, err := config.Load(filepath.Join(ws, "aeon.toml"))
	for _, sk := range ent.Installed {
		switch {
		case err == nil && cfg.Skill(sk.Name).Enabled:
			on = append(on, sk.Name)
		case err != nil && sk.Kept:
			kept = append(kept, sk.Name)
		default:
			off = append(off, sk.Name)
		}
	}
	if len(on) == 0 && len(kept) == 0 {
		return "disabled"
	}
	var parts []string
	if len(on) > 0 {
		parts = append(parts, "enabled: "+strings.Join(on, ", "))
	}
	if len(kept) > 0 {
		parts = append(parts, "kept as it was: "+strings.Join(kept, ", "))
	}
	if len(off) > 0 {
		parts = append(parts, "disabled: "+strings.Join(off, ", "))
	}
	return strings.Join(parts, "; ")
}

// removePackCmd removes an installed pack and commits the removal: aeon.toml,
// the lock, and the deletion of the pack and the skill dirs Remove really
// deleted, and nothing else the operator staged. A skill dir the pack lists but
// the operator owns is kept, so it is neither committed nor reported. A failed
// commit is reported, and CommitPaths unstages the deletions again rather than
// leave them for the next commit to pick up.
func removePackCmd(cfg *config.File, ent pack.Entry) tea.Cmd {
	return lockedCfg(cfg, func() tea.Msg {
		ws := cfg.WorkspaceDir
		rm, err := pack.Remove(ws, ent.Name)
		if err != nil {
			return packResultMsg{action: actionMsg{status: "pack remove: " + err.Error(), isErr: true}}
		}
		gone := []string{"packs/" + ent.Name}
		for _, sk := range rm.Dirs {
			gone = append(gone, "skills/"+sk)
		}
		paths := append([]string{"aeon.toml", "packs/lock.json"}, gone...)
		committed, cerr := (gitpub.Git{}).CommitPaths(ws, paths, "tui: remove pack "+ent.Name)
		status, isErr := commitNote("removed pack "+ent.Name, committed, cerr)
		lines := []string{okStyle.Render("  removed pack " + ent.Name + ": " + strings.Join(gone, ", "))}
		for _, sk := range rm.Kept {
			lines = append(lines, "  kept skills/"+sk+" (edited, delete it by hand if you want it gone)")
		}
		return packResultMsg{lines: lines, action: actionMsg{status: status, isErr: isErr, reloadCfg: true}}
	})
}

// commitNote adds how a pack action's commit went to its status: "(committed)",
// or the commit error, which makes the status an error. No commit and no error
// (not a git repo, nothing changed) leaves the status as it is.
func commitNote(status string, committed bool, err error) (string, bool) {
	switch {
	case err != nil:
		return status + "; not committed: " + err.Error(), true
	case committed:
		return status + " (committed)", false
	}
	return status, false
}

// verifyPackCmd re-runs the lifecycle contract for an installed pack against its
// pinned source, without letting git prompt. The step list goes to the
// transcript. A pass marks the lock entry verified, which is committed (the
// lock alone) so the workspace stays clean.
func verifyPackCmd(cfg *config.File, name string) tea.Cmd {
	return lockedCfg(cfg, func() tea.Msg {
		rep, err := pack.VerifyInstalledWith(cfg.WorkspaceDir, name, time.Now(), pack.InstallOptions{NonInteractive: true})
		if err != nil {
			return packResultMsg{action: actionMsg{status: "pack verify: " + err.Error(), isErr: true}}
		}
		var lines []string
		for _, s := range rep.Steps {
			st, mark := okStyle, "ok  "
			if !s.OK {
				st, mark = errStyle, "FAIL"
			}
			lines = append(lines, st.Render(fmt.Sprintf("  %-10s %s %s", s.Step, mark, s.Detail)))
		}
		if !rep.Passed {
			return packResultMsg{lines: lines, action: actionMsg{
				status: fmt.Sprintf("pack %s failed verify at %q; stays verification-pending", name, rep.Failed),
				isErr:  true,
			}}
		}
		committed, cerr := (gitpub.Git{}).CommitPaths(cfg.WorkspaceDir, []string{"packs/lock.json"}, "tui: verify pack "+name)
		status, isErr := commitNote("pack "+name+" passed verify; now available", committed, cerr)
		return packResultMsg{lines: lines, action: actionMsg{status: status, isErr: isErr}}
	})
}

// packPaletteItems are the palette's pack rows: the /packs and /toolchain
// overlays, both pure reads.
func (m *model) packPaletteItems() []paletteItem {
	return []paletteItem{
		{label: "packs (installed and catalog)", kind: "packs"},
		{label: "toolchain (enabled skills' tools)", kind: "toolchain"},
	}
}

// packPaletteSelect opens the overlay for a pack palette row. ok is false for
// any other item, so the palette's other routes carry on.
func (m model) packPaletteSelect(it paletteItem) (tea.Model, tea.Cmd, bool) {
	switch it.kind {
	case "packs":
		mm, cmd := m.openOverlay(overlayPacks, "packs - installed and catalog", "")
		return mm, cmd, true
	case "toolchain":
		mm, cmd := m.openOverlay(overlayToolchain, "toolchain - enabled skills' tools", "")
		return mm, cmd, true
	}
	return m, nil, false
}

// installedPack finds a pack in the snapshot's copy of the lock, or nil.
func (m model) installedPack(name string) *pack.Entry {
	for i := range m.snap.packs {
		if m.snap.packs[i].Name == name {
			return &m.snap.packs[i]
		}
	}
	return nil
}

// skillByName finds a skill in the snapshot roster, or nil.
func (m model) skillByName(name string) *skill.Skill {
	for _, s := range m.snap.skills {
		if s.Name == name {
			return s
		}
	}
	return nil
}

// packSuggestions is the autocomplete for the pack commands: subcommands after
// "/pack ", catalog names after "/pack install ", installed packs after verify
// and remove, and after /enable or /disable the skills that would change. ok is
// false when the input is none of these, so chatSuggestions carries on.
func (m model) packSuggestions(v string) (out []suggestion, ok bool) {
	for _, prefix := range []string{"/enable ", "/disable "} {
		if !strings.HasPrefix(v, prefix) {
			continue
		}
		arg := strings.TrimPrefix(v, prefix)
		wantOn := prefix == "/disable "
		for _, s := range m.snap.skills {
			if s.Enabled == wantOn && strings.HasPrefix(s.Name, arg) {
				out = append(out, suggestion{insert: prefix + s.Name, label: s.Name, desc: "skill"})
			}
		}
		return out, true
	}
	if !strings.HasPrefix(v, "/pack ") {
		return nil, false
	}
	rest := strings.TrimPrefix(v, "/pack ")
	if !strings.Contains(rest, " ") {
		for _, sub := range []struct{ name, desc string }{
			{"install", "install a pack (disabled)"},
			{"verify", "run the lifecycle contract"},
			{"remove", "remove a pack and its skills"},
			{"update", "update packs from their sources"},
		} {
			if strings.HasPrefix(sub.name, rest) {
				out = append(out, suggestion{insert: "/pack " + sub.name + " ", label: sub.name, desc: sub.desc})
			}
		}
		return out, true
	}
	sub, arg, _ := strings.Cut(rest, " ")
	if strings.Contains(arg, " ") {
		return nil, true
	}
	switch sub {
	case "install":
		for _, c := range pack.Catalog {
			if strings.HasPrefix(c.Name, arg) {
				out = append(out, suggestion{insert: "/pack install " + c.Name, label: c.Name, desc: c.Summary})
			}
		}
	case "verify", "remove", "update":
		for _, p := range m.snap.packs {
			if strings.HasPrefix(p.Name, arg) {
				out = append(out, suggestion{insert: "/pack " + sub + " " + p.Name, label: p.Name, desc: "installed pack"})
			}
		}
	}
	return out, true
}

// loadPacks renders the installed packs from the lock (version, verification,
// pinned commit, source, skills, scan findings, install time) and then the
// catalog, with the source each entry installs from here: its vendored path
// when that resolves from this workspace, else the engine source. A pure read.
func loadPacks(cfg *config.File) string {
	if cfg == nil {
		return errStyle.Render("X  no config loaded")
	}
	var b strings.Builder
	lock, err := pack.LoadLock(cfg.WorkspaceDir)
	if err != nil {
		b.WriteString(errStyle.Render("X  packs/lock.json: " + err.Error()))
	}
	installed := map[string]bool{}
	b.WriteString(titleStyle.Render(fmt.Sprintf("installed  %d pack(s)", len(lock.Packs))))
	if len(lock.Packs) == 0 {
		b.WriteByte('\n')
		b.WriteString(dimStyle.Render("(none; /pack install <name> to add one)"))
	}
	for _, p := range lock.Packs {
		installed[p.Name] = true
		verified := "no, verification-pending (/pack verify " + p.Name + ")"
		if p.Verified {
			verified = "yes " + p.VerifiedAt
		}
		commit := p.Commit
		if len(commit) > 12 {
			commit = commit[:12]
		}
		scan := "none"
		if len(p.Scan) > 0 {
			scan = fmt.Sprintf("%d: %s", len(p.Scan), strings.Join(p.Scan, "; "))
		}
		b.WriteString("\n\n")
		b.WriteString(labelStyle.Render(p.Name + " " + p.Version))
		for _, l := range []struct{ k, v string }{
			{"verified", verified},
			{"commit", commit},
			{"source", p.Source},
			{"skills", strings.Join(p.Skills, ", ")},
			{"scan", scan},
			{"installed at", p.InstalledAt},
		} {
			b.WriteString("\n  ")
			b.WriteString(kv(l.k, l.v, 14))
		}
	}
	b.WriteString("\n\n")
	b.WriteString(titleStyle.Render("catalog"))
	for _, c := range pack.Catalog {
		where := okStyle.Render("installable: " + pack.ResolveSource(c.Name, cfg.WorkspaceDir))
		name := c.Name
		if installed[c.Name] {
			name += " (installed)"
		}
		b.WriteString("\n")
		b.WriteString(kv(name, c.Summary, 26))
		b.WriteString("\n  ")
		b.WriteString(where)
	}
	b.WriteString("\n\n")
	b.WriteString(helpStyle.Render("/pack install <name|path|url>  /pack verify <name>  /pack remove <name>  /enable <skill>"))
	return b.String()
}

// loadToolchain lists, for each enabled skill that declares a toolchain, every
// tool with whether a staging recipe exists and whether it is on PATH now. It
// only runs each tool's check command, never an install: the recipes are
// linux/amd64 installers meant for the run-time staging on Actions.
func loadToolchain(cfg *config.File) string {
	if cfg == nil {
		return errStyle.Render("X  no config loaded")
	}
	list, err := skill.List(cfg.WorkspaceDir, cfg)
	if err != nil {
		return errStyle.Render("X  " + err.Error())
	}
	var b strings.Builder
	b.WriteString(titleStyle.Render("toolchain"))
	n := 0
	for _, s := range list {
		if !s.Enabled || len(s.Manifest.Toolchain) == 0 {
			continue
		}
		n++
		b.WriteString("\n\n")
		b.WriteString(labelStyle.Render(s.Name))
		for _, t := range s.Manifest.Toolchain {
			b.WriteString("\n  ")
			switch {
			case !toolchain.Known(t):
				b.WriteString(errStyle.Render("X  " + t + "  no staging recipe; the arm using it stays skipped"))
			case toolchain.Present(t):
				b.WriteString(okStyle.Render("OK " + t + "  present"))
			default:
				b.WriteString(dimStyle.Render("-  " + t + "  not on PATH; staged best-effort at run time"))
			}
		}
	}
	if n == 0 {
		b.WriteByte('\n')
		b.WriteString(dimStyle.Render("(no enabled skill declares a toolchain)"))
	}
	return b.String()
}
