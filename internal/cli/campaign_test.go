package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

const campaignSpec = `{
  "id": "sweep",
  "title": "two step sweep",
  "objective": "review acme/app",
  "targets": [{"repo": "acme/app", "ref": "abc123"}],
  "tasks": [
    {"id": "map", "skill": "digest"},
    {"id": "hunt", "skill": "digest", "var": "it's A1", "model": "deepseek/deepseek-v4-pro", "depends_on": ["map"]}
  ]
}`

func campaignWorkspace(t *testing.T) (ws, spec string) {
	t.Helper()
	t.Setenv("GITHUB_ACTIONS", "")
	ws = t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n[omp]\nbinary = \"omp\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	chdir(t, ws)
	spec = filepath.Join(ws, "spec.json")
	if err := os.WriteFile(spec, []byte(campaignSpec), 0o644); err != nil {
		t.Fatal(err)
	}
	return ws, spec
}

func saveRun(t *testing.T, ws, id, skill, status string, ok *bool, errText string) {
	t.Helper()
	rec := &ledger.Record{ID: id, Skill: skill, Status: status, SkillSuccess: ok, Error: errText, CreatedAt: time.Now().UTC().Add(time.Second)}
	if err := ledger.New(ws).Save(rec); err != nil {
		t.Fatal(err)
	}
}

func run(t *testing.T, args ...string) (int, string) {
	t.Helper()
	return captureStdout(t, func() int { return cmdCampaign(args) })
}

