package providerpause

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var t0 = time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

func TestRetryAfter(t *testing.T) {
	for _, c := range []struct {
		text, class string
		want        time.Duration
	}{
		{"429 rate limit", RateLimited, 10 * time.Minute},
		{"credit balance too low", QuotaExceeded, 30 * time.Minute},
		{"429 too many requests. retry-after: 90", RateLimited, 90 * time.Second},
		{"rate limit reached, try again in 20 minutes", RateLimited, 20 * time.Minute},
		{"usage limit reached. try again in 2h13m", QuotaExceeded, 2*time.Hour + 13*time.Minute},
		{"Rate limit: please wait 1 hour and 5 minutes", RateLimited, 65 * time.Minute},
		{"retry after 5s", RateLimited, time.Minute},
		{"usage limit; resets in 400 hours", QuotaExceeded, 24 * time.Hour},
		{"429 and no hint here, 7 apples", RateLimited, 10 * time.Minute},
		// A request id near the words is not a wait: this read as 13h23m.
		{"429 Too Many Requests. Please try again later. request_id: 48213", RateLimited, 10 * time.Minute},
		{"rate limited, wait 30 for the window", RateLimited, 10 * time.Minute},
		{"please try again in 3 weeks 4 days", QuotaExceeded, 24 * time.Hour},
		{"try again in 2 days", QuotaExceeded, 24 * time.Hour},
		{"try again in 99999999999999999999 hours", QuotaExceeded, 24 * time.Hour},
		{"retry-after: 1e400", RateLimited, 10 * time.Minute},
		{"retry-after: 3 minutes", RateLimited, 3 * time.Minute},
		{"try again in -5 minutes", RateLimited, 10 * time.Minute},
		// Provider messages end in a period.
		{"Rate limit reached. Please try again in 20 minutes.", RateLimited, 20 * time.Minute},
		{"429 Too Many Requests. Retry-After: 120.", RateLimited, 2 * time.Minute},
		{"usage limit. try again in 2h13m.", QuotaExceeded, 2*time.Hour + 13*time.Minute},
		{"try again in 1.5.3 hours", RateLimited, 10 * time.Minute},
	} {
		if got := RetryAfter(c.text, c.class); got != c.want {
			t.Errorf("RetryAfter(%q, %s) = %v, want %v", c.text, c.class, got, c.want)
		}
	}
}

func TestSetCheckAndExpiry(t *testing.T) {
	ws := t.TempDir()
	if _, ok := Check(ws, "openai-codex", t0); ok {
		t.Fatal("nothing is paused yet")
	}
	if err := Set(ws, "openai-codex", RateLimited, t0.Add(10*time.Minute), t0); err != nil {
		t.Fatal(err)
	}
	e, ok := Check(ws, "openai-codex", t0.Add(9*time.Minute))
	if !ok || e.Reason != RateLimited || !e.Until.Equal(t0.Add(10*time.Minute)) {
		t.Fatalf("entry = %+v ok=%v", e, ok)
	}
	if _, ok := Check(ws, "openai-codex", t0.Add(10*time.Minute)); ok {
		t.Fatal("the pause must end at its time")
	}
	if _, ok := Check(ws, "anthropic", t0); ok {
		t.Fatal("another provider is not paused")
	}
}

func TestSetKeepsTheLaterPauseAndDropsExpiredOnes(t *testing.T) {
	ws := t.TempDir()
	Set(ws, "a", RateLimited, t0.Add(time.Hour), t0)
	Set(ws, "b", RateLimited, t0.Add(time.Minute), t0)
	Set(ws, "a", RateLimited, t0.Add(5*time.Minute), t0.Add(2*time.Minute))
	if e, _ := Check(ws, "a", t0.Add(30*time.Minute)); !e.Until.Equal(t0.Add(time.Hour)) {
		t.Fatalf("a shorter new pause shortened an existing one: %+v", e)
	}
	raw, _ := os.ReadFile(filepath.Join(ws, filepath.FromSlash(File)))
	var onDisk map[string]Entry
	if json.Unmarshal(raw, &onDisk) != nil {
		t.Fatalf("record = %s", raw)
	}
	if _, ok := onDisk["b"]; ok {
		t.Fatal("an expired entry was kept")
	}
	if got := Active(ws, t0.Add(3*time.Minute)); len(got) != 1 {
		t.Fatalf("active = %v", got)
	}
}

func TestUnreadableRecordPausesNothing(t *testing.T) {
	ws := t.TempDir()
	p := filepath.Join(ws, filepath.FromSlash(File))
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, []byte("{broken"), 0o644)
	if _, ok := Check(ws, "a", t0); ok {
		t.Fatal("a corrupt record must not pause anything")
	}
	if err := Set(ws, "a", RateLimited, t0.Add(time.Hour), t0); err != nil {
		t.Fatal(err)
	}
	if _, ok := Check(ws, "a", t0); !ok {
		t.Fatal("Set must replace a corrupt record")
	}
}

