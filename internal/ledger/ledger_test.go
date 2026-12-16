package ledger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "state.json")
	if err := WriteFileAtomic(p, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "hello" {
		t.Fatalf("read after create: %q %v", b, err)
	}
	if err := WriteFileAtomic(p, []byte("world"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "world" {
		t.Fatalf("overwrite: %q", b)
	}
	ents, _ := os.ReadDir(filepath.Dir(p))
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Fatalf("stray temp file left behind: %s", e.Name())
		}
	}
}

func TestSaveLoadList(t *testing.T) {
	s := New(t.TempDir())
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	r := &Record{
		ID:        NewID("heartbeat", now),
		Skill:     "heartbeat",
		Status:    StatusPlanned,
		Executor:  "local",
		CreatedAt: now,
	}
	if err := s.Save(r); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Skill != "heartbeat" || got.Status != StatusPlanned {
		t.Fatalf("%+v", got)
	}
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("len %d", len(list))
	}
}

// TestLoadSaveRejectPathIDs: `diel react ../cron-state up` loaded
// memory/cron-state.json as a run and saved the result to memory/events/.json.
// A run id is one file name in the events dir.
func TestLoadSaveRejectPathIDs(t *testing.T) {
	ws := t.TempDir()
	s := New(ws)
	if err := os.MkdirAll(filepath.Join(ws, "memory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "memory", "cron-state.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"../cron-state", "..", "", `..\\cron-state`} {
		if _, err := s.Load(id); err == nil || !strings.Contains(err.Error(), "invalid run id") {
			t.Errorf("Load(%q) = %v, want invalid run id", id, err)
		}
	}
	if err := s.Save(&Record{}); err == nil {
		t.Fatal("Save of a record with no id wrote memory/events/.json")
	}
	if _, err := os.Stat(filepath.Join(ws, "memory", "events", ".json")); !os.IsNotExist(err) {
		t.Fatalf("events/.json exists: %v", err)
	}
}

func TestSaveUsesVerifierVerdictForSkillSuccess(t *testing.T) {
	cases := []struct {
		name     string
		skill    string
		result   string
		reported bool
		want     bool
	}{
		{name: "verify inconclusive", skill: "verify", result: "status: INCONCLUSIVE\n", reported: true, want: false},
		{name: "verify passed", skill: "verify", result: "status: PASSED\n", reported: true, want: true},
		{name: "verify passed preserves failure", skill: "verify", result: "status: PASSED\n", reported: false, want: false},
		{name: "proof rejected markdown", skill: "proof", result: "**Verdict**: **REJECTED**\n", reported: true, want: false},
		{name: "proof accepted", skill: "proof", result: "- **Verdict**: `ACCEPTED`\n", reported: true, want: true},
		{name: "proof accepted preserves failure", skill: "proof", result: "Verdict: ACCEPTED\n", reported: false, want: false},
		// Fail-closed (issue #219): a claimed success with no parseable verdict,
		// an unrecognized token, or a cross-vocabulary token must not survive.
		{name: "verify no verdict line fails closed", skill: "verify", result: "did the work, looks fine\n", reported: true, want: false},
		{name: "verify unknown token fails closed", skill: "verify", result: "status: MAYBE\n", reported: true, want: false},
		{name: "proof no verdict line fails closed", skill: "proof", result: "all good\n", reported: true, want: false},
		{name: "verify with proof token fails closed", skill: "verify", result: "verdict: ACCEPTED\n", reported: true, want: false},
		// A trailing final verdict wins over an earlier echoed one.
		{name: "verify last verdict wins", skill: "verify", result: "status: FAILED\nstatus: PASSED\n", reported: true, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			resultPath := filepath.Join(root, "output", tc.skill, "latest.md")
			if err := os.MkdirAll(filepath.Dir(resultPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(resultPath, []byte(tc.result), 0o644); err != nil {
				t.Fatal(err)
			}
			reported := tc.reported
			r := &Record{ID: "run_verdict", Skill: tc.skill, ResultPath: resultPath, SkillSuccess: &reported}
			s := New(root)
			if err := s.Save(r); err != nil {
				t.Fatal(err)
			}
			got, err := s.Load(r.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.SkillSuccess == nil || *got.SkillSuccess != tc.want {
				t.Fatalf("skill_success = %v, want %v", got.SkillSuccess, tc.want)
			}
		})
	}
}

func TestTouchCronCountsSuccess(t *testing.T) {
	s := New(t.TempDir())
	now := time.Now().UTC()
	ok := true
	r := &Record{
		ID:           "run_1",
		Skill:        "heartbeat",
		Status:       StatusCompleted,
		SkillSuccess: &ok,
		ScopeOK:      &ok,
		CompletedAt:  &now,
		UpdatedAt:    now,
	}
	if err := s.TouchCron("heartbeat", r); err != nil {
		t.Fatal(err)
	}
	m, err := s.LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	e := m["heartbeat"]
	if e.TotalRuns != 1 || e.TotalSuccess != 1 || e.LastStatus != StatusCompleted {
		t.Fatalf("%+v", e)
	}
}

func TestTouchCronConsecutiveFailsAndIdempotent(t *testing.T) {
	s := New(t.TempDir())
	now := time.Now().UTC()
	no := false
	r := &Record{ID: "run_f", Skill: "digest", Status: StatusCompleted, SkillSuccess: &no, CompletedAt: &now, UpdatedAt: now}
	if err := s.TouchCron("digest", r); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchCron("digest", r); err != nil {
		t.Fatal(err)
	}
	m, _ := s.LoadCron()
	e := m["digest"]
	if e.TotalRuns != 1 || e.TotalFailures != 1 || e.ConsecutiveFails != 1 {
		t.Fatalf("double count %+v", e)
	}
	r.Error = "usage gate: 90% used, target 80% reserve 10%"
	r.ID = "run_u"
	if err := s.TouchCron("digest", r); err != nil {
		t.Fatal(err)
	}
	m, _ = s.LoadCron()
	e = m["digest"]
	if e.ConsecutiveFails != 1 {
		t.Fatalf("usage skip should not trip circuit %+v", e)
	}
}

// A provider's rate limit or pause is the provider's state: it is counted as a
// run but never as a skill failure, so repeated limits cannot trip the circuit.
func TestProviderLimitsAreNotSkillFailures(t *testing.T) {
	s := New(t.TempDir())
	now := time.Now().UTC()
	no := false
	for i, msg := range []string{
		"provider limited: 429 rate limit",
		"provider limited: usage limit reached",
		"provider auth: 401 authentication_error: invalid x-api-key",
		"provider paused: openai-codex is rate_limited until 2026-10-03 12:30 UTC",
	} {
		r := &Record{ID: "run_p" + string(rune('a'+i)), Skill: "digest", Status: StatusCompleted, SkillSuccess: &no, CompletedAt: &now, UpdatedAt: now, Error: msg}
		if err := s.TouchCron("digest", r); err != nil {
			t.Fatal(err)
		}
	}
	e, _ := s.LoadCron()
	if got := e["digest"]; got.TotalRuns != 4 || got.TotalFailures != 0 || got.ConsecutiveFails != 0 {
		t.Fatalf("provider limits counted as failures: %+v", got)
	}
}

func TestRebuildCronMatchesLiveAccumulation(t *testing.T) {
	s := New(t.TempDir())
	base := time.Date(2026, 9, 12, 8, 0, 0, 0, time.UTC)
	yes, no := true, false
	// Distinct CreatedAt so replay order is deterministic; a mix of ok / fail /
	// lost across two skills exercises the counters and ConsecutiveFails reset.
	recs := []*Record{
		{ID: "run_a1", Skill: "alpha", Status: StatusCompleted, SkillSuccess: &yes, CreatedAt: base, CompletedAt: tp(base)},
		{ID: "run_a2", Skill: "alpha", Status: StatusCompleted, SkillSuccess: &no, CreatedAt: base.Add(time.Minute), CompletedAt: tp(base.Add(time.Minute))},
		{ID: "run_a3", Skill: "alpha", Status: StatusLost, CreatedAt: base.Add(2 * time.Minute), CompletedAt: tp(base.Add(2 * time.Minute))},
		{ID: "run_a4", Skill: "alpha", Status: StatusCompleted, SkillSuccess: &yes, CreatedAt: base.Add(3 * time.Minute), CompletedAt: tp(base.Add(3 * time.Minute))},
		{ID: "run_b1", Skill: "beta", Status: StatusCompleted, SkillSuccess: &no, CreatedAt: base.Add(4 * time.Minute), CompletedAt: tp(base.Add(4 * time.Minute))},
	}
	// Live path: save each record and fold it in, in order.
	for _, r := range recs {
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
		if err := s.TouchCron(r.Skill, r); err != nil {
			t.Fatal(err)
		}
	}
	live, _ := s.LoadCron()

	// Rebuild path: regenerate the whole rollup from the event ledger.
	if err := s.RebuildCron(); err != nil {
		t.Fatal(err)
	}
	rebuilt, _ := s.LoadCron()

	if len(live) != len(rebuilt) {
		t.Fatalf("skill count differs: live %d rebuilt %d", len(live), len(rebuilt))
	}
	for skill, le := range live {
		re := rebuilt[skill]
		if le.TotalRuns != re.TotalRuns || le.TotalSuccess != re.TotalSuccess ||
			le.TotalFailures != re.TotalFailures || le.ConsecutiveFails != re.ConsecutiveFails ||
			le.LastStatus != re.LastStatus || le.LastRunID != re.LastRunID {
			t.Fatalf("%s: rebuilt %+v != live %+v", skill, re, le)
		}
		if !sameTime(le.LastSuccess, re.LastSuccess) || !sameTime(le.LastFailed, re.LastFailed) {
			t.Fatalf("%s: timestamps differ live %+v rebuilt %+v", skill, le, re)
		}
	}
	// Sanity on the reduced values themselves (not just live==rebuilt).
	if a := rebuilt["alpha"]; a.TotalRuns != 4 || a.TotalSuccess != 2 || a.TotalFailures != 2 || a.ConsecutiveFails != 0 || a.LastRunID != "run_a4" {
		t.Fatalf("alpha reduced wrong: %+v", a)
	}
}

func tp(t time.Time) *time.Time { return &t }

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func TestTouchCronLostCountsFailure(t *testing.T) {
	s := New(t.TempDir())
	now := time.Now().UTC()
	r := &Record{ID: "run_lost", Skill: "digest", Status: StatusLost, CompletedAt: &now, UpdatedAt: now}
	if err := s.TouchCron("digest", r); err != nil {
		t.Fatal(err)
	}
	m, _ := s.LoadCron()
	e := m["digest"]
	if e.TotalRuns != 1 || e.TotalFailures != 1 || e.ConsecutiveFails != 1 || e.LastStatus != StatusLost {
		t.Fatalf("%+v", e)
	}
}

func TestByIdempotencyRetriesFailedSkip(t *testing.T) {
	s := New(t.TempDir())
	now := time.Now().UTC()
	no := false
	fail := &Record{
		ID: "run_skip", Skill: "memory-flush", Status: StatusCompleted,
		SkillSuccess: &no, IdempotencyKey: "memory-flush|slot", CreatedAt: now,
	}
	if err := s.Save(fail); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ByIdempotency("memory-flush|slot"); err != nil {
		t.Fatal(err)
	} else if got != nil {
		t.Fatal("failed skip should not consume the slot")
	}
	ok := true
	win := &Record{
		ID: "run_ok", Skill: "memory-flush", Status: StatusCompleted,
		SkillSuccess: &ok, IdempotencyKey: "memory-flush|slot", CreatedAt: now,
	}
	if err := s.Save(win); err != nil {
		t.Fatal(err)
	}
	got, err := s.ByIdempotency("memory-flush|slot")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.ID != "run_ok" {
		t.Fatalf("%+v", got)
	}
}

// TestEncodeMatchesSaveWithoutWriting: Encode renders the record the scorer
// grades (issue #332) with Save's verifier-verdict rule applied, but must not
// write the event file or mutate the caller's record.
func TestEncodeMatchesSaveWithoutWriting(t *testing.T) {
	root := t.TempDir()
	s := New(root)
	ok := true
	r := &Record{ID: "run_encode", Skill: "proof", Status: StatusCompleted, SkillSuccess: &ok, ResultPath: filepath.Join(root, "missing.md")}
	raw, err := s.Encode(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"status": "completed"`) || !strings.Contains(string(raw), `"skill_success": false`) {
		t.Fatalf("Encode should render the record as Save would (verdict applied):\n%s", raw)
	}
	if r.SkillSuccess == nil || !*r.SkillSuccess || !r.UpdatedAt.IsZero() {
		t.Fatalf("Encode mutated the caller's record: %+v", r)
	}
	if _, err := os.Stat(s.Path(r.ID)); !os.IsNotExist(err) {
		t.Fatalf("Encode must not write the event file, stat err = %v", err)
	}
}

func TestSkillFromID(t *testing.T) {
	now := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	for _, name := range []string{"heartbeat", "1inch-watch", "vuln-scanner"} {
		if got, ok := SkillFromID(NewID(name, now)); !ok || got != name {
			t.Errorf("SkillFromID(NewID(%q)) = %q %v", name, got, ok)
		}
	}
	for _, id := range []string{"", "run_running", "run_x_heartbeat_a1b2c3", "run_20260928T120000Z_heartbeat", "run_20260928T120000Z_heartbeat_zzzzzz", "job_20260928T120000Z_heartbeat_a1b2c3"} {
		if got, ok := SkillFromID(id); ok {
			t.Errorf("SkillFromID(%q) = %q, want not an engine id", id, got)
		}
	}
}

// TestPendingApprovalOmitsZeroTime: an approval still pending has no decision
// time. With omitempty a zero time.Time was still written as
// "0001-01-01T00:00:00Z"; omitzero leaves it out until the decision is made.
func TestPendingApprovalOmitsZeroTime(t *testing.T) {
	b, err := json.Marshal(Approval{State: ApprovalPending})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"at"`) {
		t.Fatalf("pending approval wrote a zero time: %s", b)
	}
	at := time.Date(2026, 10, 8, 9, 0, 0, 0, time.UTC)
	b, _ = json.Marshal(Approval{State: ApprovalApproved, At: at})
	if !strings.Contains(string(b), `"at":"2026-10-08T09:00:00Z"`) {
		t.Fatalf("decided approval lost its time: %s", b)
	}
}

func TestRecordSucceededNeedsASkillVerdictAndCleanScope(t *testing.T) {
	cases := []struct {
		name string
		rec  Record
		want bool
	}{
		{"success and scope ok", Record{SkillSuccess: Bool(true), ScopeOK: Bool(true)}, true},
		{"success, scope not checked", Record{SkillSuccess: Bool(true)}, true},
		{"skill failed", Record{SkillSuccess: Bool(false), ScopeOK: Bool(true)}, false},
		{"no verdict yet", Record{}, false},
		{"scope violated", Record{SkillSuccess: Bool(true), ScopeOK: Bool(false)}, false},
		{"completed but not successful", Record{Status: StatusCompleted, SkillSuccess: Bool(false)}, false},
	}
	for _, c := range cases {
		if got := c.rec.Succeeded(); got != c.want {
			t.Errorf("%s: Succeeded() = %v, want %v", c.name, got, c.want)
		}
	}
}
