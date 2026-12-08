package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/postrun"
)

// requireTool writes an instance whose heartbeat skill declares tools plus any
// extra manifest lines, and returns its loaded config.
func requireTool(t *testing.T, root, tools, extra string) *config.File {
	t.Helper()
	writeInstance(t, root)
	manifest := filepath.Join(root, "skills", "heartbeat", "skill.toml")
	b, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	b = []byte(strings.Replace(string(b), `tools = ["read", "write"]`, tools, 1))
	if err := os.WriteFile(manifest, append(b, []byte(extra+"\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func runWithTrace(t *testing.T, cfg *config.File, raw string, opts Options, git gitpub.Publisher) (*ledger.Record, error) {
	t.Helper()
	return runWith(t, cfg, &fakeOMP{text: "HEARTBEAT_OK", rawJSONL: []byte(raw)}, opts, git)
}

func runWith(t *testing.T, cfg *config.File, inv omp.Invoker, opts Options, git gitpub.Publisher) (*ledger.Record, error) {
	t.Helper()
	if opts.Skill == "" {
		opts.Skill = "heartbeat"
	}
	if git == nil {
		git = noopGit{}
	}
	return Run(context.Background(), cfg, opts, Deps{
		OMP:    inv,
		Git:    git,
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 9, 30, 18, 0, 0, 0, time.UTC) },
	})
}

// execEvents renders a completed tool execution: a start and its matching end.
func execEvents(id, name, args, end string) string {
	return `{"type":"tool_execution_start","toolCallId":"` + id + `","toolName":"` + name + `","args":` + args + `}` + "\n" +
		`{"type":"tool_execution_end","toolCallId":"` + id + `","toolName":"` + name + `","result":"ok"` + end + `}` + "\n"
}

// hunterBatch is vuln-scanner step 4's shape: every hunter launched in one call.
func hunterBatch(id string) string {
	return execEvents(id, "task", `{"context":"hunt","tasks":[{"prompt":"injection"},{"prompt":"wildcard"}]}`, "")
}

// verifierCall is step 6's shape: one sub-agent per call.
func verifierCall(id string) string {
	return execEvents(id, "task", `{"context":"verify","tasks":[{"prompt":"refute f1"}]}`, "")
}

const requireHunters = "required_tool_work = { task = 2 }"

func TestRequiredToolMissingFailsRun(t *testing.T) {
	t.Parallel()
	cfg := requireTool(t, t.TempDir(), `tools = ["read", "write", "task"]`, requireHunters)
	rec, err := runWithTrace(t, cfg, execEvents("c1", "bash", `{"command":"true"}`, ""),
		Options{NoGit: true, NoScore: true, NoNotify: true}, nil)
	if err == nil || !strings.Contains(err.Error(), "task needs one batch of at least 2") {
		t.Fatalf("Run err = %v, want the missing batch named", err)
	}
	if rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatalf("skill_success = %v, want false", rec.SkillSuccess)
	}
	if rec.ScoreStatus != ledger.ScoreSkipped {
		t.Fatalf("score status = %q, want skipped", rec.ScoreStatus)
	}
	if rec.ResultPath != "" {
		t.Fatalf("result path = %q, want no accepted result", rec.ResultPath)
	}
}

// omp's `task` tool takes the whole batch in one call, and vuln-scanner step 4
// launches every hunter in one batch. A clean audit launches no verifiers, so a
// run that followed the skill exactly makes exactly one call. Its state must
// also survive - the full revert applies only to a run that failed the check.
func TestRequiredToolBatchedCallSatisfiesCount(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := requireTool(t, root, `tools = ["read", "write", "task"]`, requireHunters)
	row := filepath.Join(root, "memory", "heartbeat", "scanned.json")
	rec, err := runWith(t, cfg, &fakeOMP{text: "HEARTBEAT_OK", writeOK: row, rawJSONL: []byte(hunterBatch("c1"))},
		Options{NoScore: true, NoNotify: true}, nil)
	if err != nil {
		t.Fatalf("one batched call carrying 2 hunters must satisfy task = 2: %v", err)
	}
	if rec.SkillSuccess == nil || !*rec.SkillSuccess {
		t.Fatalf("skill_success = %v, want true", rec.SkillSuccess)
	}
	if _, err := os.Stat(row); err != nil {
		t.Fatalf("a passing run's state was reverted: %v", err)
	}
}

