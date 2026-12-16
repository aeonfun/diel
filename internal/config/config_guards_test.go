package config

import (
	"testing"
	"time"
)

// TestGrantExpired pins the capability-grant expiry check, including its
// fail-closed posture: an unparseable expiry is treated as EXPIRED so a
// malformed grant can never keep a capability alive.
func TestGrantExpired(t *testing.T) {
	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		expires string
		want    bool
	}{
		{"", false},                        // no expiry set => never expires
		{"2099-01-01T00:00:00Z", false},    // future RFC3339
		{"2020-01-01T00:00:00Z", true},     // past RFC3339
		{"2099-01-01", false},              // future date-only fallback
		{"2020-01-01", true},               // past date-only fallback
		{"not-a-date", true},               // unparseable => fail closed
		{"2026-09-04T12:00:00Z", true},     // exactly now => expired (now not before t)
		{"  2020-01-01T00:00:00Z  ", true}, // trimmed then parsed
	}
	for _, c := range cases {
		if got := grantExpired(c.expires, now); got != c.want {
			t.Errorf("grantExpired(%q) = %v, want %v", c.expires, got, c.want)
		}
	}
}

// TestResolveModel pins the tier-to-model resolver across every branch: each
// tier returns its [models] override when set, the clean tier name otherwise
// (standard/small/top - which ResolveRunModel maps to omp auto-select), the
// scorer fallback to the small model, and a concrete id passed through verbatim.
func TestResolveModel(t *testing.T) {
	// Explicit [models] overrides win for their tier.
	full := &File{}
	full.Models = Models{Standard: "m-std", Small: "m-sm", Top: "m-top", Scorer: "m-score"}
	for tier, want := range map[string]string{
		"": "m-std", "standard": "m-std", "small": "m-sm", "top": "m-top", "scorer": "m-score",
	} {
		if got := full.ResolveModel(tier); got != want {
			t.Errorf("full ResolveModel(%q) = %q, want %q", tier, got, want)
		}
	}

	// No [models]: clean tier names.
	empty := &File{}
	for tier, want := range map[string]string{
		"standard": "standard", "small": "small", "top": "top", "scorer": "small",
	} {
		if got := empty.ResolveModel(tier); got != want {
			t.Errorf("empty ResolveModel(%q) = %q, want %q", tier, got, want)
		}
	}

	// scorer with no scorer model but a small model falls back to small.
	sc := &File{}
	sc.Models.Small = "m-sm"
	if got := sc.ResolveModel("scorer"); got != "m-sm" {
		t.Errorf("scorer should fall back to the small model, got %q", got)
	}

	// A concrete/unknown tier is passed through verbatim.
	if got := empty.ResolveModel("anthropic/claude-sonnet-5"); got != "anthropic/claude-sonnet-5" {
		t.Errorf("concrete id should pass through, got %q", got)
	}
}

// TestSafeRelPath pins the path-traversal guard used when loading skill/pack
// paths: absolute paths and any path that escapes the workspace (via ..) are
// rejected, ordinary relative paths are allowed.
func TestSafeRelPath(t *testing.T) {
	cases := []struct {
		p    string
		want bool
	}{
		{"", false},
		{"   ", false},
		{"/etc/passwd", false},         // absolute
		{"..", false},                  // parent
		{"../secret", false},           // escapes up
		{"a/../../b", false},           // cleans to ../b, escapes
		{"output/../../../etc", false}, // deep escape
		{"output/heartbeat/x.txt", true},
		{"skills/browse/skill.toml", true},
		{"./a", true},    // cleans to a
		{"a/../b", true}, // cleans to b, stays inside
	}
	for _, c := range cases {
		if got := safeRelPath(c.p); got != c.want {
			t.Errorf("safeRelPath(%q) = %v, want %v", c.p, got, c.want)
		}
	}
}
