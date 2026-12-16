package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

// TestWrapToWidthFolds checks a styled line longer than the limit folds onto
// multiple lines, none of which exceeds the limit once ANSI is discounted, so
// no text clips off the right edge of the overlay viewport.
func TestWrapToWidthFolds(t *testing.T) {
	long := labelStyle.Render("!  github grant present but no GH_TOKEN in env; run: export GH_TOKEN=$(gh auth token) or set GH_GLOBAL to authorize the grant")
	const w = 40
	out := wrapToWidth(long, w)
	if !strings.Contains(out, "\n") {
		t.Fatal("a line longer than the limit should wrap onto multiple lines")
	}
	for _, ln := range strings.Split(out, "\n") {
		if got := lipgloss.Width(ln); got > w {
			t.Fatalf("wrapped line exceeds width %d: %d cols %q", w, got, ln)
		}
	}
}

// TestWrapToWidthHardBreaksLongToken checks a single unbreakable token longer
// than the limit (an export command, a URL) is hard-broken rather than clipped,
// and that wrapping preserves every character.
func TestWrapToWidthHardBreaksLongToken(t *testing.T) {
	long := strings.Repeat("x", 100)
	out := wrapToWidth(long, 20)
	for _, ln := range strings.Split(out, "\n") {
		if got := lipgloss.Width(ln); got > 20 {
			t.Fatalf("hard-break failed, line is %d cols: %q", got, ln)
		}
	}
	if strings.ReplaceAll(out, "\n", "") != long {
		t.Fatalf("wrapping must preserve all characters, got %q", out)
	}
}

// TestWrapToWidthNoLimit leaves content untouched when the width is unusable, so
// a zero-width frame degrades to the raw string instead of an empty render.
func TestWrapToWidthNoLimit(t *testing.T) {
	if got := wrapToWidth("hello world", 0); got != "hello world" {
		t.Fatalf("width 0 should pass content through, got %q", got)
	}
}