// The bypass the requirement exists to close. vuln-scanner step 6 launches each
// quorum verifier as a separate one-agent call, so three of them used to sum to
// 3 units and satisfy task = 2 with zero hunters run. Separate calls do not add
// up to a batch.
func TestRequiredToolVerifierCallsDoNotStandInForHunters(t *testing.T) {
	t.Parallel()
	cfg := requireTool(t, t.TempDir(), `tools = ["read", "write", "task"]`, requireHunters)
	_, err := runWithTrace(t, cfg, verifierCall("v1")+verifierCall("v2")+verifierCall("v3"),
		Options{NoGit: true, NoScore: true, NoNotify: true}, nil)
	if err == nil || !strings.Contains(err.Error(), "largest completed: 1") {
		t.Fatalf("three single-agent verifier calls satisfied a two-hunter batch requirement: err = %v", err)
	}
}

func TestRequiredToolErroredCallDoesNotCount(t *testing.T) {
	t.Parallel()
	cfg := requireTool(t, t.TempDir(), `tools = ["read", "write", "task"]`, requireHunters)
	_, err := runWithTrace(t, cfg, execEvents("c1", "task", `{"tasks":[{"prompt":"a"},{"prompt":"b"}]}`, `,"isError":true`),
		Options{NoGit: true, NoScore: true, NoNotify: true}, nil)
	if err == nil || !strings.Contains(err.Error(), "task needs one batch") {
		t.Fatalf("an errored batch counted as work: err = %v", err)
	}
}

// A call the run never awaited is not evidence: omp handed control back and the
// run finalized without its result.
func TestRequiredToolBackgroundedCallDoesNotCount(t *testing.T) {
	t.Parallel()
	cfg := requireTool(t, t.TempDir(), `tools = ["read", "write", "task"]`, requireHunters)
	raw := `{"type":"tool_execution_start","toolCallId":"c1","toolName":"task","args":{"tasks":[{"a":1},{"b":2}]}}` + "\n" +
		`{"type":"tool_execution_end","toolCallId":"c1","toolName":"task","result":"Backgrounded as job bg_1; result will be delivered automatically."}` + "\n"
	if _, err := runWithTrace(t, cfg, raw, Options{NoGit: true, NoScore: true, NoNotify: true}, nil); err == nil {
		t.Fatal("a backgrounded batch counted as completed work")
	}
}

func TestRequiredToolUnfinishedCallDoesNotCount(t *testing.T) {
	t.Parallel()
	cfg := requireTool(t, t.TempDir(), `tools = ["read", "write", "task"]`, requireHunters)
	raw := `{"type":"tool_execution_start","toolCallId":"c1","toolName":"task","args":{"tasks":[{"a":1},{"b":2}]}}` + "\n"
	if _, err := runWithTrace(t, cfg, raw, Options{NoGit: true, NoScore: true, NoNotify: true}, nil); err == nil {
		t.Fatal("a call that never returned counted as completed work")
	}
}

type recordingGit struct {
	mu      sync.Mutex
	commits [][]string
}

func (g *recordingGit) Commit(_ string, paths []string, _ string) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.commits = append(g.commits, paths)
	return true, nil
}

