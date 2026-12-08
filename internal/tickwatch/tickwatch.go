// Package tickwatch notices a stretch with no scheduler ticks, so a stopped
// pinger or cron is reported instead of silent.
//
// GitHub Actions cron delivers only a small share of its ticks, so an instance
// leans on an external pinger (repository_dispatch) or a local daemon. When that
// pinger stops, nothing runs and nothing reports it. A tick cannot announce its
// own absence, so there are two readers of the tick history: the first tick
// after a long gap reports the gap (Check), and `doctor` reports a gap that is
// still open (OpenGap).
//
// Nothing here is committed. On GitHub Actions the history is the scheduler
// workflow's own run list (FetchRuns), read live from the API. On an operator
// machine (a local daemon or a shell) it is a small record in the gitignored
// state dir (RecordLocal), so it only ever describes ticks on that machine.
package tickwatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// LocalFile is the workspace-relative path of this machine's tick record. It
// sits in the gitignored state dir: it is never published.
const LocalFile = ".aeon/ticks.json"

const (
	// DefaultSilence is how long without a tick counts as silence when
	// scheduler.tick_silence_minutes is unset: well above the 15-minute cron
	// cadence, so ordinary cron drops do not alert.
	DefaultSilence = 2 * time.Hour
	// SummaryWindow is the span doctor and status summarise.
	SummaryWindow = 3 * 24 * time.Hour
	// OutageHold groups long gaps into one outage: a long gap that ended within
	// this long before the next silence began is the same outage, so a pinger
	// that stays down while cron trickles in is alerted once, not on every late
	// cron tick.
	OutageHold = 12 * time.Hour
	// keepFor and keepMax bound the local record. 400 ticks cover three days of
	// a 15-minute pinger plus cron.
	keepFor = SummaryWindow
	keepMax = 400
	// cadenceFactor and minIntervals scale the silence threshold to the
	// instance: an instance that is only ever ticked a few times a day is not
	// silent after two hours. minIntervals intervals must be known first.
	cadenceFactor = 4
	minIntervals  = 10
	// plannedFactor caps the scaled threshold at this many times the longest
	// gap the cron schedule plans (see Limit): ticks GitHub drops stretch the
	// median gap, and a threshold that followed them would never report a
	// lasting drop. 3x lets one dropped tick plus GitHub's usual lateness
	// pass on an hourly schedule; a second drop in a row alerts.
	plannedFactor = 3
	// runsPerPage is the run list page size (the API maximum).
	runsPerPage = 100
)

// ErrReplaced is returned (with the new tick recorded) when the local record
// could not be read and was replaced, so the gap history before it is gone.
var ErrReplaced = errors.New("tick record was unreadable and was replaced")

// Tick is one arrival at run-due.
type Tick struct {
	At     time.Time `json:"at"`
	Source string    `json:"source"`
}

// Source names what delivered the tick, from the GitHub event that started the
// job: schedule (Actions cron), dispatch (repository_dispatch, the pinger),
// manual (workflow_dispatch), or local (no GitHub event: a daemon or a shell).
// Any other event (push, ...) keeps its own lowercased name.
func Source(githubEvent string) string {
	switch strings.TrimSpace(githubEvent) {
	case "":
		return "local"
	case "schedule":
		return "schedule"
	case "repository_dispatch":
		return "dispatch"
	case "workflow_dispatch":
		return "manual"
	default:
		return strings.ToLower(strings.TrimSpace(githubEvent))
	}
}

// tickEvents are the run events that reach run-due in the instance workflow.
// Every other event (issues, pull_request, push, ...) is routed to run-event,
// which is not a scheduler tick, so a busy repository cannot hide a dead
// pinger behind its event traffic.
var tickEvents = map[string]bool{"schedule": true, "repository_dispatch": true, "workflow_dispatch": true}

// Silence is the configured threshold: minutes < 0 disables the check (a zero
// duration), 0 means DefaultSilence.
func Silence(minutes int) time.Duration {
	switch {
	case minutes < 0:
		return 0
	case minutes == 0:
		return DefaultSilence
	}
	return time.Duration(minutes) * time.Minute
}

// OnActions reports whether this process runs as a GitHub Actions job, the
// same test the runner uses to pick its executor.
func OnActions() bool { return os.Getenv("GITHUB_ACTIONS") == "true" }

// ---- local record (an operator machine) ----

type state struct {
	Version int    `json:"version"`
	Ticks   []Tick `json:"ticks"`
}