func TestCampaignLifecycleThroughTheCLI(t *testing.T) {
	ws, spec := campaignWorkspace(t)

	if code, out := run(t, "create", spec, "--no-git"); code != 0 || !strings.Contains(out, "created with 2 tasks") {
		t.Fatalf("create: exit %d\n%s", code, out)
	}
	if code, _ := run(t, "create", spec, "--no-git"); code == 0 {
		t.Fatal("created the same campaign twice")
	}
	if code, out := run(t, "list"); code != 0 || !strings.Contains(out, "sweep") || !strings.Contains(out, "0/2 tasks") {
		t.Fatalf("list: exit %d\n%s", code, out)
	}

	code, out := run(t, "next", "sweep")
	if code != 0 || strings.TrimSpace(out) != "map: aeon run digest" {
		t.Fatalf("next = %q, want only the dependency-free task", out)
	}
	if code, _ := run(t, "link", "sweep", "hunt", "run_x", "--no-git"); code == 0 {
		t.Fatal("linked a task whose dependency is unfinished")
	}

	runID := "run_20261105T120000Z_digest_aaaaaa"
	saveRun(t, ws, runID, "digest", ledger.StatusRunning, nil, "")
	if code, out := run(t, "link", "sweep", "map", runID, "--no-git"); code != 0 {
		t.Fatalf("link: exit %d\n%s", code, out)
	}
	if code, out := run(t, "reconcile", "sweep", "--no-git"); code != 0 || !strings.Contains(out, "nothing to reconcile") {
		t.Fatalf("reconcile with no record yet: exit %d\n%s", code, out)
	}

	ok := true
	if err := ledger.New(ws).Save(&ledger.Record{ID: runID, Skill: "digest", Status: ledger.StatusCompleted, SkillSuccess: &ok, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if code, out := run(t, "reconcile", "sweep", "--no-git"); code != 0 || !strings.Contains(out, "map: run "+runID+" completed") {
		t.Fatalf("reconcile: exit %d\n%s", code, out)
	}
	code, out = run(t, "next", "sweep")
	if code != 0 || strings.TrimSpace(out) != `hunt: aeon run digest --var 'it'\''s A1' --model 'deepseek/deepseek-v4-pro'` {
		t.Fatalf("next after map = %q", out)
	}

	if code, out := run(t, "show", "sweep"); code != 0 || !strings.Contains(out, "run "+runID+" (completed)") || !strings.Contains(out, "[deepseek/deepseek-v4-pro]") {
		t.Fatalf("show: exit %d\n%s", code, out)
	}
	if code, _ := run(t, "pause", "sweep", "--no-git"); code != 0 {
		t.Fatal("pause failed")
	}
	if _, out := run(t, "next", "sweep"); !strings.Contains(out, "no task is ready") {
		t.Fatalf("a paused campaign offered work: %q", out)
	}
	if code, _ := run(t, "cancel", "sweep", "--no-git"); code != 0 {
		t.Fatal("cancel failed")
	}
	if code, _ := run(t, "resume", "sweep", "--no-git"); code == 0 {
		t.Fatal("resumed a cancelled campaign")
	}
}

func TestCampaignReconcileTreatsAnUnsuccessfulRunAsFailed(t *testing.T) {
	ws, spec := campaignWorkspace(t)
	run(t, "create", spec, "--no-git")
	runID := "run_20261105T120000Z_digest_bbbbbb"
	saveRun(t, ws, runID, "digest", ledger.StatusRunning, nil, "")
	run(t, "link", "sweep", "map", runID, "--no-git")
	notOK := false
	saveRun(t, ws, runID, "digest", ledger.StatusCompleted, &notOK, "post-run check failed")
	code, out := run(t, "reconcile", "sweep", "--no-git")
	if code != 0 || !strings.Contains(out, "back to pending") || !strings.Contains(out, "post-run check failed") {
		t.Fatalf("a completed run with skill_success=false must not complete the task: exit %d\n%s", code, out)
	}
}

func TestCampaignCreateRejectsBadSpecs(t *testing.T) {
	_, spec := campaignWorkspace(t)
	for name, body := range map[string]string{
		"unknown field": `{"id":"x","objective":"o","tasks":[{"id":"a","skill":"digest"}],"statuz":"done"}`,
		"cycle":         `{"id":"x","objective":"o","tasks":[{"id":"a","skill":"digest","depends_on":["b"]},{"id":"b","skill":"digest","depends_on":["a"]}]}`,
		"not json":      `not json`,
	} {
		if err := os.WriteFile(spec, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, _ := run(t, "create", spec, "--no-git"); code == 0 {
			t.Errorf("%s: create accepted the spec", name)
		}
	}
	if code, out := run(t, "list"); code != 0 || !strings.Contains(out, "no campaigns") {
		t.Fatalf("a rejected spec left a campaign behind: %s", out)
	}
	if code, _ := run(t, "bogus"); code != 2 {
		t.Fatalf("unknown subcommand exit = %d, want 2", code)
	}
}

func TestCampaignNextKeepsTheModelPin(t *testing.T) {
	_, spec := campaignWorkspace(t)
	run(t, "create", spec, "--no-git")
	ws, _ := os.Getwd()
	ok := true
	runID := "run_20261105T120000Z_digest_cccccc"
	saveRun(t, ws, runID, "digest", ledger.StatusRunning, nil, "")
	run(t, "link", "sweep", "map", runID, "--no-git")
	saveRun(t, ws, runID, "digest", ledger.StatusCompleted, &ok, "")
	run(t, "reconcile", "sweep", "--no-git")
	_, out := run(t, "next", "sweep")
	if !strings.Contains(out, "--model 'deepseek/deepseek-v4-pro'") {
		t.Fatalf("next dropped the task's model: %q", out)
	}
}

func TestCampaignLinkRefusesNonRunsAndOtherSkills(t *testing.T) {
	ws, spec := campaignWorkspace(t)
	run(t, "create", spec, "--no-git")
	if code, _ := run(t, "link", "sweep", "map", "../../aeon.toml", "--no-git"); code == 0 {
		t.Fatal("linked a path as a run id")
	}
	if code, _ := run(t, "link", "sweep", "map", "run_20261105T120000Z_digest_zzzzzz", "--no-git"); code == 0 {
		t.Fatal("linked a run that has no record yet, which lets a later record of another skill complete the task")
	}
	other := "run_20261105T120000Z_heartbeat_dddddd"
	if err := ledger.New(ws).Save(&ledger.Record{ID: other, Skill: "heartbeat", Status: ledger.StatusCompleted, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if code, _ := run(t, "link", "sweep", "map", other, "--no-git"); code == 0 {
		t.Fatal("linked a heartbeat run to a digest task")
	}
}

func TestCampaignCreateRejectsPresetStateAndExtraValues(t *testing.T) {
	_, spec := campaignWorkspace(t)
	for name, body := range map[string]string{
		"two values":   `{"id":"x","objective":"o","tasks":[{"id":"a","skill":"digest"}]}{"id":"y"}`,
		"preset state": `{"id":"x","objective":"o","status":"completed","tasks":[{"id":"a","skill":"digest"}]}`,
		"preset task":  `{"id":"x","objective":"o","tasks":[{"id":"a","skill":"digest","status":"completed"}]}`,
		"bad model":    `{"id":"x","objective":"o","tasks":[{"id":"a","skill":"digest","model":"nonsense"}]}`,
	} {
		if err := os.WriteFile(spec, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, _ := run(t, "create", spec, "--no-git"); code == 0 {
			t.Errorf("%s: create accepted the spec", name)
		}
	}
}

func TestCampaignReconcileSavesProgressPastACorruptRecord(t *testing.T) {
	ws, spec := campaignWorkspace(t)
	body := `{"id":"two","objective":"o","tasks":[{"id":"a","skill":"digest"},{"id":"b","skill":"digest"}]}`
	if err := os.WriteFile(spec, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, "create", spec, "--no-git")
	bad, good := "run_20261105T120000Z_digest_eeeeee", "run_20261105T120000Z_digest_ffffff"
	saveRun(t, ws, bad, "digest", ledger.StatusRunning, nil, "")
	saveRun(t, ws, good, "digest", ledger.StatusRunning, nil, "")
	run(t, "link", "two", "a", bad, "--no-git")
	run(t, "link", "two", "b", good, "--no-git")
	if err := os.WriteFile(ledger.New(ws).Path(bad), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	ok := true
	saveRun(t, ws, good, "digest", ledger.StatusCompleted, &ok, "")
	if code, _ := run(t, "reconcile", "two", "--no-git"); code != 1 {
		t.Fatalf("reconcile exit = %d, want 1 for an unreadable record", code)
	}
	if _, out := run(t, "show", "two"); !strings.Contains(out, "b                    completed") {
		t.Fatalf("progress on the readable run was not saved:\n%s", out)
	}
}

func TestCampaignLinkRefusesARunOlderThanTheCampaign(t *testing.T) {
	ws, spec := campaignWorkspace(t)
	run(t, "create", spec, "--no-git")
	old := "run_20260101T000000Z_digest_aaaaaa"
	rec := &ledger.Record{ID: old, Skill: "digest", Status: ledger.StatusCompleted, CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	if err := ledger.New(ws).Save(rec); err != nil {
		t.Fatal(err)
	}
	if code, _ := run(t, "link", "sweep", "map", old, "--no-git"); code == 0 {
		t.Fatal("a digest run from January completed today's task")
	}
}

func TestCampaignRateLimitedRunsAreSkippedAndRetryReopensAFailure(t *testing.T) {
	ws, spec := campaignWorkspace(t)
	run(t, "create", spec, "--no-git")
	for i, id := range []string{"run_20261105T120000Z_digest_aaaaaa", "run_20261105T120100Z_digest_bbbbbb", "run_20261105T120200Z_digest_cccccc"} {
		notOK := false
		saveRun(t, ws, id, "digest", ledger.StatusCompleted, &notOK, "provider limited: 429")
		if code, out := run(t, "link", "sweep", "map", id, "--no-git"); code != 0 {
			t.Fatalf("link %d: %s", i, out)
		}
		if code, out := run(t, "reconcile", "sweep", "--no-git"); code != 0 || !strings.Contains(out, "no attempt spent") {
			t.Fatalf("reconcile %d: exit %d\n%s", i, code, out)
		}
	}
	if _, out := run(t, "show", "sweep"); !strings.Contains(out, "map                  pending") || !strings.Contains(out, "sweep  active") {
		t.Fatalf("rate limits failed the campaign:\n%s", out)
	}

	notOK := false
	id := "run_20261105T120300Z_digest_dddddd"
	saveRun(t, ws, id, "digest", ledger.StatusPartial, &notOK, "killed mid-run")
	run(t, "link", "sweep", "map", id, "--no-git")
	run(t, "reconcile", "sweep", "--no-git")
	if _, out := run(t, "show", "sweep"); !strings.Contains(out, "sweep  failed") {
		t.Fatalf("a partial run should fail the campaign:\n%s", out)
	}
	if code, out := run(t, "retry", "sweep", "map", "--no-git"); code != 0 || !strings.Contains(out, "pending again") {
		t.Fatalf("retry: exit %d\n%s", code, out)
	}
	if _, out := run(t, "show", "sweep"); !strings.Contains(out, "sweep  active") || !strings.Contains(out, "hunt                 pending") {
		t.Fatalf("retry did not reopen the campaign and its dependents:\n%s", out)
	}
	if code, _ := run(t, "retry", "sweep", "map", "--no-git"); code == 0 {
		t.Fatal("retried a task that is not failed")
	}
}

func TestCampaignScopeViolationIsNotASuccess(t *testing.T) {
	ws, spec := campaignWorkspace(t)
	run(t, "create", spec, "--no-git")
	id := "run_20261105T120000Z_digest_eeeeee"
	saveRun(t, ws, id, "digest", ledger.StatusRunning, nil, "")
	run(t, "link", "sweep", "map", id, "--no-git")
	ok, scopeBad := true, false
	rec := &ledger.Record{ID: id, Skill: "digest", Status: ledger.StatusCompleted, SkillSuccess: &ok, ScopeOK: &scopeBad, CreatedAt: time.Now().UTC().Add(time.Second)}
	if err := ledger.New(ws).Save(rec); err != nil {
		t.Fatal(err)
	}
	if _, out := run(t, "reconcile", "sweep", "--no-git"); strings.Contains(out, "completed") {
		t.Fatalf("a run that wrote outside its scope completed the task:\n%s", out)
	}
}

func TestCampaignCancelWhileATaskIsRunningSucceedsAndIsSaved(t *testing.T) {
	ws, spec := campaignWorkspace(t)
	run(t, "create", spec, "--no-git")
	id := "run_20261105T120000Z_digest_aaaaaa"
	saveRun(t, ws, id, "digest", ledger.StatusRunning, nil, "")
	run(t, "link", "sweep", "map", id, "--no-git")
	code, out := run(t, "cancel", "sweep", "--no-git")
	if code != 0 || !strings.Contains(out, "campaign sweep is cancelled") {
		t.Fatalf("cancel with a task running: exit %d\n%s", code, out)
	}
	_, shown := run(t, "show", "sweep")
	if !strings.Contains(shown, "sweep  cancelled") || !strings.Contains(shown, "run "+id+" (open)") {
		t.Fatalf("the cancel was not saved, or lost the run link:\n%s", shown)
	}
}

func TestCampaignAnUnsavedChangeIsNotReportedAsDone(t *testing.T) {
	ws, spec := campaignWorkspace(t)
	run(t, "create", spec, "--no-git")
	dir := filepath.Join(ws, "memory", "campaigns")
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Skip("cannot make the directory read-only here")
	}
	defer os.Chmod(dir, 0o755)
	if f, err := os.CreateTemp(dir, ".probe"); err == nil {
		f.Close()
		os.Remove(f.Name())
		t.Skip("the directory is still writable (running as root?), so the failed save cannot be provoked")
	}
	code, out := run(t, "pause", "sweep", "--no-git")
	if code == 0 || strings.Contains(out, "is paused") {
		t.Fatalf("a pause that could not be saved was reported as done: exit %d\n%s", code, out)
	}
}

func TestCampaignAProviderAuthFailureSpendsAnAttemptButARateLimitDoesNot(t *testing.T) {
	ws, spec := campaignWorkspace(t)
	run(t, "create", spec, "--no-git")
	notOK := false
	for i, tc := range []struct{ id, err, want string }{
		{"run_20261105T120000Z_digest_aaaaaa", "provider auth: 401 invalid key", "attempt 1 of 2"},
		{"run_20261105T120100Z_digest_bbbbbb", "provider limited: 429", "no attempt spent"},
	} {
		saveRun(t, ws, tc.id, "digest", ledger.StatusCompleted, &notOK, tc.err)
		if code, out := run(t, "link", "sweep", "map", tc.id, "--no-git"); code != 0 {
			t.Fatalf("link %d: %s", i, out)
		}
		if _, out := run(t, "reconcile", "sweep", "--no-git"); !strings.Contains(out, tc.want) {
			t.Fatalf("%q: reconcile did not say %q:\n%s", tc.err, tc.want, out)
		}
	}
}