// Skipping the commit is not enough. The run's allowed state - here a stand-in
// for vuln-scanner's clean memory/vuln-scanned.json row - survives the ordinary
// revert because it is allowed, and left on disk it keeps the repo out of
// rotation locally and is published by the next commit that includes the path.
// It must be gone, and recoverable from the run's quarantine.
func TestRequiredToolViolationDoesNotPublish(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := requireTool(t, root, `tools = ["read", "write", "task"]`, requireHunters)
	row := filepath.Join(root, "memory", "heartbeat", "scanned.json")
	git := &recordingGit{}
	rec, err := runWith(t, cfg, &fakeOMP{text: "HEARTBEAT_OK", writeOK: row, rawJSONL: []byte(execEvents("c1", "bash", `{"command":"true"}`, ""))},
		Options{NoScore: true, NoNotify: true}, git)
	if err == nil {
		t.Fatal("expected the run to fail")
	}
	for _, c := range git.commits {
		assertOnlyRecordPaths(t, rec, c)
	}
	if rec.Publish != ledger.PublishSkipped {
		t.Fatalf("publish = %q, want %q", rec.Publish, ledger.PublishSkipped)
	}
	if _, err := os.Stat(row); !os.IsNotExist(err) {
		t.Fatalf("the rejected run's state row survived on disk: %v", err)
	}
	kept := filepath.Join(root, ".aeon", rec.ID, "reverted", "memory", "heartbeat", "scanned.json")
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("the reverted row was not quarantined for recovery: %v", err)
	}
}

// A skill may declare state that survives a rejected run, such as a ledger of
// skipped targets. A run that wrote it and failed only the requirement is a
// policy skip: it exits 0, commits the skip row, and leaves the circuit breaker
// alone however often it repeats. Only the declared path survives: the clean
// row beside it is reverted.
func TestRequiredToolDeclaredSkipIsAPolicySkip(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := requireTool(t, root, `tools = ["read", "write", "task"]`, requireHunters+"\nviolation_keep = [\"memory/heartbeat/skipped.json\"]")
	skipped := filepath.Join(root, "memory", "heartbeat", "skipped.json")
	clean := filepath.Join(root, "memory", "heartbeat", "scanned.json")
	fake := &fakeOMP{text: "HEARTBEAT_OK", rawJSONL: []byte(execEvents("c1", "bash", `{"command":"true"}`, ""))}
	fake.inspect = func(omp.Request) error {
		if err := os.MkdirAll(filepath.Dir(skipped), 0o755); err != nil {
			return err
		}
		// Each run appends its own row, as a skip ledger does.
		if err := appendFile(skipped, fmt.Sprintf("{\"repo\":\"a/b\",\"run\":%d}\n", fake.calls)); err != nil {
			return err
		}
		return os.WriteFile(clean, []byte(`[{"repo":"a/b","channel":"clean"}]`), 0o644)
	}
	store := ledger.New(root)
	for i := 0; i < 4; i++ {
		git := &recordingGit{}
		// A later run each time: the cron reducer folds runs in dispatch order.
		at := time.Date(2026, 9, 30, 18+i, 0, 0, 0, time.UTC)
		rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoScore: true, NoNotify: true}, Deps{
			OMP: fake, Git: git, Notify: skipNotify{}, Now: func() time.Time { return at },
		})
		if err != nil {
			t.Fatalf("run %d: a declared skip failed the run: %v", i, err)
		}
		if !ledger.IsPolicySkip(rec.Error) || !strings.Contains(rec.Error, "memory/heartbeat/skipped.json") {
			t.Fatalf("run %d: error = %q, want a skill skip naming the kept path", i, rec.Error)
		}
		if rec.SkillSuccess == nil || *rec.SkillSuccess {
			t.Fatalf("run %d: skill_success = %v, want false", i, rec.SkillSuccess)
		}
		if len(git.commits) == 0 || !slices.Contains(git.commits[0], filepath.Join("memory", "heartbeat")) {
			t.Fatalf("run %d: the skip row was not committed: %v", i, git.commits)
		}
		if _, err := os.Stat(skipped); err != nil {
			t.Fatalf("run %d: the declared skip ledger did not survive: %v", i, err)
		}
		if _, err := os.Stat(clean); !os.IsNotExist(err) {
			t.Fatalf("run %d: the clean row survived beside the kept path: %v", i, err)
		}
	}
	cron, err := store.LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	if e := cron["heartbeat"]; e.ConsecutiveFails != 0 || e.TotalFailures != 0 || e.TotalRuns != 4 {
		t.Fatalf("declared skips counted toward the circuit breaker: %+v", e)
	}
}

