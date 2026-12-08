package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/aeonfun/aeon-next/internal/checkpoint"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/scope"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// Resume starts a new governed run from the last explicit replay-safe boundary
// of a failed or partial run. It never reuses the torn execution process and it
// never resumes automatically: the operator first inspects the partial run and
// chooses this command, while Run applies the ordinary scope, capability,
// budget, scoring, publication and notification machinery to the new attempt.
//
// It works only on the machine that ran the original. Checkpoints live under
// .aeon/, which is gitignored, so an Actions runner starts without them.
//
// Nothing the run itself could write decides what the resume may do. Its
// ledger record (memory/events/<id>.json is in every run's write scope), its
// checkpoint and its run dir under .aeon/ can all be rewritten by the
// model, and for a run the engine died under nothing rewrites them afterwards.
// So the skill comes from the run ID the operator names, the write scope a
// checkpoint is checked against from the skill's manifest and aeon.toml (no
// run's scope keeps a write there: scope.IsMutation), and a restored parent
// link must still be a delegation aeon.toml allows. The run's own inputs - var,
// parent, handoff - cannot be authenticated at all, so they are shown and need
// --confirm.
//
// A run that was already resumed is refused unless force is set, so the same
// partial run is not resumed repeatedly by accident.
func Resume(ctx context.Context, cfg *config.File, runID string, force bool, opts Options, deps Deps) (*ledger.Record, error) {
	if !checkpoint.ValidRunID(runID) {
		return nil, fmt.Errorf("invalid run id %q", runID)
	}
	skillName, ok := ledger.SkillFromID(runID)
	if !ok {
		return nil, fmt.Errorf("resume run %s: not a run id the engine issued", runID)
	}
	store := ledger.New(cfg.WorkspaceDir)
	prior, err := store.Load(runID)
	if err != nil {
		return nil, fmt.Errorf("resume run %s: %w", runID, err)
	}
	if prior.ID != runID || prior.Skill != skillName {
		return nil, fmt.Errorf("resume run %s: its ledger record names run %s of skill %s, but the run id is for skill %s; the record was edited", runID, prior.ID, prior.Skill, skillName)
	}
	if err := Resumable(prior); err != nil {
		return nil, err
	}
	if !force {
		by, err := resumedBy(store, runID)
		if err != nil {
			return nil, fmt.Errorf("resume run %s: %w", runID, err)
		}
		if by != "" {
			return nil, fmt.Errorf("run %s was already resumed by %s; pass --force to resume it again", runID, by)
		}
	}
	sk, err := skill.Load(cfg.WorkspaceDir, skillName, cfg.Skill(skillName))
	if err != nil {
		return nil, fmt.Errorf("resume run %s: %w", runID, err)
	}
	state, err := usableCheckpoint(cfg, prior, sk)
	if err != nil {
		return nil, fmt.Errorf("resume run %s: %w", runID, err)
	}
	input, err := loadRunInput(cfg.WorkspaceDir, runID)
	if err != nil {
		return nil, fmt.Errorf("resume run %s: %w", runID, err)
	}
	// The run's input is kept masked for credentials. Resuming from a masked
	// copy would hand the skill a placeholder where a real value was.
	if strings.Contains(input.Var, omp.Redacted) {
		return nil, fmt.Errorf("resume run %s: its input carried a credential the engine does not keep; run it again instead", runID)
	}
	if prior.Handoff != nil && strings.Contains(string(prior.Handoff.Payload), omp.Redacted) {
		return nil, fmt.Errorf("resume run %s: its handoff carried a credential the ledger does not keep; re-run it from its parent", runID)
	}
	// A restored parent link carries the parent's delegate right into the new
	// run, so it must still be one aeon.toml grants, checked as Delegate does.
	if prior.ParentRunID != "" {
		parentSkill, ok := ledger.SkillFromID(prior.ParentRunID)
		if !ok {
			return nil, fmt.Errorf("resume run %s: invalid parent run id %q", runID, prior.ParentRunID)
		}
		if prior.DelegatePerm != "run" {
			return nil, fmt.Errorf("resume run %s: delegate action %q does not dispatch a child", runID, prior.DelegatePerm)
		}
		if ok, reason := cfg.CanDelegate(parentSkill, skillName, prior.DelegatePerm); !ok {
			return nil, fmt.Errorf("resume run %s: delegate denied: %s", runID, reason)
		}
	}
	if restored := restoredInputs(input, prior); restored != "" && !opts.Confirm {
		return nil, fmt.Errorf("resume run %s restores inputs the run recorded itself and could have rewritten: %s. Check them, then pass --confirm", runID, restored)
	}

	var note strings.Builder
	fmt.Fprintf(&note, "Resume failed run %s from replay-safe checkpoint %d (%s). The stage is complete; do not repeat it. Inspect the checkpoint artifacts before continuing, and verify external state before any effectful action.", runID, state.Sequence, state.Stage)
	if len(state.Artifacts) > 0 {
		note.WriteString(" Checkpoint artifacts:")
		for _, artifact := range state.Artifacts {
			fmt.Fprintf(&note, " %s (sha256 %s);", artifact.Path, artifact.SHA256)
		}
	}
	if d := skillDigest(sk); input.SkillDigest == "" || d == "" || d != input.SkillDigest {
		note.WriteString(" This skill's SKILL.md or skill.toml may have changed since that run started, so check the checkpoint still fits the current instructions before relying on it.")
	}

	opts.Skill = skillName
	// The skill gets the input it was started with. The resume instructions go
	// on their own prompt line instead, so a skill that parses its var - a repo
	// target, say - is not handed a paragraph.
	opts.Var = input.Var
	opts.VarSet = input.VarSet
	opts.ResumeNote = note.String()
	opts.Scheduled = false
	// A delegated child keeps its parent and typed handoff. The handoff is the
	// input it was started with, and Run only accepts one on a delegated run.
	opts.ParentRunID = prior.ParentRunID
	opts.DelegatePerm = prior.DelegatePerm
	opts.Handoff = prior.Handoff
	opts.TriggerKind = "resume"
	opts.TriggerRef = runID
	opts.IdempotencyKey = ""
	return Run(ctx, cfg, opts, deps)
}

