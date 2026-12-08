package daemon

import (
	"strings"
	"testing"
)

// Off macOS install prints a schedule the operator can paste: a cron line and a
// systemd user timer for this workspace and binary, at the tick interval.
func TestLinuxSchedule(t *testing.T) {
	got := LinuxSchedule("/home/me/.local/bin/aeon", "/home/me/my agent", 300)
	for _, want := range []string{
		"*/5 * * * * cd '/home/me/my agent' && /home/me/.local/bin/aeon run-due >> '/home/me/my agent/.aeon/daemon.log' 2>&1",
		"ExecStart=/home/me/.local/bin/aeon run-due",
		"WorkingDirectory=/home/me/my agent",
		"OnUnitActiveSec=5min",
		"systemctl --user enable --now aeon.timer",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if got := LinuxSchedule("/b", "/w", 30); !strings.Contains(got, "* * * * * cd /w && /b run-due") || !strings.Contains(got, "OnUnitActiveSec=1min") {
		t.Errorf("a sub-minute tick rounds to every minute:\n%s", got)
	}
}
