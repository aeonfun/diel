package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scope"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// A skill with delegate rights can ask for one child run without a shell: it
// writes output/<skill>/followup.json ({"skill": "...", "var": "..."}) and,
// once its own run has finished and succeeded, the engine starts that child
// the way the heartbeat loop does (an engine-trusted parent). The request
// passes the same CanDelegateFrom check as `aeon delegate`, only a file this
// run wrote counts (a stale one from an earlier run is ignored), only a
// top-level run may ask (no chains), and at most one child is started.

// maxFollowUpBytes bounds the request; it matches the typed-handoff cap.
const maxFollowUpBytes = 64 << 10

// FollowUpRel is the workspace-relative path a skill writes its request to.
func FollowUpRel(skillName string) string {
	return "output/" + skillName + "/followup.json"
}

// clearFollowUp removes the skill's follow-up request before a run. The file is
// committed with the run that wrote it, so the next run's removal commits as a
// deletion unless that run asks again. Removal goes through an os.Root, so a
// link a skill planted at or above the path cannot carry it outside the
// workspace.
func clearFollowUp(workspace, skillName string) {
	r, err := os.OpenRoot(workspace)
	if err != nil {
		return
	}
	defer r.Close()
	_ = r.Remove(filepath.FromSlash(FollowUpRel(skillName)))
}

// pendingFollowUp carries the accepted request, with its unredacted var, from
// the run to the dispatch after it.
type pendingFollowUp struct {
	skill string
	v     string
}

// readFollowUp returns the request this run wrote, or nil. A refused request
// comes back with Error set and nothing pending. attended is whether the
// operator started this run by hand; an unattended one may not follow up with
// a disabled skill.
func readFollowUp(cfg *config.File, sk *skill.Skill, changes []scope.Change, redactVals []string, pending *pendingFollowUp, attended, shadow bool) *ledger.FollowUp {
	rel := FollowUpRel(sk.Name)
	fresh := false
	for _, c := range changes {
		if filepath.ToSlash(c.Path) == rel && c.Allowed && c.Kind != "deleted" {
			fresh = true
		}
	}
	if !fresh {
		return nil
	}
	if shadow {
		return &ledger.FollowUp{Error: "shadow run starts no follow-up"}
	}
	raw, _, err := scope.ReadFileNoFollow(cfg.WorkspaceDir, rel)
	if err != nil {
		return &ledger.FollowUp{Error: "read " + rel + ": " + err.Error()}
	}
	if len(raw) > maxFollowUpBytes {
		return &ledger.FollowUp{Error: fmt.Sprintf("%s is %d bytes, over the %d byte limit", rel, len(raw), maxFollowUpBytes)}
	}
	var req struct {
		Skill string `json:"skill"`
		Var   string `json:"var"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return &ledger.FollowUp{Error: rel + ": " + err.Error()}
	}
	req.Skill = strings.TrimSpace(req.Skill)
	fu := &ledger.FollowUp{Skill: req.Skill, Var: redactSecrets(redactVals, req.Var)}
	if !skill.ValidName(req.Skill) {
		fu.Error = fmt.Sprintf("invalid child skill %q", req.Skill)
		return fu
	}
	// A refused request is recorded, not dropped, so a skill whose handoff
	// never ran (no delegate block, a delegated run) says why on its record.
	if pending == nil {
		fu.Error = "only a top-level run can start a follow-up; this run was delegated"
		return fu
	}
	if ok, why := cfg.CanDelegateFrom(sk.Name, req.Skill, "run", attended); !ok {
		fu.Error = "delegate denied: " + why
		return fu
	}
	pending.skill, pending.v = req.Skill, req.Var
	return fu
}

// startFollowUp runs the accepted request once the parent run has finished
// and returns the child's record, or nil when no child started. The parent's
// outcome stands either way; the child's record links back to it, and a child
// that did not succeed alerts the operator itself (alertRunFailure, followUp).
func startFollowUp(ctx context.Context, cfg *config.File, opts Options, parent *ledger.Record, p *pendingFollowUp, deps Deps) *ledger.Record {
	if parent == nil || p == nil || p.skill == "" {
		return nil
	}
	if parent.Status != ledger.StatusCompleted || parent.SkillSuccess == nil || !*parent.SkillSuccess {
		fmt.Fprintf(os.Stderr, "follow-up: %s not started, %s did not succeed\n", p.skill, parent.ID)
		return nil
	}
	child, err := Delegate(ctx, cfg, parent.ID, p.skill, DelegateOptions{
		Action: "run", Var: p.v, EngineParent: true, FollowUp: true,
		NoGit: opts.NoGit, NoNotify: opts.childNoNotify(), NoScore: opts.NoScore,
	}, deps)
	switch {
	case err != nil && child != nil:
		fmt.Fprintf(os.Stderr, "follow-up: %s %s failed: %v\n", p.skill, child.ID, err)
	case err != nil:
		fmt.Fprintf(os.Stderr, "follow-up: %s not started: %v\n", p.skill, err)
	case child != nil:
		fmt.Fprintf(os.Stderr, "follow-up: %s %s %s\n", p.skill, child.ID, followUpOutcome(child))
	}
	return child
}

// FollowUpOutcome is the follow-up child rec's run started and how it ended
// when that child did not succeed, or nil and "" when there is none or it
// succeeded. An operator's stop (interrupted) is not reported. The CLI reads
// it to fail the job or annotate it.
func FollowUpOutcome(rec *ledger.Record) (*ledger.Record, string) {
	if rec == nil || rec.FollowUp == nil || rec.FollowUp.Child == nil {
		return nil, ""
	}
	child := rec.FollowUp.Child
	if child.Status == ledger.StatusCompleted && child.SkillSuccess != nil && *child.SkillSuccess {
		return nil, ""
	}
	if strings.HasPrefix(child.Error, ledger.InterruptedPrefix) {
		return nil, ""
	}
	return child, followUpOutcome(child)
}

// followUpOutcome says how a follow-up child ended. A policy skip and a failed
// skill also finish as status completed, so the status alone would report
// either as done.
func followUpOutcome(child *ledger.Record) string {
	switch {
	case ledger.IsPolicySkip(child.Error):
		return "skipped: " + child.Error
	case child.Status == ledger.StatusCompleted && child.SkillSuccess != nil && !*child.SkillSuccess:
		if child.Error != "" {
			return "failed: " + child.Error
		}
		return "failed"
	}
	return string(child.Status)
}