// usableCheckpoint loads rec's checkpoint and returns it only when it passes
// every check Resume applies: it names the skill, each artifact is one the run
// could have written, and none changed since. Resume and the stuck-run
// reconciler both use it, so the reconciler never advertises a checkpoint
// Resume would refuse.
func usableCheckpoint(cfg *config.File, rec *ledger.Record, sk *skill.Skill) (*checkpoint.State, error) {
	state, err := checkpoint.Load(cfg.WorkspaceDir, rec.ID)
	if err != nil {
		return nil, fmt.Errorf("no usable checkpoint: %w", err)
	}
	if state.Skill != sk.Name {
		return nil, fmt.Errorf("checkpoint skill %s does not match %s", state.Skill, sk.Name)
	}
	// The checkpoint is the run's own claim, and it can be written straight to
	// .aeon/ without going through the tool's scope check. Check it again
	// here before telling a new run that its stage is done. The scope comes from
	// the skill's manifest, as the tool's does; the record's copy can only
	// narrow it, since the run can rewrite its record.
	for _, writeScope := range []string{sk.WriteScope, rec.WriteScope} {
		if err := checkpoint.CheckScope(cfg.WorkspaceDir, state, checkpointAllow(cfg, writeScope, sk.Name, rec.ID)); err != nil {
			return nil, err
		}
	}
	if err := checkpoint.VerifyArtifacts(cfg.WorkspaceDir, state); err != nil {
		return nil, err
	}
	return state, nil
}

// checkpointAllow is the write scope a checkpoint's artifacts are checked
// against: what writeScope lets the run write plus the skill's write grants.
func checkpointAllow(cfg *config.File, writeScope, skillName, runID string) []string {
	allow := scope.Allowed(writeScope, skillName, runID)
	if cfg != nil {
		allow = append(allow, cleanRelPaths(cfg.Skill(skillName).Permissions.Write)...)
	}
	return allow
}