func TestRecordCannotPauseLongerThanTheEngineWould(t *testing.T) {
	ws := t.TempDir()
	p := filepath.Join(ws, filepath.FromSlash(File))
	os.MkdirAll(filepath.Dir(p), 0o755)
	// A skill can write the record. Neither a pause far in the future nor one
	// that claims to start in the future may hold a provider past maxPause.
	os.WriteFile(p, []byte(`{
  "a": {"until": "2999-01-01T00:00:00Z", "reason": "rate_limited", "since": "2026-10-03T12:00:00Z"},
  "b": {"until": "2999-01-01T00:00:00Z", "reason": "rate_limited", "since": "2999-01-01T00:00:00Z"},
  "c": {"until": "2999-01-01T00:00:00Z", "reason": "rate_limited"}
}`), 0o644)
	if e, ok := Check(ws, "a", t0.Add(time.Hour)); !ok || !e.Until.Equal(t0.Add(maxPause)) {
		t.Fatalf("a: entry = %+v ok=%v, want capped at since+maxPause", e, ok)
	}
	if _, ok := Check(ws, "a", t0.Add(maxPause)); ok {
		t.Fatal("a: the pause outlived maxPause")
	}
	if _, ok := Check(ws, "b", t0); ok {
		t.Fatal("b: an entry starting in the future paused a provider")
	}
	if _, ok := Check(ws, "c", t0); ok {
		t.Fatal("c: an entry with no start paused a provider")
	}
	// A small skew between a local daemon and a runner is still honoured.
	if err := Set(ws, "d", RateLimited, t0.Add(10*time.Minute), t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, ok := Check(ws, "d", t0); !ok {
		t.Fatal("d: a pause set by a clock one minute ahead was ignored")
	}
}

func TestSetKeepsTheOlderStartWithTheOlderPause(t *testing.T) {
	ws := t.TempDir()
	Set(ws, "a", QuotaExceeded, t0.Add(20*time.Hour), t0)
	Set(ws, "a", RateLimited, t0.Add(19*time.Hour), t0.Add(10*time.Hour))
	e, ok := Check(ws, "a", t0.Add(19*time.Hour+30*time.Minute))
	if !ok || !e.Since.Equal(t0) || e.Reason != QuotaExceeded {
		t.Fatalf("entry = %+v ok=%v, want the older pause kept whole", e, ok)
	}
}

// TestMergeUnionsBothSidesAndKeepsTheLaterPause pins the conflict merge two
// writers (a local daemon and an Actions run) need: every provider from both
// sides, the later pause kept whole for a provider on both, the read-time
// checks applied to each side, and the record written exactly as Set writes it.
func TestMergeUnionsBothSidesAndKeepsTheLaterPause(t *testing.T) {
	ours := []byte(`{
  "anthropic": {"until": "2026-10-03T14:00:00Z", "reason": "rate_limited", "since": "2026-10-03T11:00:00Z"},
  "openai-codex": {"until": "2026-10-03T13:00:00Z", "reason": "rate_limited", "since": "2026-10-03T11:30:00Z"},
  "expired": {"until": "2026-10-03T11:00:00Z", "reason": "rate_limited", "since": "2026-10-03T10:00:00Z"},
  "future": {"until": "2999-01-01T00:00:00Z", "reason": "rate_limited", "since": "2999-01-01T00:00:00Z"}
}`)
	theirs := []byte(`{
  "anthropic": {"until": "2026-10-03T15:00:00Z", "reason": "quota_exceeded", "since": "2026-10-03T11:45:00Z"},
  "openai-codex": {"until": "2026-10-03T12:30:00Z", "reason": "quota_exceeded", "since": "2026-10-03T11:50:00Z"},
  "kimi-code": {"until": "2999-01-01T00:00:00Z", "reason": "quota_exceeded", "since": "2026-10-03T11:00:00Z"}
}`)
	ws := t.TempDir()
	if err := Merge(ws, ours, theirs, t0); err != nil {
		t.Fatal(err)
	}
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	want := map[string]Entry{
		// On both sides: theirs has the later Until, kept whole.
		"anthropic": {Until: at("2026-10-03T15:00:00Z"), Reason: QuotaExceeded, Since: at("2026-10-03T11:45:00Z")},
		// On both sides: ours has the later Until, kept whole.
		"openai-codex": {Until: at("2026-10-03T13:00:00Z"), Reason: RateLimited, Since: at("2026-10-03T11:30:00Z")},
		// Only on theirs, capped at Since+maxPause like a read would.
		"kimi-code": {Until: at("2026-10-04T11:00:00Z"), Reason: QuotaExceeded, Since: at("2026-10-03T11:00:00Z")},
	}
	raw, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(File)))
	if err != nil {
		t.Fatal(err)
	}
	wantRaw, _ := json.MarshalIndent(want, "", "  ")
	if string(raw) != string(wantRaw)+"\n" {
		t.Fatalf("merged record =\n%s\nwant\n%s", raw, wantRaw)
	}
}

// TestMergeTreatsAnUnreadableSideAsEmpty pins that a side that does not parse
// (or is missing, as when one side deleted the record) pauses nothing, the same
// as a read of it would, and the other side survives.
func TestMergeTreatsAnUnreadableSideAsEmpty(t *testing.T) {
	ws := t.TempDir()
	good := []byte(`{"a": {"until": "2026-10-03T13:00:00Z", "reason": "rate_limited", "since": "2026-10-03T12:00:00Z"}}`)
	for _, other := range [][]byte{nil, []byte("{broken")} {
		if err := Merge(ws, other, good, t0); err != nil {
			t.Fatal(err)
		}
		if got := Active(ws, t0); len(got) != 1 {
			t.Fatalf("active = %v, want only a", got)
		}
	}
}