// The skip is the only thing that may be wrong. A run that wrote its skip row
// but also timed out, or wrote no skip row at all, is an ordinary failure and
// counts toward the circuit breaker.
func TestRequiredToolSkipNeedsTheDeclaredRowAndNothingElseWrong(t *testing.T) {
	t.Parallel()
	keep := requireHunters + "\nviolation_keep = [\"memory/heartbeat/skipped.json\"]"
	for _, c := range []struct {
		name  string
		write string
		err   error
	}{
		{"timed out after writing the skip row", "skipped.json", errors.New("omp: deadline exceeded")},
		{"wrote no skip row", "scanned.json", nil},
	} {
		root := t.TempDir()
		cfg := requireTool(t, root, `tools = ["read", "write", "task"]`, keep)
		rec, err := runWith(t, cfg, &scriptedOMP{write: filepath.Join(root, "memory", "heartbeat", c.write), err: c.err},
			Options{TriggerKind: "schedule", NoScore: true, NoNotify: true}, &recordingGit{})
		if err == nil || ledger.IsPolicySkip(rec.Error) {
			t.Fatalf("%s: err = %v, record error = %q, want an ordinary failure", c.name, err, rec.Error)
		}
		cron, cerr := ledger.New(root).LoadCron()
		if cerr != nil {
			t.Fatal(cerr)
		}
		if e := cron["heartbeat"]; e.ConsecutiveFails != 1 {
			t.Fatalf("%s: consecutive fails = %d, want 1", c.name, e.ConsecutiveFails)
		}
	}
}

// A delegated child's ledger record is the edge `aeon trace` walks. The
// parent's violation reverts its own state, not the record of a run it started.
func TestRequiredToolViolationKeepsDelegatedChildRecord(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := requireTool(t, root, `tools = ["read", "write", "task"]`, requireHunters)
	cfg.Skills["heartbeat"] = config.SkillConfig{
		Delegate: config.SkillDelegate{Skills: []string{"heartbeat"}, Actions: []string{"run"}},
	}
	store := ledger.New(root)
	childID := ledger.NewID("heartbeat", time.Now())
	fake := &fakeOMP{text: "HEARTBEAT_OK", rawJSONL: []byte(execEvents("c1", "bash", `{"command":"true"}`, ""))}
	fake.inspect = func(omp.Request) error {
		recs, err := store.List()
		if err != nil {
			return err
		}
		for _, r := range recs {
			if r.Status == ledger.StatusRunning {
				return store.Save(&ledger.Record{ID: childID, Skill: "heartbeat", ParentRunID: r.ID, DelegatePerm: "run", Status: ledger.StatusRunning, CreatedAt: time.Now().UTC()})
			}
		}
		return errors.New("no running parent record")
	}
	if _, err := runWith(t, cfg, fake, Options{NoScore: true, NoNotify: true}, &recordingGit{}); err == nil {
		t.Fatal("expected the run to fail")
	}
	recs, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.ID == childID {
			return
		}
	}
	t.Fatal("the delegated child's record was reverted with the rejected run")
}

// scriptedOMP returns a different trace per call and can write a file and fail
// in the same call, which fakeOMP cannot: it returns before writing on error,
// and gives variant calls no trace.
type scriptedOMP struct {
	traces []string
	write  string
	err    error
	calls  int
}

func (*scriptedOMP) Fake() {}

func (s *scriptedOMP) Run(_ context.Context, req omp.Request) (omp.Result, error) {
	if req.NoTools && req.PromptFile == "" {
		return omp.Result{Text: `{"score":4}`}, nil
	}
	i := s.calls
	s.calls++
	if s.write != "" {
		if err := os.MkdirAll(filepath.Dir(s.write), 0o755); err != nil {
			return omp.Result{}, err
		}
		if err := os.WriteFile(s.write, []byte("clean\n"), 0o644); err != nil {
			return omp.Result{}, err
		}
	}
	var raw string
	if i < len(s.traces) {
		raw = s.traces[i]
	}
	return omp.Result{Text: "HEARTBEAT_OK", RawJSONL: []byte(raw)}, s.err
}