func localPath(workspace string) string {
	return filepath.Join(workspace, filepath.FromSlash(LocalFile))
}

// LoadLocal returns this machine's recorded ticks, oldest first. A missing
// record is empty, not an error.
func LoadLocal(workspace string) ([]Tick, error) {
	raw, err := os.ReadFile(localPath(workspace))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var s state
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", LocalFile, err)
	}
	sortTicks(s.Ticks)
	return s.Ticks, nil
}

// RecordLocal appends a tick to this machine's record and returns the record as
// it stood before this tick (oldest first), so the gap check sees the history
// before retention prunes it: after an outage longer than the retention window
// the pruned record would be too short to know the cadence from.
//
// A record that cannot be read is replaced rather than blocking the tick: the
// record is evidence, not state anything depends on. That returns ErrReplaced
// and no prior ticks, so the lost history is reported and raises no alert. A
// record that cannot be written returns the error and no prior ticks, so one gap
// is never reported again on every later tick.
func RecordLocal(workspace string, now time.Time, source string) ([]Tick, error) {
	prior, lerr := LoadLocal(workspace)
	if lerr != nil {
		prior = nil
	}
	ticks := append(append([]Tick(nil), prior...), Tick{At: now.UTC(), Source: source})
	if werr := writeLocal(workspace, ticks, now); werr != nil {
		return nil, werr
	}
	if lerr != nil {
		return nil, fmt.Errorf("%w: %v", ErrReplaced, lerr)
	}
	return prior, nil
}

