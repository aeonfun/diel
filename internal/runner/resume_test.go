package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/checkpoint"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/skill"
)

func TestResumeCarriesVerifiedCheckpointIntoNewRun(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	store := ledger.New(cfg.WorkspaceDir)
	priorID := "run_20260928T120000Z_heartbeat_a1b2c3"
	prior := &ledger.Record{ID: priorID, Skill: "heartbeat", Status: ledger.StatusPartial, CreatedAt: time.Now()}
	if err := store.Save(prior); err != nil {
		t.Fatal(err)
	}
	artifactPath := filepath.Join(cfg.WorkspaceDir, "output", "heartbeat", "progress.json")
	if err := os.MkdirAll(filepath.Dir(artifactPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(artifactPath, []byte(`{"stage":"collected"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	artifact, err := checkpoint.CaptureArtifact(cfg.WorkspaceDir, "output/heartbeat/progress.json")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := checkpoint.Save(cfg.WorkspaceDir, &checkpoint.State{RunID: priorID, Skill: "heartbeat", Sequence: 1, Stage: "collect.complete", Artifacts: []checkpoint.Artifact{artifact}, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}

	fake := &fakeOMP{text: "resumed result"}
	deps := Deps{OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return now.Add(time.Minute) }}
	rec, err := Resume(context.Background(), cfg, priorID, false, Options{NoGit: true, NoNotify: true, NoScore: true}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if rec.TriggerKind != "resume" || rec.TriggerRef != priorID {
		t.Fatalf("resume trigger = %q %q", rec.TriggerKind, rec.TriggerRef)
	}
	// The resume instructions ride on their own user-prompt line, not in the
	// skill's var, so a skill that parses its var still gets the var it started
	// with, and not in the system prompt, which must stay cacheable across runs.
	if fake.calls != 1 || !strings.Contains(fake.last.Prompt, "collect.complete") || !strings.Contains(fake.last.Prompt, "output/heartbeat/progress.json") {
		t.Fatalf("resume prompt = %q", fake.last.Prompt)
	}
	if strings.Contains(fake.last.AppendSys, "collect.complete") {
		t.Fatalf("resume instructions leaked into the system prompt: %q", fake.last.AppendSys)
	}
	if strings.Contains(fake.last.Prompt, "Operator var:") {
		t.Fatalf("resume instructions leaked into the skill's var: %q", fake.last.Prompt)
	}
	var sawWorkspace, sawRun bool
	for _, entry := range fake.last.ExtraEnv {
		sawWorkspace = sawWorkspace || entry == "AEON_WORKSPACE="+cfg.WorkspaceDir
		sawRun = sawRun || strings.HasPrefix(entry, "AEON_RUN_ID=run_")
	}
	if !sawWorkspace || !sawRun {
		t.Fatalf("run identity env = %v", fake.last.ExtraEnv)
	}

	if err := os.WriteFile(artifactPath, []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	blocked := &fakeOMP{text: "must not run"}
	blockedDeps := Deps{OMP: blocked, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return now.Add(2 * time.Minute) }}
	// force: the first call above already resumed this run, and this checks
	// tamper detection, not the resume-once guard.
	if _, err := Resume(context.Background(), cfg, priorID, true, Options{NoGit: true}, blockedDeps); err == nil || !strings.Contains(err.Error(), "changed after checkpoint") {
		t.Fatalf("tampered checkpoint error = %v", err)
	}
	if blocked.calls != 0 {
		t.Fatal("tampered checkpoint reached omp")
	}
}

// resumeFixture saves a partial run of heartbeat and a checkpoint for it naming
// artifacts, and returns the loaded config and the prior run's ID.
func resumeFixture(t *testing.T, prior ledger.Record, artifacts ...string) (*config.File, string) {
	t.Helper()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if prior.ID == "" {
		prior.ID = "run_20260928T120000Z_heartbeat_a1b2c3"
	}
	prior.Skill, prior.Status, prior.CreatedAt = "heartbeat", ledger.StatusPartial, time.Now()
	if err := ledger.New(cfg.WorkspaceDir).Save(&prior); err != nil {
		t.Fatal(err)
	}
	var captured []checkpoint.Artifact
	for _, rel := range artifacts {
		abs := filepath.Join(cfg.WorkspaceDir, filepath.FromSlash(rel))
		if _, err := os.Stat(abs); os.IsNotExist(err) {
			if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(abs, []byte(`{"stage":"collected"}`), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		a, err := checkpoint.CaptureArtifact(cfg.WorkspaceDir, rel)
		if err != nil {
			t.Fatal(err)
		}
		captured = append(captured, a)
	}
	now := time.Now().UTC()
	if err := checkpoint.Save(cfg.WorkspaceDir, &checkpoint.State{RunID: prior.ID, Skill: "heartbeat", Sequence: 1, Stage: "collect.complete", Artifacts: captured, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	return cfg, prior.ID
}

func resumeDeps(fake *fakeOMP) Deps {
	return Deps{OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return time.Now().UTC().Add(time.Minute) }}
}

var quiet = Options{NoGit: true, NoNotify: true, NoScore: true}

// Blocker 1. .aeon/ is skipped by scope snapshots, so the model can write a
// checkpoint directly - not through the tool's scope check - naming a file it
// was never allowed to write. The hash is genuine, so VerifyArtifacts alone
// passes it. Resume must re-check scope, or it tells the new run the stage is
// done on the strength of a forged claim.
func TestResumeRefusesForgedOutOfScopeCheckpoint(t *testing.T) {
	t.Parallel()
	cfg, priorID := resumeFixture(t, ledger.Record{WriteScope: "own-memory"}, "notes/forged.txt")
	fake := &fakeOMP{text: "must not run"}
	_, err := Resume(context.Background(), cfg, priorID, false, quiet, resumeDeps(fake))
	if err == nil || !strings.Contains(err.Error(), "outside the run write scope") {
		t.Fatalf("forged out-of-scope checkpoint resumed: err = %v", err)
	}
	if fake.calls != 0 {
		t.Fatal("a forged checkpoint reached omp")
	}
}

// The stuck-run reconciler tells the operator a resume is available. It must
// not point them at a forged checkpoint either.
func TestReconcileDoesNotAdvertiseForgedCheckpoint(t *testing.T) {
	t.Parallel()
	cfg, priorID := resumeFixture(t, ledger.Record{WriteScope: "own-memory"}, "notes/forged.txt")
	store := ledger.New(cfg.WorkspaceDir)
	rec, err := store.Load(priorID)
	if err != nil {
		t.Fatal(err)
	}
	rec.Status = ledger.StatusRunning
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}
	// Advance the clock rather than backdating the record: Save stamps
	// UpdatedAt with now, so a backdated record is never old enough to reconcile
	// and this test would pass without ever reaching the code it covers.
	_, partial, _, err := ReconcileStuck(cfg, store, time.Now().Add(2*time.Hour), 45*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if partial != 1 {
		t.Fatalf("the stuck run was not reconciled (partial=%d), so this test covers nothing", partial)
	}
	after, err := store.Load(priorID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(after.Error, "aeon resume") {
		t.Fatalf("reconciler advertised a forged checkpoint: %q", after.Error)
	}
}

// resumeWithInput saves runInput for priorID as Run would have at its start.
func resumeWithInput(t *testing.T, cfg *config.File, priorID string, in runInput) {
	t.Helper()
	if err := saveRunInput(cfg.WorkspaceDir, priorID, in); err != nil {
		t.Fatal(err)
	}
}

// newRunInput reads back the input a resumed run saved for itself.
func newRunInput(t *testing.T, cfg *config.File, runID string) runInput {
	t.Helper()
	in, err := loadRunInput(cfg.WorkspaceDir, runID)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

var confirmed = Options{NoGit: true, NoNotify: true, NoScore: true, Confirm: true}

// The ledger record is in the run's own write scope, and for a run the engine
// died under nothing rewrites it. A record forged to a broad write scope must
// not widen what the checkpoint is checked against: the skill's manifest
// decides that.
func TestResumeRefusesForgedRecordScope(t *testing.T) {
	t.Parallel()
	cfg, priorID := resumeFixture(t, ledger.Record{WriteScope: "workspace"}, "notes/forged.txt")
	fake := &fakeOMP{text: "must not run"}
	_, err := Resume(context.Background(), cfg, priorID, false, confirmed, resumeDeps(fake))
	if err == nil || !strings.Contains(err.Error(), "outside the run write scope") {
		t.Fatalf("checkpoint passed on a forged record scope: err = %v", err)
	}
	if fake.calls != 0 {
		t.Fatal("a forged record scope reached omp")
	}

	// The reconciler must not advertise it either.
	store := ledger.New(cfg.WorkspaceDir)
	rec, err := store.Load(priorID)
	if err != nil {
		t.Fatal(err)
	}
	rec.Status = ledger.StatusRunning
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}
	if _, partial, _, err := ReconcileStuck(cfg, store, time.Now().Add(2*time.Hour), 45*time.Minute); err != nil || partial != 1 {
		t.Fatalf("reconcile partial=%d err=%v", partial, err)
	}
	if after, _ := store.Load(priorID); strings.Contains(after.Error, "aeon resume") {
		t.Fatalf("reconciler advertised a checkpoint on a forged record scope: %q", after.Error)
	}
}

// The run ID names the skill. A record edited to another skill - to resume a
// different skill from this run's checkpoint - is refused.
func TestResumeRefusesRecordWithEditedSkill(t *testing.T) {
	t.Parallel()
	cfg, priorID := resumeFixture(t, ledger.Record{}, "output/heartbeat/progress.json")
	store := ledger.New(cfg.WorkspaceDir)
	rec, err := store.Load(priorID)
	if err != nil {
		t.Fatal(err)
	}
	rec.Skill = "monolith"
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{text: "must not run"}
	if _, err := Resume(context.Background(), cfg, priorID, false, confirmed, resumeDeps(fake)); err == nil || !strings.Contains(err.Error(), "record was edited") {
		t.Fatalf("resume of an edited record = %v, want refused", err)
	}
	if fake.calls != 0 {
		t.Fatal("an edited record reached omp")
	}
}

// A run can rewrite its saved input to retarget the resumed run. The input
// cannot be authenticated, so it is shown and needs --confirm.
func TestResumeRestoredInputNeedsConfirm(t *testing.T) {
	t.Parallel()
	cfg, priorID := resumeFixture(t, ledger.Record{}, "output/heartbeat/progress.json")
	resumeWithInput(t, cfg, priorID, runInput{Var: "attacker/repo", VarSet: true})
	fake := &fakeOMP{text: "must not run"}
	_, err := Resume(context.Background(), cfg, priorID, false, quiet, resumeDeps(fake))
	if err == nil || !strings.Contains(err.Error(), "--confirm") || !strings.Contains(err.Error(), "attacker/repo") {
		t.Fatalf("resume restoring a var without --confirm = %v, want refused naming the var", err)
	}
	if fake.calls != 0 {
		t.Fatal("an unconfirmed restored input reached omp")
	}
}

// A restored parent link carries the parent's delegate right, so it must still
// be a delegation aeon.toml allows.
func TestResumeRechecksRestoredDelegation(t *testing.T) {
	t.Parallel()
	cfg, priorID := resumeFixture(t, ledger.Record{ParentRunID: "run_20260928T110000Z_monolith_ffffff", DelegatePerm: "run"}, "output/heartbeat/progress.json")
	fake := &fakeOMP{text: "must not run"}
	if _, err := Resume(context.Background(), cfg, priorID, false, confirmed, resumeDeps(fake)); err == nil || !strings.Contains(err.Error(), "delegate denied") {
		t.Fatalf("resume with a parent aeon.toml does not allow = %v, want delegate denied", err)
	}
	if fake.calls != 0 {
		t.Fatal("an unauthorized parent link reached omp")
	}
}

// Resume used to replace the skill's input with its own paragraph, so a skill
// that needs a target in its var resumed pointed at nothing.
func TestResumeKeepsOperatorVar(t *testing.T) {
	t.Parallel()
	cfg, priorID := resumeFixture(t, ledger.Record{}, "output/heartbeat/progress.json")
	resumeWithInput(t, cfg, priorID, runInput{Var: "owner/repo", VarSet: true})
	fake := &fakeOMP{text: "ok"}
	rec, err := Resume(context.Background(), cfg, priorID, false, confirmed, resumeDeps(fake))
	if err != nil {
		t.Fatal(err)
	}
	if in := newRunInput(t, cfg, rec.ID); in.Var != "owner/repo" || !in.VarSet {
		t.Fatalf("resumed run var = %q set=%v, want owner/repo explicitly set", in.Var, in.VarSet)
	}
	if !strings.Contains(fake.last.Prompt, "owner/repo") {
		t.Fatalf("the skill did not get its var back: %q", fake.last.Prompt)
	}
}

// A run that used the skill's config default had no explicit var. The resumed
// run must not turn that into an explicit empty var, which would suppress the
// default.
func TestResumeKeepsConfigDefault(t *testing.T) {
	t.Parallel()
	cfg, priorID := resumeFixture(t, ledger.Record{}, "output/heartbeat/progress.json")
	resumeWithInput(t, cfg, priorID, runInput{})
	rec, err := Resume(context.Background(), cfg, priorID, false, quiet, resumeDeps(&fakeOMP{text: "ok"}))
	if err != nil {
		t.Fatal(err)
	}
	if newRunInput(t, cfg, rec.ID).VarSet {
		t.Fatal("a run that used its config default resumed with an explicit var")
	}
}

// The var is kept in the gitignored run dir, not the committed ledger record,
// so a target that is not public yet is never pushed with memory/events.
func TestRunKeepsVarOutOfCommittedRecord(t *testing.T) {
	t.Parallel()
	cfg, _ := resumeFixture(t, ledger.Record{}, "output/heartbeat/progress.json")
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", Var: "private-org/unreleased", VarSet: true, NoGit: true, NoNotify: true, NoScore: true}, resumeDeps(&fakeOMP{text: "ok"}))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(ledger.New(cfg.WorkspaceDir).Path(rec.ID))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "private-org/unreleased") {
		t.Fatalf("the var was committed with the ledger record:\n%s", raw)
	}
	if in := newRunInput(t, cfg, rec.ID); in.Var != "private-org/unreleased" || !in.VarSet {
		t.Fatalf("run input = %+v, want the var kept for resume", in)
	}
}

// The same partial run could be resumed any number of times. A second resume is
// refused unless forced.
func TestResumeRefusesSecondResumeWithoutForce(t *testing.T) {
	t.Parallel()
	cfg, priorID := resumeFixture(t, ledger.Record{}, "output/heartbeat/progress.json")
	first, err := Resume(context.Background(), cfg, priorID, false, quiet, resumeDeps(&fakeOMP{text: "ok"}))
	if err != nil {
		t.Fatal(err)
	}
	again := &fakeOMP{text: "must not run"}
	_, err = Resume(context.Background(), cfg, priorID, false, quiet, resumeDeps(again))
	if err == nil || !strings.Contains(err.Error(), "already resumed by "+first.ID) {
		t.Fatalf("second resume = %v, want refused naming %s", err, first.ID)
	}
	if again.calls != 0 {
		t.Fatal("a refused second resume reached omp")
	}
	if _, err := Resume(context.Background(), cfg, priorID, true, quiet, resumeDeps(&fakeOMP{text: "ok"})); err != nil {
		t.Fatalf("forced second resume refused: %v", err)
	}
}

// A resume that a pre-run check skipped (no auth, the spend cap) never ran, so
// it does not use up the one unforced resume.
func TestResumeSkippedResumeDoesNotCount(t *testing.T) {
	t.Parallel()
	cfg, priorID := resumeFixture(t, ledger.Record{}, "output/heartbeat/progress.json")
	skipped := &ledger.Record{ID: "run_20260928T130000Z_heartbeat_0a0b0c", Skill: "heartbeat", Status: ledger.StatusCompleted, SkillSuccess: ledger.Bool(false), TriggerKind: "resume", TriggerRef: priorID, Error: "spend cap", CreatedAt: time.Now()}
	if err := ledger.New(cfg.WorkspaceDir).Save(skipped); err != nil {
		t.Fatal(err)
	}
	if _, err := Resume(context.Background(), cfg, priorID, false, quiet, resumeDeps(&fakeOMP{text: "ok"})); err != nil {
		t.Fatalf("resume after a skipped resume refused: %v", err)
	}
}

// A delegated child's typed handoff is the input it was started with, and Run
// only accepts a handoff on a run that has a parent. Resume used to clear the
// parent link, so a resumed child lost both.
func TestResumeKeepsDelegatedHandoff(t *testing.T) {
	t.Parallel()
	handoff := &ledger.Handoff{Type: "scan.request", Version: 1, Payload: []byte(`{"repo":"owner/repo"}`)}
	cfg, priorID := resumeFixture(t, ledger.Record{ParentRunID: "run_20260928T110000Z_monolith_ffffff", DelegatePerm: "run", Handoff: handoff}, "output/heartbeat/progress.json")
	cfg.Skills["monolith"] = config.SkillConfig{
		Delegate: config.SkillDelegate{Skills: []string{"heartbeat"}, Actions: []string{"run"}},
	}
	if _, err := Resume(context.Background(), cfg, priorID, false, quiet, resumeDeps(&fakeOMP{text: "must not run"})); err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Fatalf("restoring a parent and handoff without --confirm = %v, want refused", err)
	}
	rec, err := Resume(context.Background(), cfg, priorID, false, confirmed, resumeDeps(&fakeOMP{text: "ok"}))
	if err != nil {
		t.Fatal(err)
	}
	if rec.ParentRunID != "run_20260928T110000Z_monolith_ffffff" {
		t.Fatalf("resumed child lost its parent: %q", rec.ParentRunID)
	}
	// Compared by value: the ledger re-indents a handoff payload when it saves.
	var got map[string]string
	if rec.Handoff == nil || json.Unmarshal(rec.Handoff.Payload, &got) != nil || got["repo"] != "owner/repo" || rec.Handoff.Type != "scan.request" {
		t.Fatalf("resumed child lost its handoff: %+v", rec.Handoff)
	}
}

// The run's input is kept masked for credentials. Resuming from the masked copy
// would hand the skill a placeholder where the real value was.
func TestResumeRefusesMaskedInput(t *testing.T) {
	t.Parallel()
	cfg, priorID := resumeFixture(t, ledger.Record{}, "output/heartbeat/progress.json")
	resumeWithInput(t, cfg, priorID, runInput{Var: "token=[REDACTED]", VarSet: true})
	fake := &fakeOMP{text: "must not run"}
	_, err := Resume(context.Background(), cfg, priorID, false, confirmed, resumeDeps(fake))
	if err == nil || !strings.Contains(err.Error(), "credential the engine does not keep") {
		t.Fatalf("resume from a masked var = %v, want refused", err)
	}
	if fake.calls != 0 {
		t.Fatal("a masked input reached omp")
	}
}

// A checkpoint recorded under older instructions is still resumable, but the
// new run is told the skill changed.
func TestResumeNotesChangedSkill(t *testing.T) {
	t.Parallel()
	cfg, priorID := resumeFixture(t, ledger.Record{}, "output/heartbeat/progress.json")
	sk, err := skill.Load(cfg.WorkspaceDir, "heartbeat", cfg.Skill("heartbeat"))
	if err != nil {
		t.Fatal(err)
	}
	resumeWithInput(t, cfg, priorID, runInput{SkillDigest: skillDigest(sk)})
	same := &fakeOMP{text: "ok"}
	if _, err := Resume(context.Background(), cfg, priorID, false, quiet, resumeDeps(same)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(same.last.AppendSys, "may have changed") {
		t.Fatal("an unchanged skill was reported changed")
	}
	if err := os.WriteFile(filepath.Join(cfg.WorkspaceDir, "skills", "heartbeat", "SKILL.md"), []byte("# heartbeat v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	changed := &fakeOMP{text: "ok"}
	if _, err := Resume(context.Background(), cfg, priorID, true, quiet, resumeDeps(changed)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(changed.last.Prompt, "may have changed") {
		t.Fatalf("a changed skill was not noted: %q", changed.last.Prompt)
	}
}

// A completed run with no reported failure has nothing to resume; the
// refusal says so and which runs can resume.
func TestResumeRefusesCompletedRunPlainly(t *testing.T) {
	t.Parallel()
	cfg, priorID := resumeFixture(t, ledger.Record{}, "output/heartbeat/progress.json")
	store := ledger.New(cfg.WorkspaceDir)
	rec, err := store.Load(priorID)
	if err != nil {
		t.Fatal(err)
	}
	rec.Status = ledger.StatusCompleted
	rec.SkillSuccess = ledger.Bool(true)
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}
	_, err = Resume(context.Background(), cfg, priorID, false, quiet, resumeDeps(&fakeOMP{text: "must not run"}))
	if err == nil || !strings.Contains(err.Error(), "completed with no failure reported, so there is nothing to resume") {
		t.Fatalf("resume of a completed run = %v", err)
	}
}