// A run that already failed - a timeout, say - was never checked, so one that
// wrote a clean row without launching its hunters still published it.
func TestRequiredToolCheckedWhenRunAlreadyFailed(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := requireTool(t, root, `tools = ["read", "write", "task"]`, requireHunters)
	row := filepath.Join(root, "memory", "heartbeat", "scanned.json")
	git := &recordingGit{}
	rec, err := runWith(t, cfg, &scriptedOMP{write: row, err: errors.New("omp: deadline exceeded")},
		Options{NoScore: true, NoNotify: true}, git)
	if err == nil || !strings.Contains(err.Error(), "deadline exceeded") || !strings.Contains(err.Error(), "task needs one batch") {
		t.Fatalf("Run err = %v, want both the original failure and the missing batch", err)
	}
	for _, c := range git.commits {
		assertOnlyRecordPaths(t, rec, c)
	}
	if rec.Publish != ledger.PublishSkipped {
		t.Fatalf("a failed run without its hunters published: commits %v publish %q", git.commits, rec.Publish)
	}
	if _, err := os.Stat(row); !os.IsNotExist(err) {
		t.Fatalf("the failed run's clean row survived on disk: %v", err)
	}
}

// choose-best runs two variants. Only the last one's trace used to be checked,
// so a variant that skipped its hunters passed whenever the other did not.
func TestRequiredToolCheckedForEveryVariant(t *testing.T) {
	t.Parallel()
	cfg := requireTool(t, t.TempDir(), `tools = ["read", "write", "task"]`, requireHunters+"\nfeedback_mode = \"choose-best\"")
	fake := &scriptedOMP{traces: []string{
		execEvents("a1", "bash", `{"command":"true"}`, ""), // variant A: no hunters
		hunterBatch("b1"), // variant B: hunters ran
	}}
	_, err := runWith(t, cfg, fake, Options{NoGit: true, NoScore: true, NoNotify: true}, nil)
	if fake.calls != 2 {
		t.Fatalf("ran %d variants, want 2", fake.calls)
	}
	if err == nil || !strings.Contains(err.Error(), "task needs one batch") {
		t.Fatalf("a variant that skipped its hunters passed because the other did not: err = %v", err)
	}
}

// Failing the run cannot close a pull request the skill already opened. The
// fail-closed path used to return before registration ran, leaving it open with
// no approval or card - against the invariant TestRunRegistersPRFromFailedSkillRun
// holds for every other failure.
func TestRequiredToolViolationAdoptsRegisteredPR(t *testing.T) {
	const url = "https://github.com/example-org/example-repo/pull/97"
	t.Setenv("GITHUB_ACTIONS", "")
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "builder", "skill.toml"),
		"name = \"builder\"\nruntime = \"any\"\nwrite_scope = \"own-memory\"\ncapabilities = [\"repository_write\"]\n"+
			"tools = [\"task\"]\n"+requireHunters+"\n")
	mustWrite(t, filepath.Join(root, "skills", "builder", "SKILL.md"), "# builder\nOpen a pull request.\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["builder"] = config.SkillConfig{Enabled: true, Runtime: "any", WriteScope: "own-memory"}
	cfg.Channels.Telegram.Enabled = true
	cfg.Grants = map[string]config.Grant{
		"repo-write": {Capabilities: []string{"repository_write"}, Targets: []string{"example-org/example-repo"}},
		"notify":     {Capabilities: []string{"sends_notifications"}},
	}
	notify := &recordingNotify{}
	rec, _ := Run(context.Background(), cfg, Options{Skill: "builder", NoScore: true}, Deps{
		OMP:    registeringOMP{workspace: root, skill: "builder", body: validBody(url)},
		Git:    noopGit{},
		Notify: notify,
		Now:    func() time.Time { return time.Date(2026, 9, 30, 18, 0, 0, 0, time.UTC) },
	})
	if rec == nil {
		t.Fatal("no record")
	}
	if rec.Publish != ledger.PublishSkipped {
		t.Fatalf("publish = %q, want the violation to skip publishing", rec.Publish)
	}
	if rec.Approval == nil || rec.Approval.State != ledger.ApprovalPending || rec.Approval.Ref != url {
		t.Fatalf("required-tool failure orphaned the already-open PR: approval = %+v", rec.Approval)
	}
	if len(approvalCards(notify)) != 1 {
		t.Fatalf("want one approval card for the PR, got %d", len(approvalCards(notify)))
	}
}

