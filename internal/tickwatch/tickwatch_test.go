package tickwatch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/gitpub"
)

var t0 = time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

// every returns n ticks spaced by step, the first at start.
func every(start time.Time, n int, step time.Duration, source string) []Tick {
	out := make([]Tick, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, Tick{At: start.Add(time.Duration(i) * step), Source: source})
	}
	return out
}

func TestSourceNamesWhatDeliveredTheTick(t *testing.T) {
	for in, want := range map[string]string{
		"": "local", "schedule": "schedule", "repository_dispatch": "dispatch",
		"workflow_dispatch": "manual", " Push ": "push",
	} {
		if got := Source(in); got != want {
			t.Errorf("Source(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSilenceThreshold(t *testing.T) {
	if Silence(0) != DefaultSilence || Silence(45) != 45*time.Minute || Silence(-1) != 0 {
		t.Fatalf("Silence: %v %v %v", Silence(0), Silence(45), Silence(-1))
	}
}

// The local record lives in the gitignored state dir, never under memory/,
// which is what a publish commits.
func TestLocalRecordIsNeverUnderMemory(t *testing.T) {
	if !strings.HasPrefix(LocalFile, ".aeon/") {
		t.Fatalf("LocalFile = %q, want it under .aeon/", LocalFile)
	}
	ws := t.TempDir()
	if _, err := RecordLocal(ws, t0, "local"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ws, "memory")); !os.IsNotExist(err) {
		t.Fatalf("recording a tick created memory/: %v", err)
	}
}

func TestRecordLocalReturnsThePriorRecord(t *testing.T) {
	ws := t.TempDir()
	if prior, err := RecordLocal(ws, t0, "dispatch"); err != nil || len(prior) != 0 {
		t.Fatalf("first tick: prior=%v err=%v", prior, err)
	}
	prior, err := RecordLocal(ws, t0.Add(10*time.Minute), "local")
	if err != nil || len(prior) != 1 || prior[0].Source != "dispatch" || !prior[0].At.Equal(t0) {
		t.Fatalf("second tick: prior=%+v err=%v", prior, err)
	}
	if got, _ := LoadLocal(ws); len(got) != 2 || got[1].Source != "local" {
		t.Fatalf("record = %+v", got)
	}
}

func TestRecordLocalIsBounded(t *testing.T) {
	ws := t.TempDir()
	for i := 0; i < keepMax+50; i++ {
		RecordLocal(ws, t0.Add(time.Duration(i)*time.Minute), "local")
	}
	if got, err := LoadLocal(ws); err != nil || len(got) != keepMax {
		t.Fatalf("kept %d ticks, err %v", len(got), err)
	}
	// The prior record handed back is the one before pruning, so a gap longer
	// than the retention still has its cadence and its last tick.
	prior, _ := RecordLocal(ws, t0.Add(30*24*time.Hour), "local")
	if len(prior) != keepMax {
		t.Fatalf("prior record was pruned before the check: %d", len(prior))
	}
	if got, _ := LoadLocal(ws); len(got) != 1 {
		t.Fatalf("ticks older than the window must be dropped, kept %d", len(got))
	}
}

// A record that cannot be read is replaced so the tick is not blocked, but the
// lost history is reported and gives no prior ticks (no alert).
func TestUnreadableRecordIsReplacedAndReported(t *testing.T) {
	ws := t.TempDir()
	p := filepath.Join(ws, filepath.FromSlash(LocalFile))
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, []byte("{not json"), 0o644)
	prior, err := RecordLocal(ws, t0, "local")
	if !errors.Is(err, ErrReplaced) || len(prior) != 0 {
		t.Fatalf("a corrupt record must be reported and give no history: prior=%v err=%v", prior, err)
	}
	if got, err := LoadLocal(ws); err != nil || len(got) != 1 || got[0].Source != "local" {
		t.Fatalf("the corrupt record was not replaced: %v %v", got, err)
	}
}

// A record that cannot be written must not keep handing back the same prior
// tick, which would repeat one gap alert on every later tick.
func TestRecordLocalGivesNoHistoryWhenItCannotWrite(t *testing.T) {
	ws := t.TempDir()
	RecordLocal(ws, t0, "local")
	dir := filepath.Join(ws, ".aeon")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, []byte("a file, not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	if prior, err := RecordLocal(ws, t0.Add(5*time.Hour), "local"); err == nil || len(prior) != 0 {
		t.Fatalf("an unwritable record must report an error and no history: prior=%v err=%v", prior, err)
	}
}

// A clock that steps backwards cannot make an old tick the last one.
func TestBackwardsClockKeepsTheNewestTickLast(t *testing.T) {
	ws := t.TempDir()
	RecordLocal(ws, t0, "dispatch")
	RecordLocal(ws, t0.Add(-time.Hour), "local")
	got, _ := LoadLocal(ws)
	if len(got) != 2 || got[len(got)-1].Source != "dispatch" {
		t.Fatalf("record = %+v, want the newest tick last", got)
	}
	if _, ok := Check(got, t0.Add(-30*time.Minute), "local", time.Minute, 0); ok {
		t.Fatal("a tick before the last one is not a gap")
	}
}

func TestRecordIsOneTickPerLine(t *testing.T) {
	ws := t.TempDir()
	for i := 0; i < 3; i++ {
		RecordLocal(ws, t0.Add(time.Duration(i)*time.Minute), "local")
	}
	raw, _ := os.ReadFile(filepath.Join(ws, filepath.FromSlash(LocalFile)))
	if n := strings.Count(string(raw), `"source"`); n != 3 || strings.Count(string(raw), "\n") != 8 {
		t.Fatalf("record is not compact, one tick per line:\n%s", raw)
	}
}

// The threshold follows the instance's own cadence: a 15-minute pinger keeps
// the configured limit, a cron-only instance that ticks every few hours does not
// alert on ordinary spacing.
func TestLimitFollowsTheInstancesCadence(t *testing.T) {
	configured := 2 * time.Hour
	pinger := every(t0, 30, 15*time.Minute, "dispatch")
	cron := every(t0, 30, 4*time.Hour, "schedule")
	if got := Limit(pinger, configured, 0); got != configured {
		t.Fatalf("pinger limit = %v, want the configured %v", got, configured)
	}
	if got := Limit(cron, configured, 0); got != 16*time.Hour {
		t.Fatalf("cron-only limit = %v, want 16h", got)
	}
	if got := Limit(pinger[:minIntervals], configured, 0); got != 0 {
		t.Fatalf("too little history: limit = %v, want 0 (cadence unknown, no alert)", got)
	}
	if got := Limit(pinger, 0, 0); got != 0 {
		t.Fatalf("a disabled check must stay disabled: %v", got)
	}
}

// Dropped cron ticks stretch the median gap; the threshold must not follow
// them past plannedFactor x the planned gap, or a lasting drop never alerts.
// This is one instance on 2026-12-01: 3h planned (13 ticks a day), ticks arriving
// about every 3.6h, a 10.8h silence that the learned 14.3h limit hid.
func TestLimitIsCappedByThePlannedSchedule(t *testing.T) {
	configured := 2 * time.Hour
	dropped := every(t0, 30, 3*time.Hour+34*time.Minute, "schedule")
	if got := Limit(dropped, configured, 0); got != 4*(3*time.Hour+34*time.Minute) {
		t.Fatalf("no plan known: limit = %v, want the learned 4x median", got)
	}
	if got := Limit(dropped, configured, 3*time.Hour); got != 9*time.Hour {
		t.Fatalf("3h plan: limit = %v, want the 9h cap", got)
	}
	last := dropped[len(dropped)-1].At
	if _, ok := Check(dropped, last.Add(10*time.Hour+48*time.Minute), "schedule", configured, 3*time.Hour); !ok {
		t.Fatal("a 10.8h silence on a 3h plan must alert")
	}
	// Hourly plan: one dropped tick plus lateness passes, two in a row alert.
	hourly := every(t0, 30, time.Hour, "schedule")
	if got := Limit(hourly, configured, time.Hour); got != 3*time.Hour {
		t.Fatalf("hourly plan: limit = %v, want 3h", got)
	}
	end := hourly[len(hourly)-1].At
	if _, ok := Check(hourly, end.Add(2*time.Hour+15*time.Minute), "schedule", configured, time.Hour); ok {
		t.Fatal("one dropped hourly tick, 15m late, must not alert")
	}
	if _, ok := Check(hourly, end.Add(3*time.Hour+10*time.Minute), "schedule", configured, time.Hour); !ok {
		t.Fatal("two dropped hourly ticks in a row must alert")
	}
	// The cap never goes below the configured limit, and a pinger's short
	// cadence keeps the configured limit as before.
	if got := Limit(dropped, 12*time.Hour, 3*time.Hour); got != 12*time.Hour {
		t.Fatalf("configured above the cap: limit = %v, want the configured 12h", got)
	}
	if got := Limit(every(t0, 30, 15*time.Minute, "dispatch"), configured, 3*time.Hour); got != configured {
		t.Fatalf("pinger: limit = %v, want the configured %v", got, configured)
	}
	if got := Limit(dropped, 0, 3*time.Hour); got != 0 {
		t.Fatalf("a disabled check must stay disabled: %v", got)
	}
}

func TestCheckAlertsOnALongGapWithHonestWording(t *testing.T) {
	prior := every(t0, 12, 15*time.Minute, "dispatch")
	last := prior[len(prior)-1].At
	if _, ok := Check(prior, last.Add(119*time.Minute), "schedule", DefaultSilence, 0); ok {
		t.Fatal("119m is inside a 2h limit")
	}
	a, ok := Check(prior, last.Add(7*time.Hour), "schedule", DefaultSilence, 0)
	if !ok || a.Gap != 7*time.Hour || a.Prev.Source != "dispatch" {
		t.Fatalf("7h gap: %+v %v", a, ok)
	}
	body := a.Body()
	for _, want := range []string{"7h0m", "via dispatch", "this tick, via schedule", "may still be down"} {
		if !strings.Contains(body, want) {
			t.Errorf("alert body %q is missing %q", body, want)
		}
	}
	if strings.Contains(body, "resumed") {
		t.Errorf("alert body claims a resume: %q", body)
	}
	if a.Key() != "tick-silence-20261003T144500Z" {
		t.Fatalf("key = %q", a.Key())
	}
}

// One pinger outage while cron trickles in irregularly must alert once, not on
// every late cron tick, even when short cron gaps fall between the long ones.
// A later, separate outage alerts again.
func TestCheckAlertsOncePerOutage(t *testing.T) {
	history := every(t0, 40, 15*time.Minute, "dispatch")
	outageStart := history[len(history)-1].At
	// cron during the outage: long gaps with a few close pairs between them.
	cron := []time.Duration{3 * time.Hour, 5*time.Hour + 30*time.Minute, 5*time.Hour + 45*time.Minute, 9 * time.Hour, 12 * time.Hour, 12*time.Hour + 10*time.Minute, 16 * time.Hour, 22 * time.Hour}
	alerts := 0
	for _, off := range cron {
		at := outageStart.Add(off)
		if _, ok := Check(history, at, "schedule", DefaultSilence, 0); ok {
			alerts++
		}
		history = append(history, Tick{At: at, Source: "schedule"})
	}
	if alerts != 1 {
		t.Fatalf("one outage sent %d alerts, want 1", alerts)
	}
	// The pinger comes back and runs cleanly for a day, then stops again.
	back := history[len(history)-1].At
	history = append(history, every(back.Add(15*time.Minute), 100, 15*time.Minute, "dispatch")...)
	again := history[len(history)-1].At.Add(4 * time.Hour)
	if _, ok := Check(history, again, "schedule", DefaultSilence, 0); !ok {
		t.Fatal("a separate outage a day later must alert again")
	}
}

// An instance whose cron gaps are all over the limit chains the hold from one
// gap to the next. A silence longer than the hold itself must still alert:
// 9h and 11h gaps, then a 21h day with no tick at all.
func TestCheckAlertsOnASilenceLongerThanTheHold(t *testing.T) {
	history := every(t0, 30, time.Hour, "schedule")
	at := history[len(history)-1].At
	alerts := 0
	for i, g := range []time.Duration{9 * time.Hour, 11 * time.Hour, 13 * time.Minute, 21*time.Hour + 12*time.Minute} {
		at = at.Add(g)
		_, ok := Check(history, at, "schedule", DefaultSilence, time.Hour)
		if ok {
			alerts++
		}
		if i == 1 && ok {
			t.Fatal("the 11h gap right after the 9h one is the same outage")
		}
		history = append(history, Tick{At: at, Source: "schedule"})
	}
	if alerts != 2 {
		t.Fatalf("alerts = %d, want 2 (the 9h gap and the 21h silence)", alerts)
	}
}

// Before the cadence is known there is nothing to compare a gap against, so a
// new instance stays quiet instead of alerting on its first slow ticks.
func TestCheckIsQuietUntilTheCadenceIsKnown(t *testing.T) {
	prior := every(t0, 2, time.Hour, "schedule")
	if _, ok := Check(prior, t0.Add(30*time.Hour), "schedule", DefaultSilence, 0); ok {
		t.Fatal("alerted with two ticks on record")
	}
	if _, ok := Check(nil, t0, "schedule", DefaultSilence, 0); ok {
		t.Fatal("alerted with no history")
	}
	if _, ok := Check(every(t0, 30, 15*time.Minute, "dispatch"), t0.Add(48*time.Hour), "schedule", 0, 0); ok {
		t.Fatal("a disabled check alerted")
	}
}

func TestOpenGap(t *testing.T) {
	if _, _, ok := OpenGap(nil, t0, 2*time.Hour); ok {
		t.Fatal("no history must not read as silence")
	}
	ticks := []Tick{{At: t0, Source: "dispatch"}}
	if _, _, ok := OpenGap(ticks, t0.Add(time.Hour), 2*time.Hour); ok {
		t.Fatal("a fresh tick is not silence")
	}
	last, silent, ok := OpenGap(ticks, t0.Add(5*time.Hour), 2*time.Hour)
	if !ok || silent != 5*time.Hour || last.Source != "dispatch" {
		t.Fatalf("open gap: %+v %v %v", last, silent, ok)
	}
	if _, _, ok := OpenGap(ticks, t0.Add(5*time.Hour), 0); ok {
		t.Fatal("a disabled check must stay quiet")
	}
}

func TestSummarize(t *testing.T) {
	ticks := []Tick{{t0, "dispatch"}, {t0.Add(20 * time.Minute), "dispatch"}, {t0.Add(6 * time.Hour), "schedule"}}
	sum := Summarize(ticks, t0.Add(7*time.Hour), 24*time.Hour)
	if sum.Count != 3 || sum.BySource["dispatch"] != 2 || sum.Longest != 5*time.Hour+40*time.Minute {
		t.Fatalf("summary = %+v", sum)
	}
	if line := sum.Line(); !strings.Contains(line, "dispatch 2, schedule 1") || !strings.Contains(line, "longest gap 5h40m") {
		t.Fatalf("line = %q", line)
	}
	if got := Summarize(nil, t0, time.Hour).Line(); got != "no ticks recorded" {
		t.Fatalf("empty line = %q", got)
	}
}

// ---- Actions run list ----

// fakeRuns serves a run list newest first in pages, with no network.
type fakeRuns struct {
	runs  []gitpub.WorkflowRun // newest first
	pages []int                // pages requested
	err   error
	repo  string
	file  string
}

func (f *fakeRuns) WorkflowRunsPage(_ context.Context, repo, workflow string, page, perPage int) ([]gitpub.WorkflowRun, error) {
	f.pages = append(f.pages, page)
	f.repo, f.file = repo, workflow
	if f.err != nil {
		return nil, f.err
	}
	lo := (page - 1) * perPage
	if lo >= len(f.runs) {
		return nil, nil
	}
	hi := lo + perPage
	if hi > len(f.runs) {
		hi = len(f.runs)
	}
	return f.runs[lo:hi], nil
}

// runsNewestFirst builds n runs spaced by step ending at end, ids counting down.
func runsNewestFirst(end time.Time, n int, step time.Duration, event string, firstID int64) []gitpub.WorkflowRun {
	out := make([]gitpub.WorkflowRun, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, gitpub.WorkflowRun{ID: firstID - int64(i), Event: event, Status: "completed", Conclusion: "success", CreatedAt: end.Add(-time.Duration(i) * step)})
	}
	return out
}

