package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// auditSkill is sc-audit's contract on the heartbeat skill: a required hunter
// batch, a declared skip row, and the independent-review post-run check.
func auditSkill(t *testing.T, root string) *config.File {
	t.Helper()
	return requireTool(t, root, `tools = ["read", "write", "task"]`, requireHunters+
		"\nviolation_keep = [\"memory/heartbeat/skipped.json\"]"+
		"\npost_run_checks = [\"independent-review-v1\"]")
}

// auditRun runs the skill with a trace, writing files (workspace-relative path
// to body) as the agent would.
func auditRun(t *testing.T, root string, trace string, files map[string]string) (*ledger.Record, error) {
	t.Helper()
	cfg := auditSkill(t, root)
	fake := &fakeOMP{text: "HEARTBEAT_OK", rawJSONL: []byte(trace)}
	fake.inspect = func(omp.Request) error {
		for rel, body := range files {
			p := filepath.Join(root, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				return err
			}
		}
		return nil
	}
	return runWith(t, cfg, fake, Options{NoScore: true, NoNotify: true}, &recordingGit{})
}

const auditManifest = "output/heartbeat/scratch/coverage.json"

// The lens batch ran, so required_tool_work passes, but the scanner refuted
// its own candidates and said so. That is the self-review fallback sc-audit
// used to allow; it fails and the manifest does not survive.
func TestIndependentReviewFailsSelfVerifiedAudit(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	rec, err := auditRun(t, root, hunterBatch("h1"), map[string]string{
		auditManifest: `{"status":"complete","hunters":"task","verifier":"self"}`,
	})
	if err == nil || !strings.Contains(err.Error(), "self-review is not an independent audit") {
		t.Fatalf("Run err = %v, want the self verifier rejected", err)
	}
	if rec.SkillSuccess == nil || *rec.SkillSuccess || ledger.IsPolicySkip(rec.Error) {
		t.Fatalf("skill_success = %v error = %q, want an ordinary failure", rec.SkillSuccess, rec.Error)
	}
	if _, err := os.Stat(filepath.Join(root, auditManifest)); !os.IsNotExist(err) {
		t.Fatalf("the self-reviewed manifest survived rollback: %v", err)
	}
}

func TestIndependentReviewFailsAuditWithNoManifest(t *testing.T) {
	t.Parallel()
	rec, err := auditRun(t, t.TempDir(), hunterBatch("h1"), map[string]string{
		"output/heartbeat/scratch/notes.md": "sweep table\n",
	})
	if err == nil || !strings.Contains(err.Error(), "wrote no coverage manifest") {
		t.Fatalf("Run err = %v, want the missing manifest rejected", err)
	}
	if rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatalf("skill_success = %v, want false", rec.SkillSuccess)
	}
}

func TestIndependentReviewPassesTaskReviewedAudit(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	rec, err := auditRun(t, root, hunterBatch("h1")+verifierCall("v1"), map[string]string{
		auditManifest: `{"status":"complete","hunters":"task","verifier":"task"}`,
	})
	if err != nil {
		t.Fatalf("Run err = %v, want a task-reviewed audit accepted", err)
	}
	if rec.SkillSuccess == nil || !*rec.SkillSuccess {
		t.Fatalf("skill_success = %v, want true", rec.SkillSuccess)
	}
	if _, err := os.Stat(filepath.Join(root, auditManifest)); err != nil {
		t.Fatalf("a passing audit's manifest was reverted: %v", err)
	}
}

// sc-audit's follow-up rounds (round > 1), no-target and no-solidity exits
// launch no lens batch. They write the declared skip row and end as a policy
// skip; everything else they wrote, a self-reviewed manifest included, is
// reverted rather than checked.
func TestIndependentReviewSkipIsAPolicySkip(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	rec, err := auditRun(t, root, execEvents("b1", "bash", `{"command":"true"}`, ""), map[string]string{
		"memory/heartbeat/skipped.json":     `[{"target":null,"reason":"follow-up-round","round":2}]`,
		"output/heartbeat/scratch/notes.md": "lens 1 notes\n",
		auditManifest:                       `{"hunters":"self","verifier":"self"}`,
	})
	if err != nil {
		t.Fatalf("Run err = %v, want a declared skip to exit cleanly", err)
	}
	if !ledger.IsPolicySkip(rec.Error) {
		t.Fatalf("record error = %q, want a policy skip", rec.Error)
	}
	if _, err := os.Stat(filepath.Join(root, "memory/heartbeat/skipped.json")); err != nil {
		t.Fatalf("the skip row did not survive: %v", err)
	}
	for _, rel := range []string{auditManifest, "output/heartbeat/scratch/notes.md"} {
		if _, err := os.Stat(filepath.Join(root, rel)); !os.IsNotExist(err) {
			t.Fatalf("%s survived a skip: %v", rel, err)
		}
	}
}
