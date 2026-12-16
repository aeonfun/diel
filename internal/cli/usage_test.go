package cli

import (
	"testing"
	"time"
)

func TestParseSince(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"7d":  7 * 24 * time.Hour,
		"30d": 30 * 24 * time.Hour,
		"2w":  14 * 24 * time.Hour,
		"24h": 24 * time.Hour,
		"90m": 90 * time.Minute,
	} {
		if got, err := parseSince(in); err != nil || got != want {
			t.Errorf("parseSince(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "0d", "-1d", "xd", "week", "-5h"} {
		if _, err := parseSince(bad); err == nil {
			t.Errorf("parseSince(%q) should fail", bad)
		}
	}
}

func TestCmdUsageRejectsBadFlags(t *testing.T) {
	for _, args := range [][]string{{"--since"}, {"--since", "soon"}, {"--frobnicate"}} {
		if code := cmdUsage(args); code != 2 {
			t.Errorf("cmdUsage(%v) = %d, want 2", args, code)
		}
	}
}
