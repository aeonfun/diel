package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
)

// TestRunHeartbeatTickSkipsUnderActions pins §17: the self-directed loop rides
// the local daemon only. A run-due running under GitHub Actions must not tick -
// runHeartbeatTick returns before running the skill or scheduling a wake.
func TestRunHeartbeatTickSkipsUnderActions(t *testing.T) {
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws, Heartbeat: config.Heartbeat{Enabled: true}}

	t.Setenv("GITHUB_ACTIONS", "true")
	runHeartbeatTick(cfg) // must be a no-op, not panic or error

	if _, err := os.Stat(filepath.Join(ws, "memory", "next-wake.json")); err == nil {
		t.Fatal("tick ran under Actions: a wake was scheduled")
	}
	if _, err := os.Stat(filepath.Join(ws, "memory", "events")); err == nil {
		t.Fatal("tick ran under Actions: a run was recorded")
	}
}

// TestRunHeartbeatTickNoMonolithIsNoop: an enabled loop whose monolith skill
// is disabled does not run or schedule a wake.
func TestRunHeartbeatTickNoMonolithIsNoop(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("GITHUB_ACTIONS", "")
	runHeartbeatTick(&config.File{WorkspaceDir: ws, Heartbeat: config.Heartbeat{Enabled: true}})
	if _, err := os.Stat(filepath.Join(ws, "memory", "next-wake.json")); err == nil {
		t.Fatal("loop without monolith scheduled a wake")
	}
	if _, err := os.Stat(filepath.Join(ws, "memory", "events")); err == nil {
		t.Fatal("loop without monolith recorded a run")
	}
}

// TestRunHeartbeatTickDisabledIsNoop guards the other early return.
func TestRunHeartbeatTickDisabledIsNoop(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("GITHUB_ACTIONS", "")
	runHeartbeatTick(&config.File{WorkspaceDir: ws, Heartbeat: config.Heartbeat{Enabled: false}})
	if _, err := os.Stat(filepath.Join(ws, "memory", "next-wake.json")); err == nil {
		t.Fatal("disabled loop scheduled a wake")
	}
}