// writeLocal stores the ticks in time order under the retention limits, one
// tick per line.
func writeLocal(workspace string, ticks []Tick, now time.Time) error {
	sortTicks(ticks)
	cutoff := now.Add(-keepFor)
	kept := make([]Tick, 0, len(ticks))
	for _, t := range ticks {
		if n := len(kept); n > 0 && kept[n-1].At.Equal(t.At) && kept[n-1].Source == t.Source {
			continue
		}
		if !t.At.Before(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) > keepMax {
		kept = kept[len(kept)-keepMax:]
	}
	var b strings.Builder
	b.WriteString("{\n  \"version\": 1,\n  \"ticks\": [")
	for i, t := range kept {
		line, err := json.Marshal(t)
		if err != nil {
			return err
		}
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString("\n    " + string(line))
	}
	if len(kept) > 0 {
		b.WriteString("\n  ")
	}
	b.WriteString("]\n}\n")
	p := localPath(workspace)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return ledger.WriteFileAtomic(p, []byte(b.String()), 0o644)
}

// sortTicks orders ticks oldest first, so a clock that stepped backwards cannot
// make an old tick the last one.
func sortTicks(ticks []Tick) {
	sort.SliceStable(ticks, func(i, j int) bool { return ticks[i].At.Before(ticks[j].At) })
}

// ---- Actions run list (a GitHub Actions job) ----

// Actions names the workflow whose runs are the tick history, and the run this
// job is.
type Actions struct {
	Repo     string // owner/name
	Workflow string // workflow file name, e.g. aeon.yml
	RunID    int64
}

// ActionsFromEnv reads the workflow and run from the job's default environment:
// GITHUB_REPOSITORY, GITHUB_WORKFLOW_REF
// (owner/repo/.github/workflows/aeon.yml@refs/heads/main) and GITHUB_RUN_ID.
// The workflow file falls back to aeon.yml, the template's name.
func ActionsFromEnv() (Actions, bool) {
	a := Actions{Repo: strings.TrimSpace(os.Getenv("GITHUB_REPOSITORY")), Workflow: "aeon.yml"}
	if ref := strings.TrimSpace(os.Getenv("GITHUB_WORKFLOW_REF")); ref != "" {
		if i := strings.Index(ref, "@"); i >= 0 {
			ref = ref[:i]
		}
		if f := path.Base(ref); strings.HasSuffix(f, ".yml") || strings.HasSuffix(f, ".yaml") {
			a.Workflow = f
		}
	}
	a.RunID, _ = strconv.ParseInt(strings.TrimSpace(os.Getenv("GITHUB_RUN_ID")), 10, 64)
	return a, a.Repo != ""
}

// isTick reports whether a listed run is an earlier scheduler tick: a run that
// reaches run-due (tickEvents) and is not this job.
func isTick(r gitpub.WorkflowRun, self int64) bool {
	if self != 0 && r.ID == self {
		return false
	}
	return tickEvents[r.Event] && !r.CreatedAt.IsZero()
}

// FetchRuns reads the scheduler workflow's run list and returns the ticks before
// this job (oldest first) and this job's own tick (ok false when the list does
// not show it). Only runs that reach run-due count (tickEvents); a run that
// later failed still counts, since this watches delivery and a failed job is
// already visible on its own. A run created after this job is left out.
//
// It reads pages newest first until the history reaches back cover before the
// newest earlier tick and holds enough intervals to know the cadence, or after
// maxPages pages. Every call is bounded by ctx; an error means no history.
func FetchRuns(ctx context.Context, lister gitpub.RunLister, a Actions, cover time.Duration, maxPages int) (prior []Tick, self Tick, ok bool, err error) {
	var runs []gitpub.WorkflowRun
	for page := 1; page <= maxPages; page++ {
		got, err := lister.WorkflowRunsPage(ctx, a.Repo, a.Workflow, page, runsPerPage)
		if err != nil {
			return nil, Tick{}, false, err
		}
		runs = append(runs, got...)
		if len(got) < runsPerPage || covered(runs, a.RunID, cover) {
			break
		}
	}
	for _, r := range runs {
		if a.RunID != 0 && r.ID == a.RunID && !r.CreatedAt.IsZero() {
			self, ok = Tick{At: r.CreatedAt.UTC(), Source: Source(r.Event)}, true
		}
	}
	for _, r := range runs {
		if !isTick(r, a.RunID) || (ok && r.CreatedAt.After(self.At)) {
			continue
		}
		prior = append(prior, Tick{At: r.CreatedAt.UTC(), Source: Source(r.Event)})
	}
	sortTicks(prior)
	return prior, self, ok, nil
}

// covered reports whether runs already reach back cover before the newest
// earlier tick, with enough intervals to judge the cadence.
func covered(runs []gitpub.WorkflowRun, self int64, cover time.Duration) bool {
	var newest, oldest time.Time
	n := 0
	for _, r := range runs {
		if !isTick(r, self) {
			continue
		}
		n++
		if newest.IsZero() || r.CreatedAt.After(newest) {
			newest = r.CreatedAt
		}
		if oldest.IsZero() || r.CreatedAt.Before(oldest) {
			oldest = r.CreatedAt
		}
	}
	return n > minIntervals && !oldest.After(newest.Add(-cover))
}

// History is the tick history doctor and status read: the Actions run list in
// an Actions job (live), this machine's local record otherwise.
func History(ctx context.Context, lister gitpub.RunLister, workspace string) (ticks []Tick, live bool, err error) {
	if !OnActions() {
		ticks, err = LoadLocal(workspace)
		return ticks, false, err
	}
	a, ok := ActionsFromEnv()
	if !ok {
		return nil, true, fmt.Errorf("GITHUB_REPOSITORY is not set")
	}
	prior, self, have, err := FetchRuns(ctx, lister, a, SummaryWindow, 8)
	if err != nil {
		return nil, true, err
	}
	if have {
		prior = append(prior, self)
	}
	return prior, true, nil
}

// ---- reading a history ----

// Origin names where a history came from, for doctor and status output.
func Origin(live bool) string {
	if live {
		return "Actions run list"
	}
	return "this machine's local record"
}

// Limit is the silence threshold in force: the configured one, raised to a
// multiple of the instance's typical tick interval (the median over the
// history). An instance that only ever ticks a few times a day, on cron alone,
// is then not reported as silent after two hours, while a 15-minute pinger
// keeps the configured limit. planned is the longest gap the workflow's cron
// schedule plans (due.PlannedGap; zero when unknown, e.g. off Actions): the
// raised threshold never goes past plannedFactor times it (or the configured
// limit, if that is longer), because the observed median also grows when
// GitHub drops ticks, and must not hide the drop it should report. Until
// enough ticks are known to judge the cadence it returns zero (no alert)
// rather than guess, so a new instance is quiet at first. A zero configured
// limit stays zero (disabled).
func Limit(ticks []Tick, configured, planned time.Duration) time.Duration {
	if configured <= 0 || len(ticks) < minIntervals+1 {
		return 0
	}
	gaps := make([]time.Duration, 0, len(ticks)-1)
	for i := 1; i < len(ticks); i++ {
		gaps = append(gaps, ticks[i].At.Sub(ticks[i-1].At))
	}
	sort.Slice(gaps, func(i, j int) bool { return gaps[i] < gaps[j] })
	limit := configured
	if scaled := cadenceFactor * gaps[len(gaps)/2]; scaled > limit {
		limit = scaled
	}
	if planned > 0 {
		if ceiling := max(configured, plannedFactor*planned); limit > ceiling {
			limit = ceiling
		}
	}
	return limit
}

// Alert is a silent stretch that the tick at At just ended.
type Alert struct {
	Prev   Tick          // the last tick before the silence
	At     time.Time     // this tick
	Source string        // what delivered this tick
	Gap    time.Duration // At - Prev.At
}

// Key names the outage for de-duplication: the start of the silence. It is a
// valid outbox item id.
func (a Alert) Key() string { return "tick-silence-" + a.Prev.At.UTC().Format("20060102T150405Z") }

// Body is the alert text. It names what delivered this tick without claiming
// the source that went quiet is back: during a pinger outage a late cron tick
// ends the gap while the pinger is still down.
func (a Alert) Body() string {
	return fmt.Sprintf("no scheduler tick for %s, from %s (last tick, via %s) to %s (this tick, via %s). "+
		"Whatever stopped delivering may still be down; further long gaps within %dh count as the same outage and are not alerted again unless they are longer than that.",
		a.Gap.Round(time.Minute), a.Prev.At.UTC().Format("2006-01-02 15:04 MST"), a.Prev.Source,
		a.At.UTC().Format("2006-01-02 15:04 MST"), a.Source, int(OutageHold.Hours()))
}

// Check decides whether the tick at now ends a silent stretch worth an alert.
// prior is the history before this tick, oldest first. It alerts when the gap
// since the last earlier tick is longer than the threshold (Limit), unless a
// long gap already ended within OutageHold before this silence began: that is
// the same outage, so an outage alerts once however many late ticks trickle
// through it. A gap longer than OutageHold itself always alerts: otherwise an
// instance whose every cron gap is over the limit would chain the hold forever
// and never report even a full day with no tick.
func Check(prior []Tick, now time.Time, source string, configured, planned time.Duration) (Alert, bool) {
	limit := Limit(prior, configured, planned)
	if limit <= 0 || len(prior) == 0 {
		return Alert{}, false
	}
	prev := prior[len(prior)-1]
	gap := now.Sub(prev.At)
	if gap <= limit {
		return Alert{}, false
	}
	hold := prev.At.Add(-OutageHold)
	for i := 1; i < len(prior) && gap <= OutageHold; i++ {
		if !prior[i].At.Before(hold) && prior[i].At.Sub(prior[i-1].At) > limit {
			return Alert{}, false
		}
	}
	return Alert{Prev: prev, At: now, Source: source, Gap: gap}, true
}

// OpenGap reports a gap that is still open: the last tick is older than limit.
// ok is false when ticks are fresh, when there is no history, or when the check
// is disabled.
func OpenGap(ticks []Tick, now time.Time, limit time.Duration) (last Tick, silent time.Duration, ok bool) {
	if len(ticks) == 0 || limit <= 0 {
		return Tick{}, 0, false
	}
	last = ticks[len(ticks)-1]
	silent = now.Sub(last.At)
	return last, silent, silent > limit
}

// Summary is what the history shows over a window, for status output.
type Summary struct {
	Count    int
	BySource map[string]int
	Longest  time.Duration
}

// Summarize counts ticks by source over the window and finds the longest gap.
func Summarize(ticks []Tick, now time.Time, window time.Duration) Summary {
	out := Summary{BySource: map[string]int{}}
	var prev *Tick
	for i := range ticks {
		t := ticks[i]
		if now.Sub(t.At) > window {
			continue
		}
		out.Count++
		out.BySource[t.Source]++
		if prev != nil {
			if d := t.At.Sub(prev.At); d > out.Longest {
				out.Longest = d
			}
		}
		prev = &ticks[i]
	}
	return out
}

// Line renders a summary as one line, sources in a stable order.
func (s Summary) Line() string {
	if s.Count == 0 {
		return "no ticks recorded"
	}
	names := make([]string, 0, len(s.BySource))
	for k := range s.BySource {
		names = append(names, k)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, k := range names {
		parts = append(parts, fmt.Sprintf("%s %d", k, s.BySource[k]))
	}
	return fmt.Sprintf("%d tick(s) (%s), longest gap %s", s.Count, strings.Join(parts, ", "), s.Longest.Round(time.Minute))
}