// A required tool the strip removed can never be called, so the run must not
// spend its budget (60 minutes for vuln-scanner) only to fail the post-run
// check. `deploy` needs the write-capable deploy capability; with no grant
// covering it, enforceToolCaps drops it while the requirement stands.
func TestRequiredToolNotInSurfaceSkipsBeforeRunning(t *testing.T) {
	t.Parallel()
	cfg := requireTool(t, t.TempDir(), `tools = ["read", "write", "deploy"]`, "required_tool_work = { deploy = 1 }")
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoScore: true, NoNotify: true}, Deps{
		OMP: fake, Git: noopGit{}, Notify: skipNotify{},
		Now: func() time.Time { return time.Date(2026, 9, 30, 18, 0, 0, 0, time.UTC) },
	})
	if err == nil || !strings.Contains(err.Error(), "not in this run's tool surface") {
		t.Fatalf("Run err = %v, want a pre-run skip naming the tool surface", err)
	}
	if fake.calls != 0 {
		t.Fatalf("omp ran %d times; the run should have been skipped before starting", fake.calls)
	}
	if rec.Publish != ledger.PublishSkipped {
		t.Fatalf("publish = %q, want %q", rec.Publish, ledger.PublishSkipped)
	}
}

// A requirement is written against the name skill.toml declares, but omp
// mounts a dotted MCP entry as mcp__<server>_<tool> and traces it under that
// name, so a real successful call never matched.
func TestRequiredToolMatchesMountedMCPName(t *testing.T) {
	t.Parallel()
	work := toolWork([]byte(execEvents("c1", "mcp__pages_browser_navigate", `{"url":"https://example.com"}`, "")))
	if missing := missingRequiredToolWork(map[string]int{"pages.browser_navigate": 1}, work); len(missing) != 0 {
		t.Fatalf("a completed mounted MCP call did not satisfy its declared name: missing %v (work %v)", missing, work)
	}
}