func TestFetchRunsMapsTheRunListToTicks(t *testing.T) {
	now := t0
	runs := []gitpub.WorkflowRun{
		{ID: 1001, Event: "repository_dispatch", Status: "queued", CreatedAt: now.Add(time.Minute)}, // newer than this job
		{ID: 1000, Event: "schedule", Status: "in_progress", CreatedAt: now},                        // this job
		{ID: 999, Event: "issues", Conclusion: "success", CreatedAt: now.Add(-5 * time.Minute)},     // run-event, not a tick
		{ID: 998, Event: "repository_dispatch", Conclusion: "failure", CreatedAt: now.Add(-15 * time.Minute)},
		{ID: 997, Event: "workflow_dispatch", Conclusion: "success", CreatedAt: now.Add(-30 * time.Minute)},
		{ID: 996, Event: "push", Conclusion: "success", CreatedAt: now.Add(-40 * time.Minute)},
		{ID: 995, Event: "schedule", Conclusion: "cancelled", CreatedAt: now.Add(-45 * time.Minute)},
	}
	f := &fakeRuns{runs: runs}
	prior, self, ok, err := FetchRuns(context.Background(), f, Actions{Repo: "o/r", Workflow: "aeon.yml", RunID: 1000}, OutageHold, 4)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if f.repo != "o/r" || f.file != "aeon.yml" {
		t.Fatalf("asked for %s %s", f.repo, f.file)
	}
	if !self.At.Equal(now) || self.Source != "schedule" {
		t.Fatalf("self = %+v", self)
	}
	want := []Tick{{now.Add(-45 * time.Minute), "schedule"}, {now.Add(-30 * time.Minute), "manual"}, {now.Add(-15 * time.Minute), "dispatch"}}
	if len(prior) != len(want) {
		t.Fatalf("prior = %+v, want %+v", prior, want)
	}
	for i := range want {
		if !prior[i].At.Equal(want[i].At) || prior[i].Source != want[i].Source {
			t.Fatalf("prior[%d] = %+v, want %+v", i, prior[i], want[i])
		}
	}
}

