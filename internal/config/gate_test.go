package config

import (
	"testing"
	"time"
)

// TestCascadeAllows pins the §7 rule: cascade fires only on the declared
// transient reasons, never on empty/unlisted ones (so a skill bug or policy
// denial does not silently switch providers).
func TestCascadeAllows(t *testing.T) {
	c := Cascade{On: []string{"rate_limited", "quota_exceeded", "timeout"}}
	for _, r := range []string{"rate_limited", "quota_exceeded", "timeout"} {
		if !c.Allows(r) {
			t.Errorf("cascade should allow %q", r)
		}
	}
	for _, r := range []string{"", "unavailable", "policy_denied", "skill_bug", "invalid_prompt"} {
		if c.Allows(r) {
			t.Errorf("cascade must NOT allow %q", r)
		}
	}
}

func TestSubscriptionConfigured(t *testing.T) {
	if (Subscription{}).Configured() {
		t.Error("zero subscription is not configured")
	}
	for _, s := range []Subscription{
		{Provider: "anthropic"},
		{RenewalDate: "2026-09-15"},
		{UsageTargetPercent: 80},
	} {
		if !s.Configured() {
			t.Errorf("%+v should be configured", s)
		}
	}
}

func TestPrimarySubscription(t *testing.T) {
	if got := (&File{}).PrimarySubscription(); got != (Subscription{}) {
		t.Errorf("nil map returns zero, got %+v", got)
	}
	f := &File{Subscriptions: map[string]Subscription{
		"primary": {Provider: "anthropic"},
		"other":   {Provider: "openrouter"},
	}}
	if got := f.PrimarySubscription(); got.Provider != "anthropic" {
		t.Errorf("primary preferred, got %+v", got)
	}
	only := &File{Subscriptions: map[string]Subscription{"solo": {Provider: "xai"}}}
	if got := only.PrimarySubscription(); got.Provider != "xai" {
		t.Errorf("single non-primary sub returned, got %+v", got)
	}
}

// TestNearRenewal pins the §4 renewal window: true only inside the window and
// before the renewal instant, false for empty/malformed/out-of-window dates.
func TestNearRenewal(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	win := 72 * time.Hour

	if NearRenewal(Subscription{}, now, win) {
		t.Error("no renewal date is never near")
	}
	if NearRenewal(Subscription{RenewalDate: "not-a-date"}, now, win) {
		t.Error("malformed renewal date is never near")
	}
	if !NearRenewal(Subscription{RenewalDate: "2026-06-03"}, now, win) {
		t.Error("renewal in ~1.5d is within a 72h window")
	}
	if NearRenewal(Subscription{RenewalDate: "2026-06-10"}, now, win) {
		t.Error("renewal 9d out is not near")
	}
	if NearRenewal(Subscription{RenewalDate: "2026-05-30"}, now, win) {
		t.Error("a past renewal is not near")
	}
}
