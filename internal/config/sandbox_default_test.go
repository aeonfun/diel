package config

import (
	"testing"

	"github.com/aeonfun/aeon-next/internal/sandbox"
)

// An unset sandbox mode follows outbound: on for a local macOS run with
// sandbox-exec while outbound is not on, off otherwise. A set mode, the
// skill's own or [sandbox] mode, always wins, so "off" opts out.
func TestSandboxEffective(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	was := sandbox.ExecAvailable
	t.Cleanup(func() { sandbox.ExecAvailable = was })
	for _, tc := range []struct {
		name               string
		outbound, mode     string
		skillMode          string
		executor, goos     string
		noExec             bool
		wantMode, wantFrom string
	}{
		{name: "unset, outbound off, local darwin", executor: "local", goos: "darwin", wantMode: "macos", wantFrom: SandboxFromDefault},
		{name: "unset, outbound off spelled out", outbound: "off", executor: "local", goos: "darwin", wantMode: "macos", wantFrom: SandboxFromDefault},
		{name: "unset, outbound approve", outbound: "approve", executor: "local", goos: "darwin", wantMode: "macos", wantFrom: SandboxFromDefault},
		{name: "explicit off wins", mode: "off", executor: "local", goos: "darwin", wantMode: "off", wantFrom: SandboxFromConfig},
		{name: "skill off wins", skillMode: "off", executor: "local", goos: "darwin", wantMode: "off", wantFrom: SandboxFromSkill},
		{name: "skill off beats config macos", mode: "macos", skillMode: "off", executor: "local", goos: "darwin", wantMode: "off", wantFrom: SandboxFromSkill},
		{name: "explicit macos", mode: "macos", outbound: "on", executor: "local", goos: "darwin", wantMode: "macos", wantFrom: SandboxFromConfig},
		{name: "outbound on keeps it off", outbound: "on", executor: "local", goos: "darwin", wantMode: "off", wantFrom: SandboxFromDefault},
		{name: "non-darwin", executor: "local", goos: "linux", wantMode: "off", wantFrom: SandboxFromDefault},
		{name: "actions run", executor: "actions", goos: "darwin", wantMode: "off", wantFrom: SandboxFromDefault},
		{name: "no sandbox-exec", executor: "local", goos: "darwin", noExec: true, wantMode: "off", wantFrom: SandboxFromDefault},
		{name: "explicit macos on linux stays set", mode: "macos", executor: "local", goos: "linux", wantMode: "macos", wantFrom: SandboxFromConfig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sandbox.ExecAvailable = func() bool { return !tc.noExec }
			f := &File{}
			f.Security.Outbound = tc.outbound
			f.Sandbox.Mode = tc.mode
			if tc.skillMode != "" {
				f.Skills = map[string]SkillConfig{"scan": {Sandbox: tc.skillMode}}
			}
			mode, from := f.SandboxEffective("scan", tc.executor, tc.goos)
			if mode != tc.wantMode || from != tc.wantFrom {
				t.Fatalf("SandboxEffective = %q from %q, want %q from %q", mode, from, tc.wantMode, tc.wantFrom)
			}
		})
	}
}