// It reads only as many pages as it needs: enough to reach back OutageHold
// before the last earlier tick, never past maxPages.
func TestFetchRunsStopsOnceItHasEnoughHistory(t *testing.T) {
	f := &fakeRuns{runs: runsNewestFirst(t0, 1000, 5*time.Minute, "repository_dispatch", 5000)}
	prior, _, _, err := FetchRuns(context.Background(), f, Actions{Repo: "o/r", Workflow: "aeon.yml", RunID: 5000}, OutageHold, 4)
	if err != nil {
		t.Fatal(err)
	}
	// 12h at 5 minutes is 144 runs: two pages.
	if len(f.pages) != 2 || len(prior) != 199 {
		t.Fatalf("pages %v, %d prior ticks", f.pages, len(prior))
	}
	f = &fakeRuns{runs: runsNewestFirst(t0, 1000, time.Minute, "schedule", 5000)}
	if _, _, _, err := FetchRuns(context.Background(), f, Actions{Repo: "o/r", Workflow: "aeon.yml"}, 3*24*time.Hour, 3); err != nil || len(f.pages) != 3 {
		t.Fatalf("maxPages not honoured: pages %v err %v", f.pages, err)
	}
	// A short list ends at its last page.
	f = &fakeRuns{runs: runsNewestFirst(t0, 30, time.Hour, "schedule", 5000)}
	if _, _, _, err := FetchRuns(context.Background(), f, Actions{Repo: "o/r", Workflow: "aeon.yml"}, OutageHold, 4); err != nil || len(f.pages) != 1 {
		t.Fatalf("short list: pages %v err %v", f.pages, err)
	}
}

