package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/due"
)

func TestPrintDueItemsExplainsScheduledRun(t *testing.T) {
	slot := time.Date(2026, 9, 9, 8, 0, 0, 0, time.UTC)
	now := time.Date(2026, 9, 9, 14, 17, 42, 0, time.UTC)
	items := []due.Item{{
		Name:   "heartbeat",
		Slot:   &slot,
		Reason: "catch-up",
		Policy: "catch_up",
	}}
	var out bytes.Buffer
	printDueItems(&out, items, now)
	for _, want := range []string{"SKILL", "SLOT", "LATE", "REASON", "POLICY", "heartbeat", "2026-09-09T08:00Z", "6h17m", "catch-up", "catch_up"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("output missing %q:\n%s", want, out.String())
		}
	}
}

func TestFormatLateness(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   time.Duration
		want string
	}{
		{name: "current slot", in: 42 * time.Second, want: "<1m"},
		{name: "catch up", in: 6*time.Hour + 17*time.Minute + 42*time.Second, want: "6h17m"},
		{name: "whole hour", in: time.Hour + 30*time.Second, want: "1h"},
		{name: "minutes only", in: 10 * time.Minute, want: "10m"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatLateness(tc.in); got != tc.want {
				t.Fatalf("formatLateness(%s) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
