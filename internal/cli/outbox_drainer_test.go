package cli

import (
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/channels"
)

// A dead letter Actions queued is requeued on the laptop, but only an Actions
// tick sends it: retry says so instead of promising a local reconcile.
func TestOutboxRetryHintNamesTheDrainer(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	if got := outboxDrainer(channels.OutboxItem{Executor: "actions"}, "local"); got != "actions" {
		t.Fatalf("stamped item drainer = %q", got)
	}
	if got := outboxDrainer(channels.OutboxItem{}, "actions"); got != "actions" {
		t.Fatalf("unstamped item drainer = %q, want the owner", got)
	}
	if h := outboxRetryHint("actions"); !strings.Contains(h, "next Actions tick") || !strings.Contains(h, "aeon sync") {
		t.Fatalf("actions hint = %q", h)
	}
	if h := outboxRetryHint("local"); !strings.Contains(h, "reconcile here") {
		t.Fatalf("local hint = %q", h)
	}
}