func TestFetchRunsReturnsTheAPIError(t *testing.T) {
	f := &fakeRuns{err: errors.New("http 403: Resource not accessible by integration")}
	if prior, _, _, err := FetchRuns(context.Background(), f, Actions{Repo: "o/r", Workflow: "aeon.yml"}, OutageHold, 4); err == nil || prior != nil {
		t.Fatalf("an API failure must give no history: %v %v", prior, err)
	}
}

func TestActionsFromEnv(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", "example-org/agent-lab")
	t.Setenv("GITHUB_WORKFLOW_REF", "example-org/agent-lab/.github/workflows/aeon.yml@refs/heads/main")
	t.Setenv("GITHUB_RUN_ID", "123456789")
	a, ok := ActionsFromEnv()
	if !ok || a.Repo != "example-org/agent-lab" || a.Workflow != "aeon.yml" || a.RunID != 123456789 {
		t.Fatalf("from env: %+v %v", a, ok)
	}
	t.Setenv("GITHUB_WORKFLOW_REF", "")
	if a, _ := ActionsFromEnv(); a.Workflow != "aeon.yml" {
		t.Fatalf("fallback workflow = %q", a.Workflow)
	}
	t.Setenv("GITHUB_REPOSITORY", "")
	if _, ok := ActionsFromEnv(); ok {
		t.Fatal("no repository must not be usable")
	}
}

// History reads the run list in an Actions job and the local record elsewhere.
func TestHistoryPicksTheBackend(t *testing.T) {
	ws := t.TempDir()
	RecordLocal(ws, t0, "local")
	t.Setenv("GITHUB_ACTIONS", "")
	f := &fakeRuns{runs: runsNewestFirst(t0, 5, 15*time.Minute, "repository_dispatch", 50)}
	ticks, live, err := History(context.Background(), f, ws)
	if err != nil || live || len(ticks) != 1 || len(f.pages) != 0 {
		t.Fatalf("local: %v %v %v pages %v", ticks, live, err, f.pages)
	}
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_REPOSITORY", "o/r")
	t.Setenv("GITHUB_WORKFLOW_REF", "")
	t.Setenv("GITHUB_RUN_ID", "50")
	ticks, live, err = History(context.Background(), f, ws)
	if err != nil || !live || len(ticks) != 5 || ticks[4].Source != "dispatch" {
		t.Fatalf("actions: %v %v %v", ticks, live, err)
	}
}
