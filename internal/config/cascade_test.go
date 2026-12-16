package config

import (
	"fmt"
	"strings"
	"testing"
)

// TestCascadeOnRejectsUnknownReason: a typo'd cascade.on reason must fail at
// load, not silently disable cascade for that reason (spec section 7).
func TestCascadeOnRejectsUnknownReason(t *testing.T) {
	raw := []byte("version = 1\n[cascade]\non = [\"rate_limited\", \"rate-limited\"]\n")
	_, err := ParseBytes(raw, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "not a recognized reason") {
		t.Fatalf("expected an unknown-reason error, got %v", err)
	}
}

// TestCascadeOnAcceptsKnownReasons: the documented reason set validates, and an
// empty list defaults to the full set.
func TestCascadeOnAcceptsKnownReasons(t *testing.T) {
	raw := []byte("version = 1\n[cascade]\non = [\"unavailable\", \"rate_limited\", \"quota_exceeded\", \"timeout\", \"auth\"]\n")
	if _, err := ParseBytes(raw, t.TempDir()); err != nil {
		t.Fatalf("valid reasons should pass: %v", err)
	}

	def, err := ParseBytes([]byte("version = 1\n"), t.TempDir())
	if err != nil {
		t.Fatalf("bare config should validate: %v", err)
	}
	if len(def.Cascade.On) != 5 {
		t.Fatalf("empty cascade.on should default to 5 reasons, got %v", def.Cascade.On)
	}
	for _, r := range def.Cascade.On {
		if !cascadeReasons[r] {
			t.Errorf("defaulted reason %q not in the allowed set", r)
		}
	}
}

// TestCascadeFamiliesCoverTheFinerClasses pins the backward compatibility of
// the split failure classes: an old family name in cascade.on still matches
// every class in it, and a finer name validates and matches only itself.
func TestCascadeFamiliesCoverTheFinerClasses(t *testing.T) {
	old := Cascade{On: []string{"unavailable", "quota_exceeded", "auth"}}
	for _, r := range []string{"subscription_exhausted", "credits_exhausted", "auth_invalid", "auth_missing", "model_not_found"} {
		if !old.Allows(r) {
			t.Errorf("a family list must allow %q", r)
		}
	}
	if old.Allows("rate_limited") || old.Allows("error") {
		t.Error("a family list allowed a class outside it")
	}
	raw := []byte("version = 1\n[cascade]\non = [\"auth_missing\", \"credits_exhausted\"]\n")
	f, err := ParseBytes(raw, t.TempDir())
	if err != nil {
		t.Fatalf("finer reasons should validate: %v", err)
	}
	if !f.Cascade.Allows("auth_missing") || f.Cascade.Allows("auth_invalid") || f.Cascade.Allows("subscription_exhausted") {
		t.Errorf("a finer name must match only itself: %v", f.Cascade.On)
	}
}

func TestCascadeUsageThreshold(t *testing.T) {
	for _, n := range []int{-1, 101} {
		_, err := ParseBytes([]byte(fmt.Sprintf("version = 1\n[cascade]\nusage_threshold_percent = %d\n", n)), t.TempDir())
		if err == nil {
			t.Fatalf("invalid threshold %d accepted", n)
		}
	}
	for _, n := range []int{0, 1, 95, 100} {
		f, err := ParseBytes([]byte(fmt.Sprintf("version = 1\n[cascade]\nusage_threshold_percent = %d\n", n)), t.TempDir())
		if err != nil || f.Cascade.UsageThresholdPercent != n {
			t.Fatalf("threshold %d: config=%v err=%v", n, f, err)
		}
	}
}
