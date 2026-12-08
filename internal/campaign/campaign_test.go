package campaign

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)

func sample() *Campaign {
	c := &Campaign{
		ID:        "sweep",
		Objective: "review the repo",
		Targets:   []Target{{Repo: "acme/app", Ref: "abc123"}},
		Tasks: []Task{
			{ID: "map", Skill: "repo-map"},
			{ID: "hunt-a", Skill: "vector-hunt", Var: "A1", DependsOn: []string{"map"}},
			{ID: "hunt-b", Skill: "vector-hunt", Var: "B1", DependsOn: []string{"map"}},
			{ID: "report", Skill: "audit-report", DependsOn: []string{"hunt-a", "hunt-b"}},
		},
	}
	c.Normalize(t0)
	return c
}

func ids(ts []*Task) string {
	var s []string
	for _, t := range ts {
		s = append(s, t.ID)
	}
	return strings.Join(s, ",")
}

func TestValidate(t *testing.T) {
	cases := map[string]struct {
		edit func(*Campaign)
		want string
	}{
		"ok":                    {func(*Campaign) {}, ""},
		"bad id":                {func(c *Campaign) { c.ID = "Sweep!" }, "campaign id"},
		"no goal":               {func(c *Campaign) { c.Objective = " " }, "no objective"},
		"no tasks":              {func(c *Campaign) { c.Tasks = nil }, "no tasks"},
		"dup task":              {func(c *Campaign) { c.Tasks[1].ID = "map" }, "used twice"},
		"bad skill":             {func(c *Campaign) { c.Tasks[0].Skill = "../x" }, "invalid skill"},
		"unknown dep":           {func(c *Campaign) { c.Tasks[1].DependsOn = []string{"nope"} }, "unknown task"},
		"self dep":              {func(c *Campaign) { c.Tasks[0].DependsOn = []string{"map"} }, "depends on itself"},
		"repeat dep":            {func(c *Campaign) { c.Tasks[3].DependsOn = []string{"hunt-a", "hunt-a"} }, "twice"},
		"cycle":                 {func(c *Campaign) { c.Tasks[0].DependsOn = []string{"report"} }, "cycle"},
		"multiline":             {func(c *Campaign) { c.Tasks[1].Var = "a\nb" }, "single line"},
		"empty repo":            {func(c *Campaign) { c.Targets[0].Repo = "" }, "no repo"},
		"neg budget":            {func(c *Campaign) { c.Budget.MaxConcurrent = -1 }, "at least 1"},
		"zero limit":            {func(c *Campaign) { c.Budget.MaxConcurrent = 0 }, "at least 1"},
		"bad status":            {func(c *Campaign) { c.Status = "done" }, "unknown status"},
		"bad task":              {func(c *Campaign) { c.Tasks[0].Status = "ok" }, "unknown status"},
		"pending with open run": {func(c *Campaign) { c.Tasks[0].Runs = []RunRef{{RunID: "run_x"}} }, "open runs"},
		"running with none":     {func(c *Campaign) { c.Tasks[0].Status = TaskRunning }, "open runs"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := sample()
			tc.edit(c)
			err := c.Validate()
			if tc.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestReadyFollowsDependenciesAndConcurrency(t *testing.T) {
	c := sample()
	if got := ids(c.Ready(t0)); got != "map" {
		t.Fatalf("ready = %q, want only map", got)
	}
	if err := c.Link("map", "run_1", t0); err != nil {
		t.Fatal(err)
	}
	if got := ids(c.Ready(t0)); got != "" {
		t.Fatalf("ready while map runs = %q, want none", got)
	}
	c.Task("map").Status = TaskCompleted
	if got := ids(c.Ready(t0)); got != "hunt-a,hunt-b" {
		t.Fatalf("ready = %q, want both hunts", got)
	}
	c.Budget.MaxConcurrent = 1
	if got := ids(c.Ready(t0)); got != "hunt-a" {
		t.Fatalf("ready with limit 1 = %q, want hunt-a", got)
	}
	d := t0.Add(time.Hour)
	c.Budget.Deadline = &d
	if got := ids(c.Ready(d)); got != "" {
		t.Fatalf("ready at the deadline = %q, want none", got)
	}
}

func TestLinkRefusals(t *testing.T) {
	c := sample()
	if err := c.Link("hunt-a", "run_1", t0); err == nil || !strings.Contains(err.Error(), "waits for map") {
		t.Fatalf("linking a task with an unfinished dependency: %v", err)
	}
	if err := c.Link("ghost", "run_1", t0); err == nil {
		t.Fatal("linked a task that does not exist")
	}
	if err := c.Link("map", "", t0); err == nil {
		t.Fatal("linked an empty run id")
	}
	if err := c.Link("map", "run_1", t0); err != nil {
		t.Fatal(err)
	}
	c.Task("map").Status = TaskCompleted
	if err := c.Link("hunt-a", "run_1", t0); err == nil || !strings.Contains(err.Error(), "already linked") {
		t.Fatalf("one run attributed to two tasks: %v", err)
	}
	if err := c.SetStatus(StatusPaused, t0); err != nil {
		t.Fatal(err)
	}
	if err := c.Link("hunt-a", "run_2", t0); err == nil {
		t.Fatal("linked into a paused campaign")
	}
}

func lookupOf(m map[string]RunState) Lookup {
	return func(id string) (RunState, bool, error) {
		s, ok := m[id]
		return s, ok, nil
	}
}

func TestReconcileCompletesAndRollsUp(t *testing.T) {
	c := sample()
	runs := map[string]RunState{}
	for i, id := range []string{"map", "hunt-a", "hunt-b", "report"} {
		run := "run_" + id
		if i > 0 {
			c.Task(c.Tasks[i-1].ID).Status = TaskCompleted
			if id == "hunt-b" {
				c.Task("hunt-a").Status = TaskCompleted
			}
		}
		c.Tasks[i].Status = TaskPending
		if err := c.Link(id, run, t0); err != nil {
			t.Fatalf("link %s: %v", id, err)
		}
		runs[run] = RunState{Terminal: true, Succeeded: true}
		if _, err := c.Reconcile(lookupOf(runs), t0); err != nil {
			t.Fatal(err)
		}
		if c.Task(id).Status != TaskCompleted {
			t.Fatalf("task %s = %s after a successful run", id, c.Task(id).Status)
		}
	}
	if c.Status != StatusCompleted {
		t.Fatalf("campaign = %s, want completed", c.Status)
	}
}

func TestReconcileRetriesThenFailsAndCancelsDependents(t *testing.T) {
	c := sample()
	c.Task("map").MaxAttempts = 2
	runs := map[string]RunState{"run_1": {Terminal: true, Err: "boom"}}
	if err := c.Link("map", "run_1", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Reconcile(lookupOf(runs), t0); err != nil {
		t.Fatal(err)
	}
	if got := c.Task("map"); got.Status != TaskPending || !strings.Contains(got.Error, "boom") {
		t.Fatalf("after one failure: %s %q", got.Status, got.Error)
	}
	runs["run_2"] = RunState{Terminal: true, Lost: true}
	if err := c.Link("map", "run_2", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Reconcile(lookupOf(runs), t0); err != nil {
		t.Fatal(err)
	}
	if c.Task("map").Status != TaskFailed {
		t.Fatalf("map = %s after two failed runs", c.Task("map").Status)
	}
	for _, id := range []string{"hunt-a", "hunt-b", "report"} {
		if c.Task(id).Status != TaskCancelled {
			t.Fatalf("%s = %s, want cancelled behind a failed dependency", id, c.Task(id).Status)
		}
	}
	if c.Status != StatusFailed {
		t.Fatalf("campaign = %s, want failed", c.Status)
	}
	if c.Task("map").Runs[1].Outcome != OutcomeLost {
		t.Fatalf("second run outcome = %q, want lost", c.Task("map").Runs[1].Outcome)
	}
}

func TestReconcileOrphansAndInFlight(t *testing.T) {
	c := sample()
	if err := c.Link("map", "run_1", t0); err != nil {
		t.Fatal(err)
	}
	none := lookupOf(nil)
	if ch, _ := c.Reconcile(none, t0.Add(OrphanGrace)); len(ch) != 0 || c.Task("map").Status != TaskRunning {
		t.Fatalf("a run with no record inside the grace period changed the task: %v %s", ch, c.Task("map").Status)
	}
	running := lookupOf(map[string]RunState{"run_1": {}})
	if ch, _ := c.Reconcile(running, t0.Add(48*time.Hour)); len(ch) != 0 || c.Task("map").Status != TaskRunning {
		t.Fatalf("a run still in flight was reconciled: %v", ch)
	}
	if _, err := c.Reconcile(none, t0.Add(OrphanGrace+time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := c.Task("map"); got.Status != TaskPending || got.Runs[0].Outcome != OutcomeLost {
		t.Fatalf("orphaned run: %s %q", got.Status, got.Runs[0].Outcome)
	}
}

func TestReconcileStopsOnLookupError(t *testing.T) {
	c := sample()
	if err := c.Link("map", "run_1", t0); err != nil {
		t.Fatal(err)
	}
	bad := func(string) (RunState, bool, error) { return RunState{}, false, errors.New("unreadable record") }
	if _, err := c.Reconcile(bad, t0.Add(time.Hour)); err == nil {
		t.Fatal("a lookup error was swallowed")
	}
	if c.Task("map").Status != TaskRunning {
		t.Fatalf("task moved on a lookup error: %s", c.Task("map").Status)
	}
}

func TestReconcileDeadlineCancelsPendingOnly(t *testing.T) {
	c := sample()
	d := t0.Add(time.Hour)
	c.Budget.Deadline = &d
	if err := c.Link("map", "run_1", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Reconcile(lookupOf(map[string]RunState{"run_1": {}}), d.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if c.Task("map").Status != TaskRunning {
		t.Fatalf("running task = %s, want it left to finish", c.Task("map").Status)
	}
	if c.Task("hunt-a").Status != TaskCancelled || c.Task("report").Status != TaskCancelled {
		t.Fatal("pending tasks were not cancelled at the deadline")
	}
	if c.Status != StatusActive {
		t.Fatalf("campaign = %s while a task still runs", c.Status)
	}
}

func TestSetStatus(t *testing.T) {
	c := sample()
	if err := c.SetStatus(StatusCompleted, t0); err == nil {
		t.Fatal("an operator completed a campaign by hand")
	}
	if err := c.SetStatus(StatusPaused, t0); err != nil {
		t.Fatal(err)
	}
	if got := ids(c.Ready(t0)); got != "" {
		t.Fatalf("paused campaign offers %q", got)
	}
	if err := c.SetStatus(StatusActive, t0); err != nil {
		t.Fatal(err)
	}
	if err := c.Link("map", "run_1", t0); err != nil {
		t.Fatal(err)
	}
	if err := c.SetStatus(StatusCancelled, t0); err != nil {
		t.Fatal(err)
	}
	if c.Task("map").Status != TaskCancelled || len(c.Task("map").Runs) != 1 {
		t.Fatal("cancel dropped the run link or left the task running")
	}
	if err := c.SetStatus(StatusActive, t0); err == nil {
		t.Fatal("a cancelled campaign was resumed")
	}
}

func TestStoreRoundTripAndGuards(t *testing.T) {
	s := New(t.TempDir())
	c := sample()
	if err := s.Save(c); err != nil {
		t.Fatal(err)
	}
	if !s.Exists("sweep") {
		t.Fatal("saved campaign not found")
	}
	got, err := s.Load("sweep")
	if err != nil {
		t.Fatal(err)
	}
	if got.Objective != c.Objective || len(got.Tasks) != 4 || got.Targets[0].Ref != "abc123" {
		t.Fatalf("round trip lost data: %+v", got)
	}
	cs, bad, err := s.List()
	if err != nil || len(cs) != 1 || len(bad) != 0 {
		t.Fatalf("list = %d campaigns, bad %v, err %v", len(cs), bad, err)
	}
	if _, err := s.Load("../evil"); err == nil {
		t.Fatal("loaded a path-shaped id")
	}
	if _, err := s.Load("missing"); err == nil || !strings.Contains(err.Error(), "campaign list") {
		t.Fatalf("missing campaign error = %v", err)
	}

	future := strings.Replace(readFile(t, s.Path("sweep")), `"version": 1`, `"version": 99`, 1)
	writeFile(t, s.Path("sweep"), future)
	if _, err := s.Load("sweep"); err == nil || !strings.Contains(err.Error(), "newer aeon") {
		t.Fatalf("a newer schema was read: %v", err)
	}

	writeFile(t, s.Path("other"), readFile(t, s.Path("sweep")))
	if _, err := s.Load("other"); err == nil {
		t.Fatal("a file holding a different id was accepted")
	}
	_, bad, _ = s.List()
	if len(bad) != 2 {
		t.Fatalf("list hid unreadable files: %v", bad)
	}

	bro := sample()
	bro.Tasks[0].DependsOn = []string{"report"}
	if err := s.Save(bro); err == nil {
		t.Fatal("saved an invalid campaign")
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func independent(n, limit int) *Campaign {
	c := &Campaign{ID: "wide", Objective: "o", Budget: Budget{MaxConcurrent: limit}}
	for i := 1; i <= n; i++ {
		c.Tasks = append(c.Tasks, Task{ID: "t" + string(rune('0'+i)), Skill: "digest"})
	}
	c.Normalize(t0)
	c.Budget.MaxConcurrent = limit
	return c
}

func TestLinkAcceptsAnyStartableTaskUnderTheLimit(t *testing.T) {
	c := independent(5, 3)
	if err := c.Link("t4", "run_a", t0); err != nil {
		t.Fatalf("a startable task past the first three was refused: %v", err)
	}
	for i, id := range []string{"t5", "t1"} {
		if err := c.Link(id, "run_"+id, t0); err != nil {
			t.Fatalf("link %d: %v", i, err)
		}
	}
	if err := c.Link("t2", "run_t2", t0); err == nil || !strings.Contains(err.Error(), "its limit") {
		t.Fatalf("a fourth running task was allowed: %v", err)
	}
}

func TestReconcilePartialRunFailsTheTaskWithoutRetry(t *testing.T) {
	c := sample()
	c.Task("map").MaxAttempts = 5
	if err := c.Link("map", "run_1", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Reconcile(lookupOf(map[string]RunState{"run_1": {Terminal: true, Partial: true}}), t0); err != nil {
		t.Fatal(err)
	}
	got := c.Task("map")
	if got.Status != TaskFailed || !strings.Contains(got.Error, "side effect") {
		t.Fatalf("partial run: %s %q, want failed with a side-effect note", got.Status, got.Error)
	}
	if ids(c.Ready(t0)) != "" {
		t.Fatal("a partial run's task is offered again")
	}
}

func TestReconcileSettlesTheRestPastAnUnreadableRecord(t *testing.T) {
	c := independent(2, 3)
	for _, id := range []string{"t1", "t2"} {
		if err := c.Link(id, "run_"+id, t0); err != nil {
			t.Fatal(err)
		}
	}
	look := func(id string) (RunState, bool, error) {
		if id == "run_t1" {
			return RunState{}, false, errors.New("corrupt record")
		}
		return RunState{Terminal: true, Succeeded: true}, true, nil
	}
	changes, err := c.Reconcile(look, t0)
	if err == nil || !strings.Contains(err.Error(), "t1") {
		t.Fatalf("the unreadable record was not reported: %v", err)
	}
	if c.Task("t2").Status != TaskCompleted || c.Task("t1").Status != TaskRunning || len(changes) != 1 {
		t.Fatalf("t1=%s t2=%s changes=%v", c.Task("t1").Status, c.Task("t2").Status, changes)
	}
}

func TestPausedCampaignStillRollsUp(t *testing.T) {
	c := independent(1, 3)
	if err := c.Link("t1", "run_1", t0); err != nil {
		t.Fatal(err)
	}
	if err := c.SetStatus(StatusPaused, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Reconcile(lookupOf(map[string]RunState{"run_1": {Terminal: true, Succeeded: true}}), t0); err != nil {
		t.Fatal(err)
	}
	if c.Status != StatusCompleted {
		t.Fatalf("paused campaign with every task done = %s, want completed", c.Status)
	}
}

func TestLoadRefusesAFileWithABrokenDependency(t *testing.T) {
	s := New(t.TempDir())
	c := sample()
	if err := s.Save(c); err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(readFile(t, s.Path("sweep")), `"depends_on": [
        "map"
      ]`, `"depends_on": [
        "gone"
      ]`, 1)
	if edited == readFile(t, s.Path("sweep")) {
		t.Fatal("the test edit did not apply")
	}
	writeFile(t, s.Path("sweep"), edited)
	if _, err := s.Load("sweep"); err == nil || !strings.Contains(err.Error(), "unknown task") {
		t.Fatalf("a campaign with a dangling dependency loaded: %v", err)
	}
}

func TestReconcileChecksTheRunsSkill(t *testing.T) {
	c := sample()
	if err := c.Link("map", "run_1", t0); err != nil {
		t.Fatal(err)
	}
	wrong := lookupOf(map[string]RunState{"run_1": {Terminal: true, Succeeded: true, Skill: "heartbeat"}})
	if _, err := c.Reconcile(wrong, t0); err != nil {
		t.Fatal(err)
	}
	got := c.Task("map")
	if got.Status != TaskPending || !strings.Contains(got.Error, "heartbeat run") || got.Runs[0].Outcome != OutcomeFailed {
		t.Fatalf("a run of the wrong skill completed or was ignored: %s %q %q", got.Status, got.Error, got.Runs[0].Outcome)
	}
}

func TestPolicySkipCostsNoAttemptAndCannotFailTheCampaign(t *testing.T) {
	c := sample()
	c.Task("map").MaxAttempts = 2
	for i := 1; i <= 5; i++ {
		run := "run_" + string(rune('0'+i))
		if err := c.Link("map", run, t0); err != nil {
			t.Fatalf("link %d: %v", i, err)
		}
		look := lookupOf(map[string]RunState{run: {Terminal: true, PolicySkip: true, Err: "provider limited: 429"}})
		if _, err := c.Reconcile(look, t0); err != nil {
			t.Fatal(err)
		}
	}
	got := c.Task("map")
	if got.Status != TaskPending || c.Status != StatusActive {
		t.Fatalf("five rate-limited runs left map %s and the campaign %s", got.Status, c.Status)
	}
	if got.Runs[4].Outcome != OutcomeSkipped || got.attempts() != 0 {
		t.Fatalf("outcome %q, attempts %d", got.Runs[4].Outcome, got.attempts())
	}
}

func TestRetryRevivesAFailedTaskItsDependentsAndTheCampaign(t *testing.T) {
	c := sample()
	c.Task("map").MaxAttempts = 1
	if err := c.Link("map", "run_1", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Reconcile(lookupOf(map[string]RunState{"run_1": {Terminal: true, Partial: true}}), t0); err != nil {
		t.Fatal(err)
	}
	if c.Status != StatusFailed || c.Task("report").Status != TaskCancelled {
		t.Fatalf("setup: campaign %s, report %s", c.Status, c.Task("report").Status)
	}
	if err := c.Retry("hunt-a", t0); err == nil {
		t.Fatal("retried a task that was only cancelled")
	}
	if err := c.Retry("map", t0); err != nil {
		t.Fatal(err)
	}
	if c.Status != StatusActive {
		t.Fatalf("campaign = %s after retry, want active", c.Status)
	}
	for _, id := range []string{"map", "hunt-a", "hunt-b", "report"} {
		if c.Task(id).Status != TaskPending || c.Task(id).Error != "" {
			t.Fatalf("%s = %s %q after retry, want pending and clean", id, c.Task(id).Status, c.Task(id).Error)
		}
	}
	if err := c.Link("map", "run_2", t0); err != nil {
		t.Fatalf("a retried task could not be linked: %v", err)
	}
	if _, err := c.Reconcile(lookupOf(map[string]RunState{"run_2": {Terminal: true, Succeeded: true}}), t0); err != nil {
		t.Fatal(err)
	}
	if c.Task("map").Status != TaskCompleted {
		t.Fatalf("map = %s after a good retry run", c.Task("map").Status)
	}
	if err := c.Retry("map", t0); err == nil {
		t.Fatal("retried a completed task")
	}
}

func TestRetryRenewsTheAttemptAllowance(t *testing.T) {
	c := sample()
	c.Task("map").MaxAttempts = 2
	for i, run := range []string{"run_1", "run_2"} {
		if err := c.Link("map", run, t0); err != nil {
			t.Fatalf("link %d: %v", i, err)
		}
		if _, err := c.Reconcile(lookupOf(map[string]RunState{run: {Terminal: true}}), t0); err != nil {
			t.Fatal(err)
		}
	}
	if c.Task("map").Status != TaskFailed {
		t.Fatalf("map = %s", c.Task("map").Status)
	}
	if err := c.Retry("map", t0); err != nil {
		t.Fatal(err)
	}
	if err := c.Link("map", "run_3", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Reconcile(lookupOf(map[string]RunState{"run_3": {Terminal: true}}), t0); err != nil {
		t.Fatal(err)
	}
	if c.Task("map").Status != TaskPending {
		t.Fatalf("map = %s after one failure post-retry, want pending (one of two attempts)", c.Task("map").Status)
	}
}

func TestLinkClearsTheLastError(t *testing.T) {
	c := sample()
	c.Task("map").Error = "run run_0 did not succeed"
	if err := c.Link("map", "run_1", t0); err != nil {
		t.Fatal(err)
	}
	if c.Task("map").Error != "" {
		t.Fatalf("a running task kept the last attempt's error: %q", c.Task("map").Error)
	}
}

func TestCancelWhileATaskIsRunningValidatesAndSaves(t *testing.T) {
	c := sample()
	if err := c.Link("map", "run_1", t0); err != nil {
		t.Fatal(err)
	}
	if err := c.SetStatus(StatusCancelled, t0); err != nil {
		t.Fatal(err)
	}
	if got := c.Task("map"); got.Status != TaskCancelled || len(got.Runs) != 1 || got.Runs[0].Outcome != "" {
		t.Fatalf("cancel dropped the run link: %s %v", got.Status, got.Runs)
	}
	if err := New(t.TempDir()).Save(c); err != nil {
		t.Fatalf("a campaign cancelled while a task ran could not be saved: %v", err)
	}
}

func TestACancelledTaskMayKeepOneOpenRunButNotTwoAndAPendingOneNone(t *testing.T) {
	c := sample()
	c.Task("map").Status = TaskCancelled
	c.Task("map").Runs = []RunRef{{RunID: "run_1"}, {RunID: "run_2"}}
	if err := c.Validate(); err == nil {
		t.Fatal("a cancelled task with two open runs was accepted")
	}
	c.Task("map").Status = TaskPending
	c.Task("map").Runs = []RunRef{{RunID: "run_1"}}
	if err := c.Validate(); err == nil {
		t.Fatal("a pending task with an open run was accepted")
	}
}

func TestATaskBehindTwoFailedTasksStaysCancelledUntilBothAreRetried(t *testing.T) {
	c := &Campaign{ID: "two", Objective: "o", Tasks: []Task{
		{ID: "x", Skill: "digest", MaxAttempts: 1},
		{ID: "y", Skill: "digest", MaxAttempts: 1},
		{ID: "z", Skill: "digest", DependsOn: []string{"x", "y"}},
	}}
	c.Normalize(t0)
	for i, id := range []string{"x", "y"} {
		run := "run_" + id
		if err := c.Link(id, run, t0); err != nil {
			t.Fatalf("link %d: %v", i, err)
		}
		if _, err := c.Reconcile(lookupOf(map[string]RunState{run: {Terminal: true}}), t0); err != nil {
			t.Fatal(err)
		}
	}
	if c.Task("z").Status != TaskCancelled {
		t.Fatalf("setup: z = %s", c.Task("z").Status)
	}
	if err := c.Retry("x", t0); err != nil {
		t.Fatal(err)
	}
	if c.Task("z").Status != TaskCancelled {
		t.Fatalf("z = %s after retrying only x, want it still cancelled behind y", c.Task("z").Status)
	}
	if err := c.Retry("y", t0); err != nil {
		t.Fatal(err)
	}
	if c.Task("z").Status != TaskPending {
		t.Fatalf("z = %s after both were retried, want pending", c.Task("z").Status)
	}
	if ch, _ := c.Reconcile(lookupOf(nil), t0); len(ch) != 0 {
		t.Fatalf("the next reconcile changed something after the retries: %v", ch)
	}
}
