// Package providerpause remembers that a model provider is rate limited or out
// of quota, so later runs do not fire into the same wall.
//
// A rate limit or an exhausted quota is the provider's state, not the skill's.
// Counted as a skill failure it trips the skill's circuit breaker and silences
// the skill for hours, while every tick until the limit lifts still spends a
// request to learn what the last one already said. The record is committed with
// the workspace so a stateless Actions runner sees it on the next tick.
package providerpause

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// File is the workspace-relative path of the record. The engine writes it
// during a run, so scope treats it as engine-owned.
const File = "memory/provider-pause.json"

const (
	// The omp failure classes that pause a provider (see omp.Classify).
	RateLimited           = "rate_limited"
	QuotaExceeded         = "quota_exceeded"
	SubscriptionExhausted = "subscription_exhausted"
	CreditsExhausted      = "credits_exhausted"
	AuthInvalid           = "auth_invalid"
	AuthMissing           = "auth_missing"

	defaultRateLimit = 10 * time.Minute
	defaultQuota     = 30 * time.Minute
	// Credit and a credential do not come back by themselves: hold the provider
	// long enough that a dead key is not retried every tick, short enough that
	// a fix the operator made without clearing the pause is picked up the same
	// day.
	defaultCredits = 6 * time.Hour
	defaultAuth    = 6 * time.Hour
	// minPause and maxPause bound whatever the error text claims; a longer
	// limit (a monthly quota) is shown by doctor for the operator to act on.
	minPause = time.Minute
	maxPause = 24 * time.Hour
	// clockSkew is how far ahead of this clock an entry's Since may sit (a local
	// daemon and an Actions runner share the record) before it is distrusted.
	clockSkew = 5 * time.Minute
)

// Entry is one paused provider.
type Entry struct {
	Until  time.Time `json:"until"`
	Reason string    `json:"reason"`
	Since  time.Time `json:"since"`
}

func path(workspace string) string {
	return filepath.Join(workspace, filepath.FromSlash(File))
}

// load returns the entries still paused at now.
func load(workspace string, now time.Time) map[string]Entry {
	raw, err := os.ReadFile(path(workspace))
	if err != nil {
		return map[string]Entry{}
	}
	return parse(raw, now)
}

// parse returns the entries in a record that are still paused at now. The
// record is engine-owned but lives in the workspace a skill can write, so it is
// not trusted as written: an entry is capped at maxPause past its Since, and one
// whose Since is in the future is dropped, so a hand- or skill-written record
// cannot pause a provider for longer than the engine itself ever would. A record
// that does not parse pauses nothing.
func parse(raw []byte, now time.Time) map[string]Entry {
	in := map[string]Entry{}
	if json.Unmarshal(raw, &in) != nil {
		return map[string]Entry{}
	}
	out := map[string]Entry{}
	for p, e := range in {
		if e.Since.After(now.Add(clockSkew)) {
			continue
		}
		if limit := e.Since.Add(maxPause); e.Until.After(limit) {
			e.Until = limit
		}
		if now.Before(e.Until) {
			out[p] = e
		}
	}
	return out
}

// Check reports whether provider is paused at now.
func Check(workspace, provider string, now time.Time) (Entry, bool) {
	e, ok := load(workspace, now)[provider]
	return e, ok
}

// Active lists every provider paused at now.
func Active(workspace string, now time.Time) map[string]Entry {
	return load(workspace, now)
}

// Set pauses provider until the given time. It keeps the later of an existing
// pause and the new one, and drops expired entries so the record stays small.
func Set(workspace, provider, reason string, until, now time.Time) error {
	if provider == "" {
		return nil
	}
	m := load(workspace, now)
	if old, ok := m[provider]; !ok || !old.Until.After(until) {
		m[provider] = Entry{Until: until.UTC(), Reason: reason, Since: now.UTC()}
	}
	return write(workspace, m)
}

// Clear lifts provider's pause, as a successful run on it proves it works
// again. It writes only when there was a pause to lift.
func Clear(workspace, provider string, now time.Time) error {
	m := load(workspace, now)
	if _, ok := m[provider]; !ok {
		return nil
	}
	delete(m, provider)
	return write(workspace, m)
}

// Merge writes the union of two versions of the record, as a git conflict on it
// leaves them (a local daemon and an Actions run each paused a provider from
// the same base). Each side is read as load reads the record, so the merge
// cannot keep an entry a read would ignore or hold one past its cap, and
// expired entries are dropped as Set drops them. For a provider on both sides
// the later pause is kept whole, as Set keeps it; on a tie ours stays. A side
// that is missing or does not parse pauses nothing.
func Merge(workspace string, ours, theirs []byte, now time.Time) error {
	m := parse(ours, now)
	for p, e := range parse(theirs, now) {
		if old, ok := m[p]; !ok || e.Until.After(old.Until) {
			m[p] = e
		}
	}
	return write(workspace, m)
}

