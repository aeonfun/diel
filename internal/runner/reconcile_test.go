package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/checkpoint"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// seed writes a record straight to the store path, preserving the UpdatedAt we
// set. Store.Save intentionally re-stamps UpdatedAt to wall-clock now, which
// would erase the backdating these tests depend on.
func seed(t *testing.T, store *ledger.Store, r *ledger.Record) {
	t.Helper()
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.WriteFileAtomic(store.Path(r.ID), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestReconcileStuckRedispatchesSameKey pins §11 reconciliation: a dispatch that
// never acknowledged past the stuck window is marked lost and queued for retry
// under the SAME idempotency key, while fresh and already-terminal runs are left
// alone.
func TestReconcileStuckRedispatchesSameKey(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	store := ledger.New(ws)
	now := time.Date(2026, 6, 4, 15, 0, 0, 0, time.UTC)

	stuck := &ledger.Record{
		ID:             "run_stuck",
		Skill:          "digest",
		Status:         ledger.StatusDispatched,
		IdempotencyKey: "digest|slot-1",
		CreatedAt:      now.Add(-2 * time.Hour),
		UpdatedAt:      now.Add(-2 * time.Hour),
	}
	fresh := &ledger.Record{
		ID:             "run_fresh",
		Skill:          "digest",
		Status:         ledger.StatusRunning,
		IdempotencyKey: "digest|slot-2",
		CreatedAt:      now.Add(-2 * time.Minute),
		UpdatedAt:      now.Add(-2 * time.Minute),
	}
	done := &ledger.Record{
		ID:        "run_done",
		Skill:     "heartbeat",
		Status:    ledger.StatusCompleted,
		CreatedAt: now.Add(-3 * time.Hour),
		UpdatedAt: now.Add(-3 * time.Hour),
	}
	seed(t, store, stuck)
	seed(t, store, fresh)
	seed(t, store, done)

	lost, _, retries, err := ReconcileStuck(nil, store, now, 45*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if lost != 1 {
		t.Fatalf("want 1 lost run, got %d", lost)
	}
	if len(retries) != 1 || retries[0].Skill != "digest" || retries[0].IdempotencyKey != "digest|slot-1" {
		t.Fatalf("retry must reuse the same idempotency key, got %+v", retries)
	}

	// The stuck record is now terminal (lost) with a failure recorded, not
	// collapsed into a generic success.
	got, err := store.Load("run_stuck")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != ledger.StatusLost {
		t.Fatalf("stuck run should be marked lost, got %q", got.Status)
	}
	if got.SkillSuccess == nil || *got.SkillSuccess {
		t.Error("lost run must record skill_success=false")
	}
	if got.CompletedAt == nil {
		t.Error("lost run should be stamped completed_at")
	}

	// Fresh and already-completed runs are untouched.
	if r, err := store.Load("run_fresh"); err != nil || r.Status != ledger.StatusRunning {
		t.Errorf("fresh run should be left running, got %+v err=%v", r, err)
	}
	if r, err := store.Load("run_done"); err != nil || r.Status != ledger.StatusCompleted {
		t.Errorf("completed run should be untouched, got %+v err=%v", r, err)
	}
}

// TestReconcileStuckStopsAfterMaxAttempts: a key already lost the max number of
// times is not re-queued, so a chronically failing dispatch stops looping (§11).
func TestReconcileStuckStopsAfterMaxAttempts(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	store := ledger.New(ws)
	now := time.Date(2026, 6, 4, 15, 0, 0, 0, time.UTC)

	// Two prior lost attempts already recorded for the key.
	for i, id := range []string{"run_l1", "run_l2"} {
		seed(t, store, &ledger.Record{
			ID:             id,
			Skill:          "digest",
			Status:         ledger.StatusLost,
			IdempotencyKey: "digest|slot-x",
			CreatedAt:      now.Add(time.Duration(-i-3) * time.Hour),
			UpdatedAt:      now.Add(time.Duration(-i-3) * time.Hour),
		})
	}
	// A third, currently-stuck attempt for the same key.
	seed(t, store, &ledger.Record{
		ID:             "run_l3",
		Skill:          "digest",
		Status:         ledger.StatusDispatched,
		IdempotencyKey: "digest|slot-x",
		CreatedAt:      now.Add(-2 * time.Hour),
		UpdatedAt:      now.Add(-2 * time.Hour),
	})

	_, _, retries, err := ReconcileStuck(nil, store, now, 45*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(retries) != 0 {
		t.Fatalf("key at the attempt cap must not be re-queued, got %+v", retries)
	}
}

// TestReconcileStuckRunningIsPartialNotReplayed pins the §11 Phase A replay-safety
// rule: a run that died in `running` may have already produced a side effect, so
// reconciliation marks it `partial` (terminal) and never re-dispatches it, even
// though it carried an idempotency key. A pre-engine dispatch for the same skill
// is still lost and retried, so only the replay-unsafe run is held back.
func TestReconcileStuckRunningIsPartialNotReplayed(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	// The digest skill's manifest decides the scope its checkpoint is checked
	// against, so the reconciler can advertise a resume.
	for rel, body := range map[string]string{
		"aeon.toml":                "version = 1\n[skills.digest]\nenabled = true\n",
		"skills/digest/skill.toml": "name = \"digest\"\nentrypoint = \"SKILL.md\"\nwrite_scope = \"own-memory\"\nmodel = \"small\"\n",
		"skills/digest/SKILL.md":   "# digest\n",
	} {
		p := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := config.Load(filepath.Join(ws, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	store := ledger.New(ws)
	now := time.Date(2026, 6, 4, 15, 0, 0, 0, time.UTC)

	running := &ledger.Record{
		ID:             "run_20260604T130000Z_digest_a1b2c3",
		Skill:          "digest",
		Status:         ledger.StatusRunning,
		IdempotencyKey: "digest|slot-running",
		CreatedAt:      now.Add(-2 * time.Hour),
		UpdatedAt:      now.Add(-2 * time.Hour),
	}
	dispatched := &ledger.Record{
		ID:             "run_dispatched",
		Skill:          "digest",
		Status:         ledger.StatusDispatched,
		IdempotencyKey: "digest|slot-dispatched",
		CreatedAt:      now.Add(-2 * time.Hour),
		UpdatedAt:      now.Add(-2 * time.Hour),
	}
	seed(t, store, running)
	seed(t, store, dispatched)
	artifactPath := filepath.Join(ws, "output", "digest", "progress.json")
	if err := os.MkdirAll(filepath.Dir(artifactPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(artifactPath, []byte(`{"fetched":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	artifact, err := checkpoint.CaptureArtifact(ws, "output/digest/progress.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkpoint.Save(ws, &checkpoint.State{
		RunID: "run_20260604T130000Z_digest_a1b2c3", Skill: "digest", Sequence: 2, Stage: "fetch.complete",
		Artifacts: []checkpoint.Artifact{artifact}, CreatedAt: now.Add(-90 * time.Minute), UpdatedAt: now.Add(-90 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	lost, partial, retries, err := ReconcileStuck(cfg, store, now, 45*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if lost != 1 || partial != 1 {
		t.Fatalf("want lost=1 partial=1, got lost=%d partial=%d", lost, partial)
	}
	// Only the pre-engine dispatch is re-queued; the running run is never replayed.
	if len(retries) != 1 || retries[0].IdempotencyKey != "digest|slot-dispatched" {
		t.Fatalf("only the pre-engine dispatch may retry, got %+v", retries)
	}

	got, err := store.Load("run_20260604T130000Z_digest_a1b2c3")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != ledger.StatusPartial {
		t.Fatalf("running run should be marked partial, got %q", got.Status)
	}
	if got.SkillSuccess == nil || *got.SkillSuccess {
		t.Error("partial run must record skill_success=false")
	}
	if got.CompletedAt == nil {
		t.Error("partial run should be stamped completed_at")
	}
	if !strings.Contains(got.Error, "checkpoint 2 (fetch.complete) available") || !strings.Contains(got.Error, "aeon resume run_20260604T130000Z_digest_a1b2c3") {
		t.Errorf("partial run checkpoint guidance = %q", got.Error)
	}

	if d, err := store.Load("run_dispatched"); err != nil || d.Status != ledger.StatusLost {
		t.Errorf("pre-engine dispatch should be lost, got %+v err=%v", d, err)
	}
}

// TestReconcileStuckSkipsOverrideRunRedispatch: a stuck manual run that carried
// a --model override is marked lost with the reason recorded and is not queued
// for re-dispatch. A scheduled re-dispatch cannot carry the override (Run
// refuses a model on a scheduled run), so replaying it would silently run the
// configured model instead.
func TestReconcileStuckSkipsOverrideRunRedispatch(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	store := ledger.New(ws)
	now := time.Date(2026, 6, 4, 15, 0, 0, 0, time.UTC)

	seed(t, store, &ledger.Record{
		ID:             "run_override",
		Skill:          "digest",
		Status:         ledger.StatusDispatched,
		IdempotencyKey: "digest|slot-override",
		ModelOverride:  true,
		CreatedAt:      now.Add(-2 * time.Hour),
		UpdatedAt:      now.Add(-2 * time.Hour),
	})

	lost, _, retries, err := ReconcileStuck(nil, store, now, 45*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if lost != 1 {
		t.Fatalf("want 1 lost run, got %d", lost)
	}
	if len(retries) != 0 {
		t.Fatalf("override run must not be re-dispatched, got %+v", retries)
	}

	got, err := store.Load("run_override")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != ledger.StatusLost {
		t.Fatalf("override run should stay lost, got %q", got.Status)
	}
	if !strings.Contains(got.Error, "override run not re-dispatched") {
		t.Fatalf("skip reason not recorded, error = %q", got.Error)
	}
}

// TestReconcileStuckRedispatchesScheduledRunWithoutOverride: a lost scheduled
// run with no override is still re-dispatched under its key and carries no skip
// reason.
func TestReconcileStuckRedispatchesScheduledRunWithoutOverride(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	store := ledger.New(ws)
	now := time.Date(2026, 6, 4, 15, 0, 0, 0, time.UTC)

	seed(t, store, &ledger.Record{
		ID:             "run_scheduled",
		Skill:          "digest",
		Status:         ledger.StatusDispatched,
		IdempotencyKey: "digest|slot-scheduled",
		CreatedAt:      now.Add(-2 * time.Hour),
		UpdatedAt:      now.Add(-2 * time.Hour),
	})

	_, _, retries, err := ReconcileStuck(nil, store, now, 45*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(retries) != 1 || retries[0].IdempotencyKey != "digest|slot-scheduled" {
		t.Fatalf("scheduled lost run must be re-dispatched under its key, got %+v", retries)
	}

	got, err := store.Load("run_scheduled")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got.Error, "override run not re-dispatched") {
		t.Fatalf("scheduled run must not carry the override skip reason, error = %q", got.Error)
	}
}
