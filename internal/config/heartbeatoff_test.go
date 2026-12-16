package config

import (
	"strings"
	"testing"
)

// TestHeartbeatOff: the loop ticks only with [heartbeat] and monolith enabled.
func TestHeartbeatOff(t *testing.T) {
	f := &File{}
	if got := f.HeartbeatOff(); !strings.Contains(got, "[heartbeat] enabled") {
		t.Fatalf("loop off = %q", got)
	}
	f.Heartbeat.Enabled = true
	if got := f.HeartbeatOff(); !strings.Contains(got, "[skills.monolith] enabled") {
		t.Fatalf("monolith missing = %q", got)
	}
	f.Skills = map[string]SkillConfig{"monolith": {Enabled: false}}
	if got := f.HeartbeatOff(); !strings.Contains(got, "[skills.monolith] enabled") {
		t.Fatalf("monolith disabled = %q", got)
	}
	f.Skills["monolith"] = SkillConfig{Enabled: true}
	if got := f.HeartbeatOff(); got != "" {
		t.Fatalf("loop and monolith on = %q, want empty", got)
	}
}