// write stores the record: indented JSON with a trailing newline, atomically.
func write(workspace string, m map[string]Entry) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path(workspace)), 0o755); err != nil {
		return err
	}
	return ledger.WriteFileAtomic(path(workspace), append(raw, '\n'), 0o644)
}

var (
	// A Retry-After header: the value follows directly, bare digits are seconds.
	headerHint = regexp.MustCompile(`retry[- ]after\s*[:=]?\s*(\d+(?:\.\d+)?)\s*(hours?|hrs?|h|minutes?|mins?|m|seconds?|secs?|s|days?|d|weeks?|w)?`)
	// A sentence: the wait follows the phrase and every number in it must carry
	// a unit (see parseHint), so a request id or a count near the words cannot be
	// read as a duration.
	phraseHint = regexp.MustCompile(`(?:try again(?: in| after)?|resets? in|available again in|wait(?: for)?)\s+(\d.*)`)
	pairHint   = regexp.MustCompile(`^\s*(?:and\s+|,\s*)?(\d+(?:\.\d+)?)\s*(hours?|hrs?|h|minutes?|mins?|m|seconds?|secs?|s|days?|d|weeks?|w)`)
)

// Pauses reports whether a failure of class pauses its provider: a rate limit,
// a used-up quota, subscription or credit, and a missing or rejected
// credential. Each is the provider's state, not the skill's.
func Pauses(class string) bool {
	switch class {
	case RateLimited, QuotaExceeded, SubscriptionExhausted, CreditsExhausted, AuthInvalid, AuthMissing:
		return true
	}
	return false
}

// RetryAfter is how long to pause after a failure of the given class: what the
// error text says (a Retry-After header, "try again in 2h13m") when it says,
// else a default for the class, always within [minPause, maxPause]. A
// credential failure ignores the text: no wait fixes a dead key.
func RetryAfter(errText, class string) time.Duration {
	d := defaultRateLimit
	switch class {
	case QuotaExceeded, SubscriptionExhausted:
		d = defaultQuota
	case CreditsExhausted:
		d = defaultCredits
	case AuthInvalid, AuthMissing:
		return defaultAuth
	}
	s := strings.ToLower(errText)
	if loc := headerHint.FindStringSubmatchIndex(s); loc != nil && terminated(s, loc[1]) {
		if n, err := strconv.ParseFloat(s[loc[2]:loc[3]], 64); err == nil {
			u := "s"
			if loc[4] >= 0 {
				u = s[loc[4]:loc[5]]
			}
			d = scale(n, unit(u))
		}
	} else if m := phraseHint.FindStringSubmatch(s); m != nil {
		if h := parseHint(m[1]); h > 0 {
			d = h
		}
	}
	switch {
	case d < minPause:
		return minPause
	case d > maxPause:
		return maxPause
	}
	return d
}

// parseHint reads "2h13m", "20 minutes" or "1 hour and 5 minutes" from the
// start of tail; every number needs its unit, and a unit must end where the
// text does or at a non-letter ("30 sessions" is not 30 seconds).
func parseHint(tail string) time.Duration {
	var total time.Duration
	for i := 0; i < 4; i++ {
		loc := pairHint.FindStringSubmatchIndex(tail)
		if loc == nil || !terminated(tail, loc[1]) {
			break
		}
		n, err := strconv.ParseFloat(tail[loc[2]:loc[3]], 64)
		if err != nil {
			break
		}
		total += scale(n, unit(tail[loc[4]:loc[5]]))
		if total >= maxPause {
			return maxPause
		}
		tail = tail[loc[1]:]
	}
	return total
}

// terminated reports whether the text at end does not continue a word or a
// number, so "5m" ends a quantity but "5mb" and "1e400" do not. A period ends it
// too, unless a digit follows ("20 minutes." is a sentence, "1.5.3" is not).
func terminated(s string, end int) bool {
	if end >= len(s) {
		return true
	}
	c := s[end]
	if c == '.' {
		return !(end+1 < len(s) && s[end+1] >= '0' && s[end+1] <= '9')
	}
	return !(c >= 'a' && c <= 'z')
}

// scale is n units as a Duration, capped at maxPause before the conversion so
// a huge or non-finite number cannot overflow it.
func scale(n float64, u time.Duration) time.Duration {
	if !(n >= 0) || n*float64(u) >= float64(maxPause) {
		return maxPause
	}
	return time.Duration(n * float64(u))
}

func unit(u string) time.Duration {
	switch {
	case strings.HasPrefix(u, "w"):
		return 7 * 24 * time.Hour
	case strings.HasPrefix(u, "d"):
		return 24 * time.Hour
	case strings.HasPrefix(u, "h"):
		return time.Hour
	case strings.HasPrefix(u, "m"):
		return time.Minute
	}
	return time.Second
}
