package daemon

import (
	"fmt"
	"strings"
)

// LinuxUnit is the systemd user unit name (without .service or .timer) for
// one workspace: "aeon-", the folder name and the same short path hash the
// macOS label carries, so two workspaces of one user get their own units
// instead of the second install overwriting the first's aeon.service.
func LinuxUnit(workspace string) string {
	l := Label(workspace)
	return "aeon-" + strings.TrimPrefix(l, LegacyLabel+".")
}

// LinuxSchedule is what `daemon install` prints off macOS, where there is no
// LaunchAgent: a crontab line and a systemd user timer that tick run-due in
// workspace every interval seconds (rounded to whole minutes, at least one).
func LinuxSchedule(bin, workspace string, interval int) string {
	mins := max(1, (interval+59)/60)
	every := "*"
	if mins > 1 {
		every = fmt.Sprintf("*/%d", mins)
	}
	q := shellQuote
	log := LogPath(workspace)
	unit := LinuxUnit(workspace)
	var b strings.Builder
	fmt.Fprintf(&b, "The background daemon is a macOS LaunchAgent; on this machine tick the scheduler with cron or a systemd user timer instead.\n\n")
	fmt.Fprintf(&b, "cron (crontab -e, then add this line):\n")
	fmt.Fprintf(&b, "%s * * * * cd %s && %s run-due >> %s 2>&1\n\n", every, q(workspace), q(bin), q(log))
	fmt.Fprintf(&b, "systemd user timer (save both files, then: systemctl --user daemon-reload && systemctl --user enable --now %s.timer):\n", unit)
	fmt.Fprintf(&b, "# ~/.config/systemd/user/%s.service\n[Unit]\nDescription=Aeon Next run-due (%s)\n\n[Service]\nType=oneshot\nWorkingDirectory=%s\nExecStart=%s run-due\n\n", unit, workspace, workspace, bin)
	fmt.Fprintf(&b, "# ~/.config/systemd/user/%s.timer\n[Unit]\nDescription=Aeon Next tick (%s)\n\n[Timer]\nOnBootSec=2min\nOnUnitActiveSec=%dmin\n\n[Install]\nWantedBy=timers.target\n\n", unit, workspace, mins)
	fmt.Fprintf(&b, "Either way run-due reads provider keys and channel tokens from %s, so cron and systemd need nothing in their environment: store each with aeon secrets set NAME --store daemon (or use a provider login from aeon auth login). To keep the timer running while you are logged out: loginctl enable-linger \"$USER\".\n", EnvPath(workspace))
	fmt.Fprintf(&b, "To stop it later, delete the crontab line, or: systemctl --user disable --now %s.timer and remove both unit files.\n", unit)
	return b.String()
}

// LinuxUninstallNote is what `daemon uninstall` prints off macOS, where
// install wrote nothing to remove.
func LinuxUninstallNote(workspace string) string {
	return fmt.Sprintf("nothing installed: off macOS the scheduler is your own cron line or systemd timer. Remove that entry yourself (crontab -e, or systemctl --user disable --now %s.timer and delete its unit files)", LinuxUnit(workspace))
}

func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+=:@", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
