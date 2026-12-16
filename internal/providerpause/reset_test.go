package providerpause

import (
	"strconv"
	"testing"
	"time"
)

func TestUntilReadsTheResetTime(t *testing.T) {
	for _, c := range []struct {
		text, class string
		want        time.Time
	}{
		// Claude's subscription error: the window's end after a bar.
		{"Claude AI usage limit reached|" + unix(t0.Add(3*time.Hour)), SubscriptionExhausted, t0.Add(3 * time.Hour)},
		// Codex's usage_limit_reached body.
		{`{"error":{"type":"usage_limit_reached","resets_at":` + unix(t0.Add(2*time.Hour)) + `}}`, SubscriptionExhausted, t0.Add(2 * time.Hour)},
		{`{"error":{"type":"usage_limit_reached","resets_in_seconds":5400}}`, SubscriptionExhausted, t0.Add(90 * time.Minute)},
		// omp's own "the provider asked for a longer wait than I retry".
		{"Provider requested 1800000ms wait, exceeds retry.maxDelayMs (300000ms). Original error: usage_limit_reached", SubscriptionExhausted, t0.Add(30 * time.Minute)},
		{"usage limit; resets at 2026-10-03T18:30:00Z", SubscriptionExhausted, t0.Add(6*time.Hour + 30*time.Minute)},
		// Claude Code's wall-clock reset, in the zone it names (t0 is 08:00 in New York).
		{"Your limit will reset at 3pm (America/New_York)", SubscriptionExhausted, t0.Add(7 * time.Hour)},
		{"5-hour limit reached - resets 1:30pm", SubscriptionExhausted, t0.Add(90 * time.Minute)},
		// A wall-clock time already past today is tomorrow's.
		{"usage limit reached, resets 11am", SubscriptionExhausted, t0.Add(23 * time.Hour)},
		// A reset in the past or none at all falls back to the class default.
		{"Claude AI usage limit reached|" + unix(t0.Add(-time.Hour)), SubscriptionExhausted, t0.Add(30 * time.Minute)},
		{"usage limit reached", SubscriptionExhausted, t0.Add(30 * time.Minute)},
		// A reset past the cap is held at the cap.
		{"Claude AI usage limit reached|" + unix(t0.Add(72*time.Hour)), SubscriptionExhausted, t0.Add(24 * time.Hour)},
		// Credit and credentials have their own defaults; a credential ignores
		// any wait in the text.
		{"402 Insufficient credits", CreditsExhausted, t0.Add(6 * time.Hour)},
		{"401 invalid x-api-key. try again in 5 minutes", AuthInvalid, t0.Add(6 * time.Hour)},
		{"No API key found for anthropic|" + unix(t0.Add(time.Hour)), AuthMissing, t0.Add(6 * time.Hour)},
		{"429 rate limit. Provider requested 120000ms wait", RateLimited, t0.Add(2 * time.Minute)},
	} {
		if got := Until(c.text, c.class, t0); !got.Equal(c.want) {
			t.Errorf("Until(%q, %s) = %v, want %v", c.text, c.class, got, c.want)
		}
	}
}

func unix(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) }

func TestPausesTheProviderClasses(t *testing.T) {
	for class, want := range map[string]bool{
		RateLimited: true, QuotaExceeded: true, SubscriptionExhausted: true, CreditsExhausted: true,
		AuthInvalid: true, AuthMissing: true,
		"model_not_found": false, "unavailable": false, "timeout": false, "error": false, "auth": false,
	} {
		if got := Pauses(class); got != want {
			t.Errorf("Pauses(%s) = %v, want %v", class, got, want)
		}
	}
}

func TestClearLiftsOnlyThatProvider(t *testing.T) {
	ws := t.TempDir()
	if err := Clear(ws, "anthropic", t0); err != nil {
		t.Fatal(err)
	}
	if got := Active(ws, t0); len(got) != 0 {
		t.Fatalf("clearing nothing paused something: %v", got)
	}
	Set(ws, "anthropic", AuthInvalid, t0.Add(6*time.Hour), t0)
	Set(ws, "openrouter", CreditsExhausted, t0.Add(6*time.Hour), t0)
	if err := Clear(ws, "anthropic", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, ok := Check(ws, "anthropic", t0.Add(time.Minute)); ok {
		t.Fatal("anthropic is still paused")
	}
	if _, ok := Check(ws, "openrouter", t0.Add(time.Minute)); !ok {
		t.Fatal("clearing anthropic lifted openrouter too")
	}
}

func TestAlertsAreRememberedUntilTheProviderRecovers(t *testing.T) {
	ws := t.TempDir()
	if Alerted(ws, "anthropic", AuthInvalid) {
		t.Fatal("nothing alerted yet")
	}
	if err := MarkAlerted(ws, "anthropic", AuthInvalid, t0); err != nil {
		t.Fatal(err)
	}
	MarkAlerted(ws, "openrouter", CreditsExhausted, t0)
	if !Alerted(ws, "anthropic", AuthInvalid) || Alerted(ws, "anthropic", AuthMissing) {
		t.Fatal("the alert is per provider and class")
	}
	if err := ClearAlerts(ws, "anthropic"); err != nil {
		t.Fatal(err)
	}
	if Alerted(ws, "anthropic", AuthInvalid) || !Alerted(ws, "openrouter", CreditsExhausted) {
		t.Fatal("recovery must forget only that provider's alerts")
	}
}

func TestMergeAlertsUnionsBothSides(t *testing.T) {
	ws := t.TempDir()
	ours := []byte(`{"anthropic auth_invalid": "2026-10-03T12:00:00Z"}`)
	theirs := []byte(`{"anthropic auth_invalid": "2026-10-03T11:00:00Z", "openrouter credits_exhausted": "2026-10-03T12:30:00Z"}`)
	if err := MergeAlerts(ws, ours, theirs); err != nil {
		t.Fatal(err)
	}
	if !Alerted(ws, "anthropic", AuthInvalid) || !Alerted(ws, "openrouter", CreditsExhausted) {
		t.Fatal("a side was dropped")
	}
	if err := MergeAlerts(ws, []byte("{broken"), nil); err != nil {
		t.Fatal(err)
	}
	if Alerted(ws, "anthropic", AuthInvalid) {
		t.Fatal("two unreadable sides must merge to nothing")
	}
}