// The end-to-end tests above cannot isolate these rules; these pin each one.
func TestToolWork(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		raw  string
		want map[string]int
	}{
		"batch measured by its entries": {
			raw:  execEvents("c1", "task", `{"context":"x","tasks":[{"a":1},{"b":2},{"c":3}]}`, ""),
			want: map[string]int{"task": 3},
		},
		"separate batches do not add up": {
			raw:  verifierCall("v1") + verifierCall("v2") + verifierCall("v3"),
			want: map[string]int{"task": 1},
		},
		"largest batch wins": {
			raw:  verifierCall("v1") + hunterBatch("h1") + verifierCall("v2"),
			want: map[string]int{"task": 2},
		},
		"non-batching tool counts one per call": {
			raw:  execEvents("c1", "bash", `{"command":"ls"}`, "") + execEvents("c2", "bash", `{"command":"pwd"}`, ""),
			want: map[string]int{"bash": 2},
		},
		"errored batch counts nothing": {
			raw:  execEvents("c1", "task", `{"tasks":[{"a":1},{"b":2}]}`, `,"isError":true`),
			want: map[string]int{},
		},
		"failed call does not cancel a good one": {
			raw: execEvents("c1", "task", `{"tasks":[{"a":1},{"b":2}]}`, `,"isError":true`) +
				execEvents("c2", "task", `{"tasks":[{"c":3}]}`, ""),
			want: map[string]int{"task": 1},
		},
		"call with no batch launched nothing": {
			raw:  execEvents("c1", "task", `{}`, "") + execEvents("c2", "task", `{"tasks":{}}`, ""),
			want: map[string]int{},
		},
		"empty batch launched nothing": {
			raw:  execEvents("c1", "task", `{"tasks":[]}`, ""),
			want: map[string]int{},
		},
		"unreadable args launched nothing": {
			raw:  execEvents("c1", "task", `"not-an-object"`, ""),
			want: map[string]int{},
		},
		"unfinished call counts nothing": {
			raw:  `{"type":"tool_execution_start","toolCallId":"c1","toolName":"task","args":{"tasks":[{"a":1},{"b":2}]}}`,
			want: map[string]int{},
		},
		"an end with no start does not fall back to intent blocks": {
			raw: `{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"toolCall","id":"t1","name":"task","arguments":{"tasks":[{"prompt":"a"},{"prompt":"b"}]}}]}]}` + "\n" +
				`{"type":"tool_execution_end","toolCallId":"t1","toolName":"task","result":"failed","isError":true}`,
			want: map[string]int{},
		},
		// omp's assistant content names calls that never ran (an errored or
		// aborted message leaves its streamed toolCall blocks behind), so a
		// block with no execution events is not work.
		"toolCall blocks without execution events count nothing": {
			raw: `{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"Connection reset","content":[` +
				`{"type":"toolCall","id":"t1","name":"task","arguments":{"tasks":[{"a":1},{"b":2}]}}]}}`,
			want: map[string]int{},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got := toolWork([]byte(tc.raw))
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for k, v := range tc.want {
				if got[k] != v {
					t.Fatalf("got %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestUnavailableRequiredTools(t *testing.T) {
	t.Parallel()
	got := unavailableRequiredTools(map[string]int{"task": 1, "deploy": 1, "read": 1}, []string{"read", "write"})
	if len(got) != 2 || got[0] != "deploy" || got[1] != "task" {
		t.Fatalf("got %v, want [deploy task] sorted", got)
	}
	if got := unavailableRequiredTools(nil, []string{"read"}); got != nil {
		t.Fatalf("no requirements should report nothing, got %v", got)
	}
}

// A successful 2-hunter batch whose reply mentions background work is a
// completed batch, not a deferred one.
func TestRequiredToolWorkIgnoresBackgroundMentionInReply(t *testing.T) {
	t.Parallel()
	raw := `{"type":"tool_execution_start","toolCallId":"c1","toolName":"task","args":{"tasks":[{"prompt":"a"},{"prompt":"b"}]}}` + "\n" +
		`{"type":"tool_execution_end","toolCallId":"c1","toolName":"task","result":"the refresh worker is running in the background and races the lock"}` + "\n"
	if got := toolWork([]byte(raw))["task"]; got != 2 {
		t.Fatalf("task work = %d, want 2", got)
	}
}

// A post-run state check counts calls, not sub-agents, and only finished ones.
// With several variants each tool gets the fewest calls any variant made, so a
// variant that verified cannot vouch for the state of one that did not.
func TestCompletedToolCalls(t *testing.T) {
	t.Parallel()
	errored := `{"type":"tool_execution_start","toolCallId":"e1","toolName":"task","args":{"tasks":[{"a":1}]}}` + "\n" +
		`{"type":"tool_execution_end","toolCallId":"e1","toolName":"task","result":"boom","isError":true}` + "\n"
	unfinished := `{"type":"tool_execution_start","toolCallId":"u1","toolName":"task","args":{"tasks":[{"a":1}]}}` + "\n"
	got := completedToolCalls([][]byte{[]byte(hunterBatch("h1") + verifierCall("v1") + errored + unfinished + execEvents("b1", "bash", `{}`, ""))})
	if got["task"] != 2 || got["bash"] != 1 {
		t.Fatalf("one variant: got %v, want task=2 (errored and unfinished excluded) bash=1", got)
	}
	got = completedToolCalls([][]byte{
		[]byte(hunterBatch("h1") + verifierCall("v1")),
		[]byte(hunterBatch("h2")),
	})
	if got["task"] != 1 {
		t.Fatalf("two variants: task = %d, want the fewer, 1", got["task"])
	}
	if got := completedToolCalls(nil); got == nil {
		t.Fatal("no traces must still return a non-nil map: nil turns the trace-based checks off")
	}
}

func TestCompletedTaskStagesPreserveOrderAndLabels(t *testing.T) {
	t.Parallel()
	taskEnd := func(id, context, tasks, results string, isError bool) string {
		errField := ""
		if isError {
			errField = `,"isError":true`
		}
		return `{"type":"tool_execution_start","toolCallId":"` + id + `","toolName":"task","args":{"context":"` + context + `","tasks":` + tasks + `}}` + "\n" +
			`{"type":"tool_execution_end","toolCallId":"` + id + `","toolName":"task","result":{"content":[{"type":"text","text":"agents finished"}],"details":{"results":` + results + `}}` + errField + `}` + "\n"
	}
	raw := taskEnd("h1", "vuln-scanner:hunt", `[{"prompt":"a"},{"prompt":"b"}]`, `[{"exitCode":0},{"exitCode":0}]`, false) +
		execEvents("bad", "task", `{"context":"vuln-scanner:verify","tasks":[{"prompt":"x"}]}`, `,"isError":true`) +
		taskEnd("child-failed", "vuln-scanner:verify", `[{"prompt":"x"}]`, `[{"exitCode":1}]`, false) +
		taskEnd("incomplete", "vuln-scanner:verify", `[{"prompt":"x"},{"prompt":"y"}]`, `[{"exitCode":0}]`, false) +
		`{"type":"tool_execution_start","toolCallId":"empty","toolName":"task","args":{"context":"vuln-scanner:verify","tasks":[{"prompt":"x"}]}}` + "\n" +
		`{"type":"tool_execution_end","toolCallId":"empty","toolName":"task","result":""}` + "\n" +
		taskEnd("v1", "vuln-scanner:verify", `[{"prompt":"x"}]`, `[{"exitCode":0}]`, false) +
		// Two of seven hunters were refused by the
		// provider's cyber classifier; the five that completed still count.
		taskEnd("h7", "vuln-scanner:hunt", `[{"prompt":"a"},{"prompt":"b"},{"prompt":"c"},{"prompt":"d"},{"prompt":"e"},{"prompt":"f"},{"prompt":"g"}]`,
			`[{"exitCode":0},{"exitCode":1},{"exitCode":0},{"exitCode":0},{"exitCode":0},{"exitCode":1},{"exitCode":0}]`, false)
	got := completedTaskStages([][]byte{[]byte(raw)})
	want := []postrun.TaskCall{
		{Context: "vuln-scanner:hunt", Batch: 2},
		{Context: "vuln-scanner:verify", Batch: 0, Failed: 1},
		{Context: "vuln-scanner:verify", Batch: 1},
		{Context: "vuln-scanner:hunt", Batch: 5, Failed: 2},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("task stages = %+v, want %+v", got, want)
	}
	if got := completedTaskStages([][]byte{[]byte(raw), []byte(raw)}); got != nil {
		t.Fatalf("multi-variant task stages = %+v, want nil", got)
	}
}

func TestPostRunPersistenceScopeFailsBeforeOMP(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := requireTool(t, root, `tools = ["read", "write", "task"]`,
		requireHunters+"\npost_run_checks = [\"vulnerability-evidence-v1\"]")
	fake := &fakeOMP{text: "must not run"}
	rec, err := runWith(t, cfg, fake, Options{NoGit: true, NoScore: true, NoNotify: true}, nil)
	if err == nil || !strings.Contains(err.Error(), "post-run persistence scope is missing") {
		t.Fatalf("Run error = %v", err)
	}
	if fake.calls != 0 {
		t.Fatalf("omp calls = %d, want 0", fake.calls)
	}
	if rec.SkillSuccess == nil || *rec.SkillSuccess || rec.ResultPath != "" {
		t.Fatalf("record = %+v", rec)
	}
}
