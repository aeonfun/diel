package daemon

import (
	"strings"
	"testing"
)

// Off macOS install prints a schedule the operator can paste: a cron line and a
// systemd user timer for this workspace and binary, at the tick interval.
func TestLinuxSchedule(t *testing.T) {
	got := LinuxSchedule("/home/me/.local/bin/diel", "/home/me/my agent", 300)
	for _, want := range []string{
		"*/5 * * * * cd '/home/me/my agent' && /home/me/.local/bin/diel run-due >> '/home/me/my agent/.diel/daemon.log' 2>&1",
		"ExecStart=/home/me/.local/bin/diel run-due",
		"WorkingDirectory=/home/me/my agent",
		"OnUnitActiveSec=5min",
		"systemctl --user enable --now " + LinuxUnit("/home/me/my agent") + ".timer",
		"diel secrets set NAME --store daemon",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if got := LinuxSchedule("/b", "/w", 30); !strings.Contains(got, "* * * * * cd /w && /b run-due") || !strings.Contains(got, "OnUnitActiveSec=1min") {
		t.Errorf("a sub-minute tick rounds to every minute:\n%s", got)
	}
}

// Two workspaces of one user get their own systemd units.
func TestLinuxUnitPerWorkspace(t *testing.T) {
	a, b := LinuxUnit("/home/me/one"), LinuxUnit("/home/me/two")
	if a == b || !strings.HasPrefix(a, "diel-one-") || !strings.HasPrefix(b, "diel-two-") {
		t.Fatalf("units %q and %q must differ per workspace", a, b)
	}
	if got := LinuxSchedule("/b", "/home/me/one", 300); !strings.Contains(got, "# ~/.config/systemd/user/"+a+".service") || strings.Contains(got, "user/diel.service") {
		t.Fatalf("schedule must name the per-workspace unit:\n%s", got)
	}
}
