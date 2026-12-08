package config

import (
	"strings"
	"testing"
	"time"
)

func TestCanDelegate(t *testing.T) {
	f := &File{Skills: map[string]SkillConfig{
		"monolith": {Delegate: SkillDelegate{Skills: []string{"digest", "changelog"}, Actions: []string{"run", "read-output"}}},
		"loner":    {},
		"star":     {Delegate: SkillDelegate{Skills: []string{"*"}, Actions: []string{"*"}}},
	}}
	if ok, _ := f.CanDelegate("monolith", "digest", "run"); !ok {
		t.Fatal("monolith should delegate run to digest")
	}
	if ok, reason := f.CanDelegate("monolith", "github-monitor", "run"); ok || !strings.Contains(reason, "may not delegate to") {
		t.Fatalf("unexpected: ok=%v reason=%q", ok, reason)
	}
	if ok, reason := f.CanDelegate("monolith", "digest", "deploy"); ok || !strings.Contains(reason, "action") {
		t.Fatalf("unexpected action allow: ok=%v reason=%q", ok, reason)
	}
	if ok, reason := f.CanDelegate("loner", "digest", "run"); ok || !strings.Contains(reason, "no delegate targets") {
		t.Fatalf("loner should have no targets: ok=%v reason=%q", ok, reason)
	}
	if ok, _ := f.CanDelegate("star", "anything", "whatever"); !ok {
		t.Fatal("wildcard delegate should allow")
	}
}

func TestRemoteToolScopeValidAndReachable(t *testing.T) {
	f := &File{
		Version: Version,
		Tools:   Tools{Servers: []ToolServer{{Name: "api", Command: "api-mcp", Scope: "remote"}}},
	}
	if err := f.Validate(); err != nil {
		t.Fatalf("remote scope should validate: %v", err)
	}
	if got := f.ServersFor([]string{"api.call"}, "actions"); len(got) != 1 {
		t.Fatalf("remote server should be reachable from actions, got %d", len(got))
	}
	if got := f.ServersFor([]string{"api.call"}, "local"); len(got) != 1 {
		t.Fatalf("remote server should be reachable from local, got %d", len(got))
	}
}

func TestParseBytesValidatesConfig(t *testing.T) {
	good := []byte("version = 1\n[skills.heartbeat]\nenabled = true\nrisk = \"low\"\n")
	if _, err := ParseBytes(good, t.TempDir()); err != nil {
		t.Fatalf("good config: %v", err)
	}
	bad := []byte("version = 1\n[skills.heartbeat]\nrisk = \"nonsense\"\n")
	if _, err := ParseBytes(bad, t.TempDir()); err == nil {
		t.Fatal("bad risk should fail ParseBytes")
	}
}

func TestPermissionPathEscapeRejected(t *testing.T) {
	f := &File{Version: Version, Skills: map[string]SkillConfig{
		"x": {Permissions: SkillPermissions{Write: []string{"../etc/passwd"}}},
	}}
	if err := f.Validate(); err == nil {
		t.Fatal("escaping permission path should be rejected")
	}
}

func TestUnscopedCaps(t *testing.T) {
	now := time.Now()
	f := &File{Grants: map[string]Grant{
		"broad":  {Capabilities: []string{"sends_notifications"}},
		"scoped": {Capabilities: []string{"repository_write"}, Targets: []string{"owner/repo"}},
	}}
	// repository_write has a scoped grant; sends_notifications only a broad one;
	// deploy has none. Only the scoped one is satisfied.
	un := f.UnscopedCaps([]string{"repository_write", "sends_notifications", "deploy"}, now)
	got := map[string]bool{}
	for _, c := range un {
		got[c] = true
	}
	if got["repository_write"] {
		t.Fatal("repository_write has a scoped grant, should be satisfied")
	}
	if !got["sends_notifications"] || !got["deploy"] {
		t.Fatalf("unscoped/missing caps not flagged: %v", un)
	}
}

// TestCanDelegateFromDisabledChild: a disabled child refuses a hand-off from a
// run nobody started by hand (the heartbeat loop, a schedule, an event), so a
// skill the operator left off for review does not run unattended. A run the
// operator started by hand may still hand off to it, as `aeon run` may run
// it (issue #515).
func TestCanDelegateFromDisabledChild(t *testing.T) {
	f := &File{Skills: map[string]SkillConfig{
		"monolith":  {Enabled: true, Delegate: SkillDelegate{Skills: []string{"digest", "changelog"}, Actions: []string{"run"}}},
		"digest":    {Enabled: false},
		"changelog": {Enabled: true},
	}}
	for _, tc := range []struct {
		name     string
		child    string
		attended bool
		ok       bool
		reason   string
	}{
		{"disabled child, unattended parent", "digest", false, false, "skill digest is disabled; set [skills.digest] enabled = true to let monolith delegate to it"},
		{"disabled child, hand-started parent", "digest", true, true, ""},
		{"enabled child, unattended parent", "changelog", false, true, ""},
		{"enabled child, hand-started parent", "changelog", true, true, ""},
		{"unlisted child, hand-started parent", "github-monitor", true, false, "may not delegate to"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ok, reason := f.CanDelegateFrom("monolith", tc.child, "run", tc.attended)
			if ok != tc.ok || !strings.Contains(reason, tc.reason) || (tc.ok && reason != "") {
				t.Fatalf("CanDelegateFrom(%s, attended=%v) = %v, %q; want %v, %q", tc.child, tc.attended, ok, reason, tc.ok, tc.reason)
			}
		})
	}
}
