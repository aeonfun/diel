package approvals

import (
	"context"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
)

// TestPollScheduledOnlyOnOwner: run-due polls Telegram only on the executor that
// owns the schedule, so an Actions tick and a laptop tick never race for taps.
func TestPollScheduledOnlyOnOwner(t *testing.T) {
	calls := 0
	orig := pollTick
	pollTick = func(context.Context, *config.File) (int, error) { calls++; return 1, nil }
	t.Cleanup(func() { pollTick = orig })
	for _, c := range []struct {
		actions bool
		owner   string
		want    int
	}{
		{false, "local", 1},
		{false, "actions", 0},
		{true, "actions", 1},
		{true, "local", 0},
	} {
		calls = 0
		if c.actions {
			t.Setenv("GITHUB_ACTIONS", "true")
		} else {
			t.Setenv("GITHUB_ACTIONS", "")
		}
		cfg := &config.File{WorkspaceDir: t.TempDir(), Scheduler: config.Scheduler{Owner: c.owner}}
		n, err := PollScheduled(context.Background(), cfg)
		if err != nil || calls != c.want || n != c.want {
			t.Fatalf("actions=%v owner=%s: polled %d times (n=%d, err %v), want %d", c.actions, c.owner, calls, n, err, c.want)
		}
	}
}

// TestEphemeralRefusalsNeedLocalOwner: the ephemeral reply is wired only when
// the scheduler owner is local, whatever the flag says.
func TestEphemeralRefusalsNeedLocalOwner(t *testing.T) {
	for owner, want := range map[string]bool{"local": true, "actions": false} {
		cfg := &config.File{WorkspaceDir: t.TempDir(), Scheduler: config.Scheduler{Owner: owner}}
		if got := localOwner(cfg); got != want {
			t.Fatalf("owner %s: localOwner = %v, want %v", owner, got, want)
		}
	}
}