// restoredInputs describes the inputs a resume carries over from the original
// run, or "" when it carries none.
func restoredInputs(in runInput, rec *ledger.Record) string {
	var parts []string
	if in.VarSet {
		parts = append(parts, "var "+strconv.Quote(in.Var))
	}
	if rec.ParentRunID != "" {
		parts = append(parts, "parent "+rec.ParentRunID+" ("+rec.DelegatePerm+")")
	}
	if rec.Handoff != nil {
		parts = append(parts, fmt.Sprintf("handoff %s v%d %s", rec.Handoff.Type, rec.Handoff.Version, string(rec.Handoff.Payload)))
	}
	return strings.Join(parts, ", ")
}

// runInput is what a run was started with that a resume needs back. It lives in
// the gitignored run dir, like the full event input, so an operator's var - a
// target that is not public yet, say - is never committed with the ledger. Var
// is masked for credentials all the same.
type runInput struct {
	Var         string `json:"var,omitempty"`
	VarSet      bool   `json:"var_set,omitempty"`
	SkillDigest string `json:"skill_digest,omitempty"`
}

const runInputFile = "input.json"

func saveRunInput(workspace, runID string, in runInput) error {
	raw, err := json.MarshalIndent(in, "", "  ")
	if err != nil {
		return err
	}
	return ledger.WriteFileAtomic(filepath.Join(workspace, ".aeon", runID, runInputFile), append(raw, '\n'), 0o600)
}

// loadRunInput reads a run's saved input without following a symlink. A run
// with none saved resumes with its config default.
func loadRunInput(workspace, runID string) (runInput, error) {
	var in runInput
	raw, _, err := scope.ReadFileNoFollow(workspace, ".aeon/"+runID+"/"+runInputFile)
	if errors.Is(err, os.ErrNotExist) {
		return in, nil
	}
	if err != nil {
		return in, fmt.Errorf("read run input: %w", err)
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return in, fmt.Errorf("decode run input: %w", err)
	}
	return in, nil
}

// skillDigest fingerprints the skill's manifest and entrypoint, so a resume can
// say when the instructions changed since the checkpoint. "" when either cannot
// be read.
func skillDigest(sk *skill.Skill) string {
	h := sha256.New()
	for _, name := range []string{"skill.toml", sk.Manifest.Entrypoint} {
		raw, err := os.ReadFile(filepath.Join(sk.Dir, name))
		if err != nil {
			return ""
		}
		fmt.Fprintf(h, "%s %d\n", name, len(raw))
		h.Write(raw)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// resumedBy returns the ID of a run already resumed from runID, or "" when there
// is none. Each resume records trigger "resume" with the original as its ref. A
// resume a pre-run check skipped (missing auth, the spend cap) never started
// omp, so it does not count.
func resumedBy(store *ledger.Store, runID string) (string, error) {
	recs, err := store.List()
	if err != nil {
		return "", err
	}
	for _, r := range recs {
		if r == nil || r.TriggerKind != "resume" || r.TriggerRef != runID {
			continue
		}
		if r.Status == ledger.StatusCompleted && r.Attempts == 0 {
			continue
		}
		return r.ID, nil
	}
	return "", nil
}

// Resumable reports whether a run's status lets it resume: only a partial run
// or a completed run whose skill failed has a checkpoint worth picking up. The
// TUI checks it before asking to confirm, so a completed run is refused at once.
func Resumable(prior *ledger.Record) error {
	failedCompleted := prior.Status == ledger.StatusCompleted && prior.SkillSuccess != nil && !*prior.SkillSuccess
	if prior.Status != ledger.StatusPartial && !failedCompleted {
		state := string(prior.Status)
		if prior.Status == ledger.StatusCompleted {
			state = "completed with no failure reported"
		}
		return fmt.Errorf("run %s is %s, so there is nothing to resume: resume continues a partial run, or a completed run whose skill reported a failure", prior.ID, state)
	}
	return nil
}
