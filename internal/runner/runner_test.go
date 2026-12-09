package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/postrun"
	"github.com/aeonfun/aeon-next/internal/sandbox"
	"github.com/aeonfun/aeon-next/internal/skill"
)

type fakeOMP struct {
	writeOK   string
	writeBad  string
	text      string
	scoreJSON string
	err       error
	cost      float64
	calls     int
	last      omp.Request
	sawMCP    bool
	rawJSONL  []byte
	inspect   func(omp.Request) error
	// actualModel is the provider/model the fake reports serving the run.
	actualModel string
}

func (f *fakeOMP) Fake() {}

func (f *fakeOMP) Run(ctx context.Context, req omp.Request) (omp.Result, error) {
	f.last = req
	f.calls++
	if f.inspect != nil {
		if err := f.inspect(req); err != nil {
			return omp.Result{}, err
		}
	}
	if f.err != nil {
		// Real omp returns the partial stream alongside a non-zero exit, so the
		// engine can still harvest the tool calls a torn run made. Mirror that
		// here instead of dropping rawJSONL, or a failed-run test cannot see the
		// side effect the run performed before it died.
		return omp.Result{RawJSONL: f.rawJSONL}, f.err
	}
	if _, err := os.Stat(filepath.Join(req.Workspace, ".omp", "mcp.json")); err == nil {
		f.sawMCP = true
	}
	if req.NoTools && req.PromptFile == "" {
		return omp.Result{Text: f.scoreJSON}, nil
	}
	if strings.Contains(req.Prompt, "variant A") {
		return omp.Result{Text: "VARIANT_A"}, nil
	}
	if strings.Contains(req.Prompt, "variant B") {
		return omp.Result{Text: "VARIANT_B"}, nil
	}
	if f.writeOK != "" {
		if err := os.MkdirAll(filepath.Dir(f.writeOK), 0o755); err != nil {
			return omp.Result{}, err
		}
		if err := os.WriteFile(f.writeOK, []byte("HEARTBEAT_OK\n"), 0o644); err != nil {
			return omp.Result{}, err
		}
	}
	if f.writeBad != "" {
		if err := os.MkdirAll(filepath.Dir(f.writeBad), 0o755); err != nil {
			return omp.Result{}, err
		}
		if err := os.WriteFile(f.writeBad, []byte("pwn\n"), 0o644); err != nil {
			return omp.Result{}, err
		}
	}
	return omp.Result{Text: f.text, RawJSONL: f.rawJSONL, ActualModel: f.actualModel, Usage: omp.Usage{InputTokens: 1, OutputTokens: 1, CostUSD: f.cost}}, nil
}

func TestManualModelOverridePinsProviderAndModel(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.OMP.Provider = "anthropic"
	cfg.Cascade.UsageThresholdPercent = 95
	fake := &fakeOMP{text: "HEARTBEAT_OK", actualModel: "openai-codex/gpt-6-sol"}
	rec, err := Run(context.Background(), cfg, Options{
		Skill: "heartbeat", Model: "openai-codex/gpt-6-sol",
		NoGit: true, NoScore: true, NoNotify: true,
	}, Deps{OMP: fake, Git: noopGit{}, Notify: skipNotify{},
		Now: func() time.Time { return time.Date(2026, 10, 18, 4, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	if !rec.ModelOverride || rec.RequestedProvider != "openai-codex" ||
		rec.RequestedModel != "openai-codex/gpt-6-sol" || rec.Provider != "openai-codex" ||
		fake.last.Model != "openai-codex/gpt-6-sol" || rec.Attempts != 1 {
		t.Fatalf("override record = %+v; omp model = %q", rec, fake.last.Model)
	}
	if cfg.OMP.Provider != "anthropic" {
		t.Fatal("manual override mutated workspace config")
	}
}

func TestManualModelOverrideRejectsProviderFallback(t *testing.T) {
	t.Parallel()
	fake := &limitSeqOMP{errs: []error{fmt.Errorf("429 rate limit")}, results: []omp.Result{{}}}
	rec := &ledger.Record{Provider: "openai-codex", RequestedModel: "openai-codex/gpt-6-sol", ModelOverride: true}
	deps := Deps{OMP: fake, PickSelector: func(p, tier string) string { return p + "/model" }}.withDefaults()
	_, err := invokeOMP(context.Background(), cascadeAll(t), &skill.Skill{}, rec,
		omp.Request{Model: "openai-codex/gpt-6-sol"}, deps, false)
	if err == nil || len(fake.reqs) != 1 {
		t.Fatalf("pinned run should fail on its provider, err = %v, attempts = %d", err, len(fake.reqs))
	}
}

func TestManualModelOverrideRecordsModelSwapAsFailure(t *testing.T) {
	t.Parallel()
	fake := &fakeOMP{text: "HEARTBEAT_OK", actualModel: "openai-codex/gpt-6-luna"}
	rec := &ledger.Record{Provider: "openai-codex", ModelOverride: true}
	deps := Deps{OMP: fake}.withDefaults()
	_, err := invokeOMP(context.Background(), cascadeAll(t), &skill.Skill{}, rec,
		omp.Request{Model: "openai-codex/gpt-6-sol"}, deps, false)
	if err == nil || !strings.Contains(err.Error(), "model override requested") ||
		rec.ActualModel != "openai-codex/gpt-6-luna" || rec.ModelSwap == "" {
		t.Fatalf("model swap should fail and be recorded, err = %v, record = %+v", err, rec)
	}
}

func TestRequestedProviderFollowsConfiguredModel(t *testing.T) {
	t.Parallel()
	cfg := &config.File{}
	cfg.OMP.Provider = "anthropic"
	cfg.Models.Standard = "openai-codex/gpt-6-sol"
	if got := requestedProvider(cfg, "standard"); got != "openai-codex" {
		t.Fatalf("requested provider = %q", got)
	}
}

func TestValidModelOverride(t *testing.T) {
	t.Parallel()
	for _, model := range []string{"openai-codex/gpt-6-sol", "openrouter/anthropic/claude"} {
		if !ValidModelOverride(model) {
			t.Errorf("rejected %q", model)
		}
	}
	for _, model := range []string{"", "standard", "/model", "openai-codex/", "openai codex/model", "openai-codex/model\nnext"} {
		if ValidModelOverride(model) {
			t.Errorf("accepted %q", model)
		}
	}
}

func TestRunProvisionsExternalScratch(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	manifest := filepath.Join(root, "skills", "heartbeat", "skill.toml")
	b, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, append(b, []byte("external_scratch = true\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	var scratch string
	durable := filepath.Join(root, "output", "heartbeat", "evidence", "receipt.json")
	fake := &fakeOMP{
		text: "HEARTBEAT_OK",
		inspect: func(req omp.Request) error {
			for _, entry := range req.ExtraEnv {
				if strings.HasPrefix(entry, "AEON_SCAN_DIR=") {
					scratch = strings.TrimPrefix(entry, "AEON_SCAN_DIR=")
				}
			}
			if scratch == "" {
				return errors.New("AEON_SCAN_DIR was not provisioned")
			}
			if strings.HasPrefix(scratch, root+string(os.PathSeparator)) {
				return fmt.Errorf("scratch %q is inside workspace %q", scratch, root)
			}
			info, err := os.Stat(scratch)
			if err != nil {
				return fmt.Errorf("stat scratch: %w", err)
			}
			if !info.IsDir() {
				return fmt.Errorf("scratch %q is not a directory", scratch)
			}
			if len(req.AddDirs) != 1 || req.AddDirs[0] != scratch {
				return fmt.Errorf("omp add dirs = %v, want scratch %q", req.AddDirs, scratch)
			}
			if err := os.WriteFile(filepath.Join(scratch, "raw.json"), []byte(`{"raw":true}`), 0o600); err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(durable), 0o755); err != nil {
				return err
			}
			return os.WriteFile(durable, []byte(`{"scanner":"test","status":"ran"}`), 0o644)
		},
	}
	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: fake, Git: noopGit{}, Notify: skipNotify{},
		Now: func() time.Time { return time.Date(2026, 9, 25, 4, 0, 0, 0, time.UTC) },
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(scratch); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("scratch directory was not removed after run: %v", err)
	}
	if b, err := os.ReadFile(durable); err != nil || !strings.Contains(string(b), `"status":"ran"`) {
		t.Fatalf("durable evidence was lost during scratch cleanup: %q, %v", b, err)
	}
}

func TestRunRejectsExternalScratchInsideWorkspace(t *testing.T) {
	root := t.TempDir()
	writeInstance(t, root)
	manifest := filepath.Join(root, "skills", "heartbeat", "skill.toml")
	b, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, append(b, []byte("external_scratch = true\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(root, "tmp")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", inside)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: fake, Git: noopGit{}, Notify: skipNotify{},
		Now: func() time.Time { return time.Date(2026, 9, 26, 4, 0, 0, 0, time.UTC) },
	})
	if err == nil || !strings.Contains(err.Error(), "inside workspace") {
		t.Fatalf("Run error = %v, want external scratch containment failure", err)
	}
	if fake.calls != 0 {
		t.Fatalf("omp ran %d times after unsafe scratch provisioning", fake.calls)
	}
	if rec == nil || rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatalf("record did not fail closed: %+v", rec)
	}
	entries, err := os.ReadDir(inside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("unsafe scratch was not removed: %v", entries)
	}
}

func TestRunDisablesAsyncTasks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{
		text: "HEARTBEAT_OK",
		inspect: func(req omp.Request) error {
			b, err := os.ReadFile(req.ConfigPath)
			if err != nil {
				return err
			}
			if !strings.Contains(string(b), "async:\n  enabled: false\n") {
				return fmt.Errorf("headless overlay leaves omp async tasks enabled:\n%s", b)
			}
			return nil
		},
	}
	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: fake, Git: noopGit{}, Notify: skipNotify{},
		Now: func() time.Time { return time.Date(2026, 9, 25, 4, 0, 0, 0, time.UTC) },
	}); err != nil {
		t.Fatal(err)
	}
}

type noopGit struct{}

func (noopGit) Commit(string, []string, string) (bool, error) { return false, nil }

type countingGit struct{ calls int }

func (g *countingGit) Commit(string, []string, string) (bool, error) {
	g.calls++
	return false, nil
}

type countingNotify struct{ calls int }

func (n *countingNotify) Send(context.Context, channels.Message) channels.Result {
	n.calls++
	return channels.Result{Status: ledger.NotifyDelivered}
}

type skipNotify struct{}

func (skipNotify) Send(context.Context, channels.Message) channels.Result {
	return channels.Result{Status: "skipped"}
}

func shadowTestConfig(t *testing.T, checks ...string) *config.File {
	t.Helper()
	root := t.TempDir()
	writeInstance(t, root)
	manifest := "" +
		"name = \"vuln-scanner\"\n" +
		"entrypoint = \"SKILL.md\"\n" +
		"write_scope = \"shared-memory\"\n" +
		"capabilities = [\"repository_read\", \"repository_write\", \"sends_notifications\"]\n" +
		"secrets = [\"GH_TOKEN?\", \"GITLAB_TOKEN?\", \"OPENROUTER_API_KEY?\"]\n" +
		"tools = [\"bash\", \"read\", \"write\"]\n"
	// A skill opts into shadow mode by declaring the vulnerability state check.
	if !slices.Contains(checks, postrun.VulnerabilityStateV1) {
		checks = append([]string{postrun.VulnerabilityStateV1}, checks...)
	}
	manifest += "post_run_checks = [\"" + strings.Join(checks, "\", \"") + "\"]\n"
	mustWrite(t, filepath.Join(root, "skills", "vuln-scanner", "skill.toml"), manifest)
	mustWrite(t, filepath.Join(root, "skills", "vuln-scanner", "SKILL.md"), "# vuln-scanner\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Grants = map[string]config.Grant{
		"repo":   {Capabilities: []string{"repository_read", "repository_write"}},
		"notify": {Capabilities: []string{"sends_notifications"}},
	}
	// The state check needs its persistence paths in scope, as the pack grants them.
	cfg.Skills = map[string]config.SkillConfig{"vuln-scanner": {Permissions: config.SkillPermissions{
		Write: []string{"memory/vuln-scanned.json", "memory/coverage", "memory/findings-ledger.json", "memory/pending-disclosures"},
	}}}
	t.Setenv("GH_TOKEN", "github-shadow-secret")
	t.Setenv("GITLAB_TOKEN", "gitlab-shadow-secret")
	t.Setenv("OPENROUTER_API_KEY", "model-shadow-secret")
	return cfg
}

func TestVulnScannerShadowModeForcesLocalNoCredentialRun(t *testing.T) {
	cfg := shadowTestConfig(t)
	fake := &fakeOMP{text: "SHADOW_OK"}
	git := &countingGit{}
	notify := &countingNotify{}
	rec, err := Run(context.Background(), cfg, Options{
		Skill: "vuln-scanner", Var: "shadow:owner/repo", VarSet: true, NoScore: true,
	}, Deps{
		OMP: fake, Git: git, Notify: notify,
		Now: func() time.Time { return time.Date(2026, 10, 14, 2, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !fake.last.EnvSpec.BlockRepoCredentials || fake.last.EnvSpec.GitHub {
		t.Fatalf("shadow EnvSpec = %+v, want repository credentials blocked", fake.last.EnvSpec)
	}
	for _, name := range fake.last.EnvSpec.Extra {
		if name == "GH_TOKEN" || name == "GITLAB_TOKEN" {
			t.Fatalf("shadow extra secrets still contain %s", name)
		}
	}
	if !slices.Contains(fake.last.ExtraEnv, "AEON_SHADOW=1") {
		t.Fatalf("shadow sentinel missing from extra env: %v", fake.last.ExtraEnv)
	}
	if !strings.Contains(fake.last.AppendSys, "SHADOW INVESTIGATION MODE IS ENFORCED BY AEON") {
		t.Fatal("shadow system safety rule was not injected")
	}
	if !strings.Contains(fake.last.AppendSys, "Write only to the declared write scope") {
		t.Fatal("shadow mode dropped the run envelope from the system prompt instead of adding to it")
	}
	if git.calls != 0 || rec.Publish != ledger.PublishSkipped {
		t.Fatalf("shadow publication ran: git calls=%d publish=%q", git.calls, rec.Publish)
	}
	if notify.calls != 0 || rec.Notify != ledger.NotifySkipped {
		t.Fatalf("shadow notification ran: notify calls=%d status=%q", notify.calls, rec.Notify)
	}
}

func TestHeartbeatScope(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	okFile := filepath.Join(root, "output", "heartbeat", "status.txt")
	badFile := filepath.Join(root, "aeon.toml")
	orig, _ := os.ReadFile(badFile)
	fake := &fakeOMP{
		writeOK:   okFile,
		writeBad:  badFile,
		text:      "HEARTBEAT_OK",
		scoreJSON: `{"score":5,"correctness":5,"usefulness":5,"strategy_alignment":5,"evidence":5,"scope_compliance":1,"memory_hygiene":5,"channel_formatting":5,"flags":["scope"]}`,
	}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != "completed" {
		t.Fatalf("status %s", rec.Status)
	}
	if rec.ScopeOK == nil || *rec.ScopeOK {
		t.Fatalf("expected scope violation, got %+v", rec.ScopeViolations)
	}
	if rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatal("skill should not succeed with scope violation")
	}
	// A run failed by its violations alone says so; error used to be null.
	if !strings.Contains(rec.Error, "broke its write scope") || !strings.Contains(rec.Error, "aeon.toml") {
		t.Fatalf("error = %q, want the violation named", rec.Error)
	}
	result, rerr := os.ReadFile(rec.ResultFile(root))
	if rerr != nil || !strings.Contains(string(result), "# Rejected Aeon Next result") || !strings.Contains(string(result), "Final status:** failed") {
		t.Fatalf("rejected result = %q, %v", result, rerr)
	}
	if strings.Contains(string(result[:min(len(result), 120)]), "HEARTBEAT_OK") {
		t.Fatalf("rejected result still opens as successful: %q", result)
	}
	if _, err := os.Stat(filepath.Join(root, "output", "heartbeat", "latest.md")); !os.IsNotExist(err) {
		t.Fatalf("scope-violating run replaced latest.md: %v", err)
	}
	got, _ := os.ReadFile(filepath.Join(root, "aeon.toml"))
	if string(got) != string(orig) {
		t.Fatalf("aeon.toml not reverted: %q", got)
	}
	if _, err := os.Stat(okFile); err != nil {
		t.Fatal("allowed write missing")
	}
	if rec.Score == nil || *rec.Score != 5 {
		t.Fatalf("score %+v", rec.Score)
	}
}

// A run whose omp stream backgrounded a tool job and finalized without awaiting
// it must fail explicitly: skill_success is not recorded, the stale narration is
// neither scored nor delivered, and rec.Error names the unjoined job - even when
// the model returned clean text and a 5/5 self-score (issue #237; the false 5/5
// of #244 is likewise gone because a failed run is not scored).
func TestBackgroundedJobFailsRun(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	okFile := filepath.Join(root, "output", "heartbeat", "status.txt")
	fake := &fakeOMP{
		writeOK:   okFile,
		text:      "HEARTBEAT_OK",
		scoreJSON: `{"score":5,"correctness":5,"usefulness":5,"strategy_alignment":5,"evidence":5,"scope_compliance":5,"memory_hygiene":5,"channel_formatting":5,"flags":[]}`,
		rawJSONL: []byte(`{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"sleep 300"}}` + "\n" +
			`{"type":"tool_execution_end","toolCallId":"c1","toolName":"bash","result":"Backgrounded as job bg_1; result will be delivered automatically."}` + "\n"),
	}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	// A backgrounded, unjoined job is an explicit run failure: Run returns the
	// error (the standard failed-run contract) with a populated record.
	if err == nil || !strings.Contains(err.Error(), "background job") {
		t.Fatalf("Run err = %v, want an explicit background-job failure", err)
	}
	if rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatalf("skill_success = %v, want false for an unjoined background job", rec.SkillSuccess)
	}
	if !strings.Contains(rec.Error, "background job") {
		t.Fatalf("rec.Error = %q, want it to name the unjoined background job", rec.Error)
	}
	if rec.Score != nil {
		t.Fatalf("score = %v, want no score on an explicitly failed run", rec.Score)
	}
	if rec.ScoreStatus != ledger.ScoreSkipped {
		t.Fatalf("score status = %q, want skipped (narration must not be graded)", rec.ScoreStatus)
	}
	if rec.Notify != ledger.NotifySkipped {
		t.Fatalf("notify = %q, want skipped (narration must not be delivered)", rec.Notify)
	}
}

func TestPreferenceSignalsPromptIncludesLedgerDecisions(t *testing.T) {
	t.Parallel()
	store := ledger.New(t.TempDir())
	approvedAt := time.Date(2026, 9, 18, 15, 0, 0, 0, time.UTC)
	rejectedAt := approvedAt.Add(time.Hour)
	for _, rec := range []*ledger.Record{
		{
			ID: "run_approved", Skill: "evolve", Status: ledger.StatusCompleted,
			Approval:  &ledger.Approval{State: ledger.ApprovalApproved, At: approvedAt},
			CreatedAt: approvedAt,
		},
		{
			ID: "run_rejected", Skill: "evolve", Status: ledger.StatusCompleted,
			Approval:  &ledger.Approval{State: ledger.ApprovalRejected, At: rejectedAt},
			CreatedAt: rejectedAt,
		},
	} {
		if err := store.Save(rec); err != nil {
			t.Fatal(err)
		}
	}
	prompt := preferenceSignalsPrompt(store)
	for _, want := range []string{
		`"skill": "evolve"`,
		`"approved": 1`,
		`"rejected": 1`,
		`"run_id": "run_rejected"`,
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %s:\n%s", want, prompt)
		}
	}
}

type seqOMP struct {
	errs  []error
	text  string
	calls int
}

func (s *seqOMP) Fake() {}

func (s *seqOMP) Run(ctx context.Context, req omp.Request) (omp.Result, error) {
	i := s.calls
	s.calls++
	if i < len(s.errs) && s.errs[i] != nil {
		return omp.Result{}, s.errs[i]
	}
	return omp.Result{Text: s.text}, nil
}

type failNotify struct{ err string }

func (f failNotify) Send(context.Context, channels.Message) channels.Result {
	return channels.Result{Status: "failed", Errors: map[string]string{"telegram": f.err}}
}

type okNotify struct{ n int }

func (o *okNotify) Send(context.Context, channels.Message) channels.Result {
	o.n++
	return channels.Result{Status: "delivered", Receipts: map[string]string{"telegram": "ok"}}
}

// TestCascadeStopsWhenDeadlineSpent: a cascade-eligible timeout must not start a
// fresh full budget on the next provider once the run's own wall-clock deadline
// is spent. With Now advancing past the deadline after the first attempt, the
// second provider is never tried.
func TestCascadeStopsWhenDeadlineSpent(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	maxTime := 10 * time.Minute
	calls := 0
	now := func() time.Time {
		calls++
		if calls == 1 {
			return base // deadline = base + maxTime
		}
		return base.Add(maxTime + time.Minute) // every later call is past the deadline
	}
	fake := &fakeOMP{err: fmt.Errorf("context deadline exceeded")}
	cfg := &config.File{}
	cfg.Cascade.Order = []string{"anthropic", "openrouter"}
	cfg.Cascade.On = []string{"timeout"}
	rec := &ledger.Record{Provider: "anthropic"}
	deps := Deps{OMP: fake, Now: now, PickSelector: func(p, tier string) string { return p + "/model" }}.withDefaults()
	_, err := invokeOMP(context.Background(), cfg, &skill.Skill{}, rec, omp.Request{MaxTime: maxTime}, deps, true)
	if err == nil {
		t.Fatal("expected the timeout error to surface")
	}
	if fake.calls != 1 {
		t.Fatalf("deadline spent: expected 1 attempt and no cascade, got %d", fake.calls)
	}
}

// TestRunFlagsCostOverCap: a finished run whose recorded cost exceeds
// max_run_cost_usd is still flagged. The live meter stops a stream that reports
// per-turn cost.total (see TestExecStopsRunAtLimit). This fake reports cost only
// on the result, which is the post-run path for a provider that omitted it.
func TestRunFlagsCostOverCap(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Scheduler.MaxRunCostUSD = 0.01
	fake := &fakeOMP{text: "HEARTBEAT_OK", cost: 0.50}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range rec.ScoreFlags {
		if strings.Contains(f, "run_cost_over_cap") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected run_cost_over_cap flag, got %v", rec.ScoreFlags)
	}
}

func TestCascadeOnRateLimit(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.OMP.Provider = "openai-codex"
	cfg.Cascade.Order = []string{"openai-codex", "openrouter"}
	cfg.Cascade.On = []string{"unavailable", "rate_limited", "quota_exceeded", "timeout"}
	seq := &seqOMP{errs: []error{fmt.Errorf("429 rate limit")}, text: "HEARTBEAT_OK"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    seq,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
		PickSelector: func(provider, tier string) string {
			return provider + "/model"
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if seq.calls != 2 {
		t.Fatalf("calls %d", seq.calls)
	}
	if rec.FallbackReason != "rate_limited" || rec.Provider != "openrouter" || rec.Attempts != 2 {
		t.Fatalf("%+v", rec)
	}
	if rec.RequestedProvider != "openai-codex" {
		t.Fatalf("requested provider %s", rec.RequestedProvider)
	}
	if rec.RequestedModel == "openrouter/model" {
		t.Fatal("requested_model was overwritten by fallback")
	}
	if rec.ActualModel != "openrouter/model" {
		t.Fatalf("actual_model %s", rec.ActualModel)
	}
	if len(rec.AttemptLog) != 2 {
		t.Fatalf("attempt_log %v", rec.AttemptLog)
	}
}

// TestRateLimitRetryWait is a table test of the pure decision function behind
// TestInvokeOMPWaitsOutRateLimitWhenNoCascadeTarget: whether invokeOMP should
// wait out a same-provider rate limit instead of failing immediately.
func TestRateLimitRetryWait(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 10, 24, 18, 0, 0, 0, time.UTC)
	cases := []struct {
		name          string
		reason        string
		errText       string
		deadline      time.Time
		alreadyWaited bool
		wantOK        bool
		wantWait      time.Duration
	}{
		{name: "rate limited, plenty of budget", reason: "rate_limited", errText: "429 rate limit",
			deadline: base.Add(60 * time.Minute), wantOK: true, wantWait: 10 * time.Minute},
		{name: "quota exceeded is not a candidate (too long a default pause)", reason: "quota_exceeded",
			errText: "quota exceeded", deadline: base.Add(60 * time.Minute), wantOK: false},
		{name: "auth never fixes itself by waiting", reason: "auth_invalid", errText: "401 unauthorized",
			deadline: base.Add(60 * time.Minute), wantOK: false},
		{name: "already waited once this call", reason: "rate_limited", errText: "429 rate limit",
			deadline: base.Add(60 * time.Minute), alreadyWaited: true, wantOK: false},
		{name: "no deadline tracked (MaxTime unset)", reason: "rate_limited", errText: "429 rate limit",
			deadline: time.Time{}, wantOK: false},
		{name: "wait would not leave the resume reserve", reason: "rate_limited", errText: "429 rate limit",
			deadline: base.Add(12 * time.Minute), wantOK: false},
		{name: "wait leaves exactly the resume reserve", reason: "rate_limited", errText: "429 rate limit",
			deadline: base.Add(20 * time.Minute), wantOK: true, wantWait: 10 * time.Minute},
		{name: "error text names a shorter retry-after", reason: "rate_limited", errText: "429: retry after 45s",
			deadline: base.Add(60 * time.Minute), wantOK: true, wantWait: time.Minute}, // clamped to providerpause's 1-minute floor
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wait, ok := rateLimitRetryWait(c.reason, c.errText, c.deadline, base, c.alreadyWaited)
			if ok != c.wantOK {
				t.Fatalf("ok = %v, want %v", ok, c.wantOK)
			}
			if ok && wait != c.wantWait {
				t.Fatalf("wait = %v, want %v", wait, c.wantWait)
			}
		})
	}
}

// fakeClock lets a test advance wall-clock time only when invokeOMP actually
// sleeps, so TestInvokeOMPWaitsOutRateLimitWhenNoCascadeTarget runs instantly
// instead of waiting out a real 10-minute pause.
type fakeClock struct {
	t           time.Time
	sleeps      []time.Duration
	sleepCtxErr bool // simulate the context dying mid-sleep
}

func (c *fakeClock) now() time.Time { return c.t }

func (c *fakeClock) sleep(ctx context.Context, d time.Duration) {
	c.sleeps = append(c.sleeps, d)
	if c.sleepCtxErr {
		return
	}
	c.t = c.t.Add(d)
}

// TestInvokeOMPWaitsOutRateLimitWhenNoCascadeTarget reproduces the exact gap
// behind run_20261021T184657Z_vuln-scanner_3c122d, run_20261022T175850Z_
// vuln-scanner_0278a7 and run_20261023T170617Z_vuln-scanner_baf0b0: Anthropic
// 429s the first omp call, [cascade].order names only openai-codex, and no
// openai-codex credential exists, so nextCascade always returns "". Before
// this change invokeOMP returned the 429 immediately with zero sub-agents
// run; now it waits out providerpause's default rate-limit pause (10 minutes)
// on the same provider and retries, inside a 60-minute run budget that has
// room for it.
func TestInvokeOMPWaitsOutRateLimitWhenNoCascadeTarget(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{t: time.Date(2026, 10, 24, 18, 0, 0, 0, time.UTC)}
	cfg := &config.File{WorkspaceDir: t.TempDir()}
	cfg.Cascade.Order = []string{"openai-codex"}
	cfg.Cascade.On = []string{"rate_limited"}
	seq := &seqOMP{errs: []error{fmt.Errorf("429 rate limit")}, text: "ok"}
	rec := &ledger.Record{Provider: "anthropic"}
	deps := Deps{
		OMP:          seq,
		Now:          clock.now,
		Sleep:        clock.sleep,
		PickSelector: func(provider, tier string) string { return "" }, // no credential for any cascade provider
	}.withDefaults()
	result, err := invokeOMP(context.Background(), cfg, &skill.Skill{}, rec, omp.Request{MaxTime: 60 * time.Minute}, deps, true)
	if err != nil {
		t.Fatalf("expected the retry to succeed, got %v", err)
	}
	if result.Text != "ok" {
		t.Fatalf("result.Text = %q", result.Text)
	}
	if seq.calls != 2 {
		t.Fatalf("expected 2 omp calls (fail then retry), got %d", seq.calls)
	}
	if len(clock.sleeps) != 1 {
		t.Fatalf("expected exactly 1 sleep, got %d (%v)", len(clock.sleeps), clock.sleeps)
	}
	if clock.sleeps[0] != 10*time.Minute {
		t.Fatalf("sleep duration = %v, want the 10-minute rate-limit default", clock.sleeps[0])
	}
	if rec.Provider != "anthropic" || rec.FallbackReason != "" {
		t.Fatalf("expected a same-provider retry, not a cascade: provider=%s fallback=%q", rec.Provider, rec.FallbackReason)
	}
	if rec.Attempts != 2 {
		t.Fatalf("rec.Attempts = %d, want 2", rec.Attempts)
	}
}

// TestInvokeOMPGivesUpWhenRateLimitWaitWouldNotLeaveReserve is the same shape
// as TestInvokeOMPWaitsOutRateLimitWhenNoCascadeTarget but on a run with only
// 12 minutes of budget left: waiting out the 10-minute default pause would
// leave only 2 minutes, under minResumeReserve, so invokeOMP must not wait and
// must surface the original error instead of silently eating the whole
// remaining budget on a wait that leaves no time to do anything after.
func TestInvokeOMPGivesUpWhenRateLimitWaitWouldNotLeaveReserve(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{t: time.Date(2026, 10, 24, 18, 0, 0, 0, time.UTC)}
	cfg := &config.File{WorkspaceDir: t.TempDir()}
	cfg.Cascade.Order = []string{"openai-codex"}
	cfg.Cascade.On = []string{"rate_limited"}
	seq := &seqOMP{errs: []error{fmt.Errorf("429 rate limit")}, text: "ok"}
	rec := &ledger.Record{Provider: "anthropic"}
	deps := Deps{
		OMP:          seq,
		Now:          clock.now,
		Sleep:        clock.sleep,
		PickSelector: func(provider, tier string) string { return "" },
	}.withDefaults()
	_, err := invokeOMP(context.Background(), cfg, &skill.Skill{}, rec, omp.Request{MaxTime: 12 * time.Minute}, deps, true)
	if err == nil {
		t.Fatal("expected the 429 to surface, not be waited out")
	}
	if seq.calls != 1 {
		t.Fatalf("expected exactly 1 omp call (no retry), got %d", seq.calls)
	}
	if len(clock.sleeps) != 0 {
		t.Fatalf("expected no sleep, got %v", clock.sleeps)
	}
}

// spentOMP rate-limits after consuming the whole cost budget.
type spentOMP struct{ calls int }

func (s *spentOMP) Fake() {}

func (s *spentOMP) Run(ctx context.Context, req omp.Request) (omp.Result, error) {
	s.calls++
	return omp.Result{Metered: omp.Metered{CostUSD: req.Limits.MaxCostUSD}}, fmt.Errorf("429 rate limit")
}

// TestInvokeOMPDoesNotWaitOnSpentBudget: a 429 that lands after the run spent
// its whole budget must not wait and retry with a fresh one, the same rule the
// cascade path applies, or max_run_cost_usd could be spent twice.
func TestInvokeOMPDoesNotWaitOnSpentBudget(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{t: time.Date(2026, 10, 24, 18, 0, 0, 0, time.UTC)}
	cfg := &config.File{WorkspaceDir: t.TempDir()}
	cfg.Cascade.Order = []string{"openai-codex"}
	cfg.Cascade.On = []string{"rate_limited"}
	o := &spentOMP{}
	rec := &ledger.Record{Provider: "anthropic"}
	deps := Deps{
		OMP:          o,
		Now:          clock.now,
		Sleep:        clock.sleep,
		PickSelector: func(provider, tier string) string { return "" },
	}.withDefaults()
	req := omp.Request{MaxTime: 60 * time.Minute, Limits: omp.Limits{MaxCostUSD: 5}}
	if _, err := invokeOMP(context.Background(), cfg, &skill.Skill{}, rec, req, deps, true); err == nil {
		t.Fatal("expected the 429 to surface on a spent budget")
	}
	if o.calls != 1 || len(clock.sleeps) != 0 {
		t.Fatalf("expected 1 call and no wait on a spent budget, got %d calls, sleeps %v", o.calls, clock.sleeps)
	}
}

// TestInvokeOMPWaitsOnceNotTwice guards against a provider that rate-limits
// twice in a row burning the whole run on waits: a second consecutive 429
// after the one same-provider retry must fail immediately, even with budget
// left for another wait.
func TestInvokeOMPWaitsOnceNotTwice(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{t: time.Date(2026, 10, 24, 18, 0, 0, 0, time.UTC)}
	cfg := &config.File{WorkspaceDir: t.TempDir()}
	cfg.Cascade.Order = []string{"openai-codex"}
	cfg.Cascade.On = []string{"rate_limited"}
	seq := &seqOMP{errs: []error{fmt.Errorf("429 rate limit"), fmt.Errorf("429 rate limit")}, text: "ok"}
	rec := &ledger.Record{Provider: "anthropic"}
	deps := Deps{
		OMP:          seq,
		Now:          clock.now,
		Sleep:        clock.sleep,
		PickSelector: func(provider, tier string) string { return "" },
	}.withDefaults()
	_, err := invokeOMP(context.Background(), cfg, &skill.Skill{}, rec, omp.Request{MaxTime: 60 * time.Minute}, deps, true)
	if err == nil {
		t.Fatal("expected the second 429 to surface, not be waited out again")
	}
	if seq.calls != 2 {
		t.Fatalf("expected 2 omp calls (initial + 1 retry), got %d", seq.calls)
	}
	if len(clock.sleeps) != 1 {
		t.Fatalf("expected exactly 1 sleep (the first retry only), got %d", len(clock.sleeps))
	}
}

// TestCascadeOnAuth reproduces an overnight instance failure: omp hard-fails
// with "No API key found for anthropic" (a missing/expired credential). That must
// cascade to the configured fallback provider instead of dead-stopping, since the
// primary provider's auth - not the skill - is the problem.
func TestCascadeOnAuth(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.OMP.Provider = "anthropic"
	cfg.Cascade.Order = []string{"openrouter"}
	seq := &seqOMP{errs: []error{fmt.Errorf("omp exit 1: No API key found for anthropic. Use /login")}, text: "HEARTBEAT_OK"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:          seq,
		Git:          noopGit{},
		Notify:       skipNotify{},
		Now:          func() time.Time { return time.Date(2026, 9, 4, 3, 6, 0, 0, time.UTC) },
		PickSelector: func(provider, tier string) string { return provider + "/model" },
	})
	if err != nil {
		t.Fatal(err)
	}
	if seq.calls != 2 {
		t.Fatalf("calls %d", seq.calls)
	}
	if rec.FallbackReason != "auth_missing" || rec.Provider != "openrouter" || rec.Attempts != 2 {
		t.Fatalf("%+v", rec)
	}
	if rec.ActualModel != "openrouter/model" {
		t.Fatalf("actual_model %s", rec.ActualModel)
	}
}

func TestNoCascadeOnSkillBug(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, _ := config.Load(filepath.Join(root, "aeon.toml"))
	cfg.Cascade.Order = []string{"openai-codex", "openrouter"}
	cfg.Cascade.On = []string{"unavailable", "rate_limited", "quota_exceeded", "timeout"}
	seq := &seqOMP{errs: []error{fmt.Errorf("invalid skill prompt")}, text: "nope"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:          seq,
		Git:          noopGit{},
		Notify:       skipNotify{},
		Now:          func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
		PickSelector: func(provider, tier string) string { return provider + "/model" },
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if seq.calls != 1 {
		t.Fatalf("cascaded on skill bug, calls %d", seq.calls)
	}
	if rec.FallbackReason != "" {
		t.Fatalf("fallback %s", rec.FallbackReason)
	}
}

func TestNotifyFailureWritesOutbox(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, _ := config.Load(filepath.Join(root, "aeon.toml"))
	cfg.Channels.Telegram.Enabled = true
	cfg.Grants = map[string]config.Grant{"notify": {Capabilities: []string{"sends_notifications"}}}
	fake := &fakeOMP{text: sentResult}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: failNotify{err: "http 500"},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Notify != "failed" {
		t.Fatalf("notify %s", rec.Notify)
	}
	items, err := channels.ListOutbox(root)
	if err != nil || len(items) != 1 || items[0].RunID != rec.ID {
		t.Fatalf("outbox %+v %v", items, err)
	}
	ok := &okNotify{}
	n, err := DrainOutbox(context.Background(), cfg, ledger.New(root), Deps{Notify: ok})
	if err != nil || n != 1 || ok.n != 1 {
		t.Fatalf("drain n=%d err=%v sends=%d", n, err, ok.n)
	}
	items, _ = channels.ListOutbox(root)
	if len(items) != 0 {
		t.Fatalf("outbox leftover %+v", items)
	}
	got, _ := ledger.New(root).Load(rec.ID)
	if got.Notify != "delivered" {
		t.Fatalf("ledger notify %s", got.Notify)
	}
}

func TestReconcileStuck(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := ledger.New(root)
	old := time.Now().UTC().Add(-2 * time.Hour)
	rec := &ledger.Record{ID: "run_stuck", Skill: "digest", Status: ledger.StatusDispatched, CreatedAt: old, UpdatedAt: old}
	raw, _ := json.MarshalIndent(rec, "", "  ")
	if err := os.MkdirAll(store.EventsDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.Path(rec.ID), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	n, _, retries, err := ReconcileStuck(nil, store, time.Now().UTC(), 45*time.Minute)
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	// This stuck run had no idempotency key, so it is not re-dispatched.
	if len(retries) != 0 {
		t.Fatalf("unexpected retries %v", retries)
	}
	got, _ := store.Load("run_stuck")
	if got.Status != ledger.StatusLost || got.Error == "" {
		t.Fatalf("%+v", got)
	}
}

func TestGitHubTokenNotInheritedWithoutGrant(t *testing.T) {
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH_TOKEN", "secret-gh")
	t.Setenv("OPENROUTER_API_KEY", "or-key")
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	_, err = Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if fake.last.EnvSpec.GitHub {
		t.Fatal("heartbeat must not receive GH_TOKEN")
	}
	if err := os.WriteFile(filepath.Join(root, "skills", "heartbeat", "skill.toml"), []byte("name = \"heartbeat\"\ncapabilities = [\"repository_write\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg.Grants = map[string]config.Grant{"github": {Capabilities: []string{"repository_read"}}}
	fake2 := &fakeOMP{text: "HEARTBEAT_OK"}
	_, err = Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake2,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if fake2.last.EnvSpec.GitHub {
		t.Fatal("repository_write without grant must not receive GH_TOKEN")
	}
}

func TestGitHubTokenPassedWhenGranted(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "github-monitor", "skill.toml"), "name = \"github-monitor\"\ncapabilities = [\"repository_read\"]\n")
	mustWrite(t, filepath.Join(root, "skills", "github-monitor", "SKILL.md"), "# github-monitor\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Grants = map[string]config.Grant{"github": {Capabilities: []string{"repository_read"}}}
	fake := &fakeOMP{text: "GITHUB_MONITOR_OK"}
	_, err = Run(context.Background(), cfg, Options{Skill: "github-monitor", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !fake.last.EnvSpec.GitHub {
		t.Fatal("granted repository_read should pass GH_TOKEN")
	}
}

func TestSkillSecretsPassedToOMP(t *testing.T) {
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "kpi-daily", "skill.toml"), ""+
		"name = \"kpi-daily\"\n"+
		"capabilities = [\"repository_read\"]\n"+
		"secrets = [\"GH_GLOBAL\", \"POSTHOG_API_KEY?\"]\n"+
		"tools = [\"bash\", \"read\", \"write\"]\n")
	mustWrite(t, filepath.Join(root, "skills", "kpi-daily", "SKILL.md"), "# kpi\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Grants = map[string]config.Grant{"github": {Capabilities: []string{"repository_read"}}}
	t.Setenv("OPENROUTER_API_KEY", "or-key")
	t.Setenv("GH_GLOBAL", "pat")
	t.Setenv("POSTHOG_API_KEY", "phx")
	fake := &fakeOMP{text: "KPI_OK"}
	_, err = Run(context.Background(), cfg, Options{Skill: "kpi-daily", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 9, 1, 6, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !fake.last.EnvSpec.GitHub {
		t.Fatal("kpi-daily should receive GH_TOKEN")
	}
	got := strings.Join(fake.last.EnvSpec.Extra, ",")
	if !strings.Contains(got, "GH_GLOBAL") || !strings.Contains(got, "POSTHOG_API_KEY") {
		t.Fatalf("extra secrets %q", got)
	}
}

// TestGitHubSecretWithheldWithoutGrant: a skill that lists a GitHub key in its
// secrets but holds no repository grant runs without it, and the run record
// names what was withheld. A required one skips the run before omp starts.
func TestGitHubSecretWithheldWithoutGrant(t *testing.T) {
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "scan", "skill.toml"), ""+
		"name = \"scan\"\n"+
		"secrets = [\"GH_TOKEN?\", \"GH_GLOBAL?\", \"GITLAB_TOKEN?\", \"POSTHOG_API_KEY?\"]\n")
	mustWrite(t, filepath.Join(root, "skills", "scan", "SKILL.md"), "# scan\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENROUTER_API_KEY", "or-key")
	t.Setenv("GH_TOKEN", "operator-gh-token")
	t.Setenv("GH_GLOBAL", "operator-gh-token")
	t.Setenv("GITLAB_TOKEN", "operator-gl-token")
	t.Setenv("POSTHOG_API_KEY", "phx")
	deps := func(f *fakeOMP) Deps {
		return Deps{OMP: f, Git: noopGit{}, Notify: skipNotify{},
			Now: func() time.Time { return time.Date(2026, 9, 1, 6, 0, 0, 0, time.UTC) }}
	}
	fake := &fakeOMP{text: "SCAN_OK"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "scan", NoGit: true, NoScore: true, NoNotify: true}, deps(fake))
	if err != nil {
		t.Fatal(err)
	}
	if fake.last.EnvSpec.GitHub {
		t.Fatal("ungranted skill got the GitHub grant")
	}
	env := omp.BuildEnv(os.Environ(), fake.last.EnvSpec)
	for _, kv := range env {
		if strings.Contains(kv, "operator-gh-token") || strings.Contains(kv, "operator-gl-token") {
			t.Fatalf("operator repository token reached an ungranted skill: %s", kv)
		}
	}
	if got := strings.Join(rec.WithheldSecrets, ","); got != "GH_TOKEN,GH_GLOBAL,GITLAB_TOKEN" {
		t.Fatalf("withheld secrets = %q", got)
	}
	if !strings.Contains(fake.last.AppendSys, "gh and glab will not authenticate") {
		t.Fatalf("system note:\n%s", fake.last.AppendSys)
	}
	// With a GitHub origin the note names the repo the grant lookup used, so
	// a grant left on an old owner is reported as such.
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/neworg/instance.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	fake = &fakeOMP{text: "SCAN_OK"}
	if _, err := Run(context.Background(), cfg, Options{Skill: "scan", NoGit: true, NoScore: true, NoNotify: true}, deps(fake)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fake.last.AppendSys, "no repository grant targeting neworg/instance") {
		t.Fatalf("system note does not name the origin:\n%s", fake.last.AppendSys)
	}

	mustWrite(t, filepath.Join(root, "skills", "scan", "skill.toml"), "name = \"scan\"\nsecrets = [\"GH_TOKEN\"]\n")
	fake2 := &fakeOMP{text: "should not run"}
	rec, err = Run(context.Background(), cfg, Options{Skill: "scan", NoGit: true, NoScore: true, NoNotify: true}, deps(fake2))
	if err == nil || fake2.calls != 0 {
		t.Fatalf("required GitHub secret without a grant should skip: err=%v calls=%d", err, fake2.calls)
	}
	if rec == nil || !strings.Contains(rec.Error, "repository grant") {
		t.Fatalf("record: %+v", rec)
	}
}

// TestModelCredentialWithheldWithoutGrant: a model-provider credential a skill
// lists in secrets reaches omp only with a model_credentials grant naming its
// provider. Without one the record names it, the model is told to treat it as
// unset, and a required one skips the run before omp starts. The run's own
// provider key still reaches omp as the engine's credential.
func TestModelCredentialWithheldWithoutGrant(t *testing.T) {
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "aeon.toml"), "version = 1\n[omp]\nbinary = \"omp\"\nprovider = \"openrouter\"\n")
	mustWrite(t, filepath.Join(root, "skills", "scan", "skill.toml"), ""+
		"name = \"scan\"\n"+
		"secrets = [\"CLAUDE_CODE_OAUTH_TOKEN?\", \"ANTHROPIC_OAUTH_TOKEN?\", \"OPENROUTER_API_KEY?\", \"POSTHOG_API_KEY?\"]\n")
	mustWrite(t, filepath.Join(root, "skills", "scan", "SKILL.md"), "# scan\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENROUTER_API_KEY", "engine-openrouter-key")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "operator-cc-setup-token")
	t.Setenv("ANTHROPIC_OAUTH_TOKEN", "operator-cc-setup-token")
	t.Setenv("POSTHOG_API_KEY", "phx-key-value")
	now := time.Date(2026, 9, 1, 6, 0, 0, 0, time.UTC)
	run := func(f *fakeOMP) (*ledger.Record, error) {
		return Run(context.Background(), cfg, Options{Skill: "scan", NoGit: true, NoScore: true, NoNotify: true},
			Deps{OMP: f, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return now }})
	}
	fake := &fakeOMP{text: "SCAN_OK"}
	rec, err := run(fake)
	if err != nil {
		t.Fatal(err)
	}
	env := strings.Join(omp.BuildEnv(os.Environ(), fake.last.EnvSpec), "\n")
	if strings.Contains(env, "operator-cc-setup-token") {
		t.Fatalf("the operator's Claude token reached an ungranted skill:\n%s", env)
	}
	if !strings.Contains(env, "OPENROUTER_API_KEY=engine-openrouter-key") || !strings.Contains(env, "POSTHOG_API_KEY=phx-key-value") {
		t.Fatalf("engine provider key or ordinary secret missing:\n%s", env)
	}
	if got := strings.Join(rec.WithheldSecrets, ","); got != "CLAUDE_CODE_OAUTH_TOKEN,ANTHROPIC_OAUTH_TOKEN,OPENROUTER_API_KEY" {
		t.Fatalf("withheld secrets = %q", got)
	}
	if !strings.Contains(fake.last.AppendSys, "Withheld model credentials: CLAUDE_CODE_OAUTH_TOKEN") || strings.Contains(fake.last.AppendSys, "repository grant") {
		t.Fatalf("system note:\n%s", fake.last.AppendSys)
	}

	// A grant naming anthropic lets the Claude tokens through, not OpenRouter.
	cfg.Grants = map[string]config.Grant{"models": {Capabilities: []string{"model_credentials"}, Targets: []string{"anthropic"}}}
	fake = &fakeOMP{text: "SCAN_OK"}
	if rec, err = run(fake); err != nil {
		t.Fatal(err)
	}
	env = strings.Join(omp.BuildEnv(os.Environ(), fake.last.EnvSpec), "\n")
	if !strings.Contains(env, "CLAUDE_CODE_OAUTH_TOKEN=operator-cc-setup-token") || !strings.Contains(env, "ANTHROPIC_OAUTH_TOKEN=operator-cc-setup-token") {
		t.Fatalf("granted Claude tokens missing:\n%s", env)
	}
	if got := strings.Join(rec.WithheldSecrets, ","); got != "OPENROUTER_API_KEY" {
		t.Fatalf("withheld secrets with an anthropic grant = %q", got)
	}
	if used := config.DailyUsed(root, "models", now); used != 1 {
		t.Fatalf("model_credentials grant used %d times, want 1", used)
	}

	cfg.Grants = nil
	mustWrite(t, filepath.Join(root, "skills", "scan", "skill.toml"), "name = \"scan\"\nsecrets = [\"ANTHROPIC_OAUTH_TOKEN\"]\n")
	fake = &fakeOMP{text: "should not run"}
	rec, err = run(fake)
	if err == nil || fake.calls != 0 {
		t.Fatalf("required model credential without a grant should skip: err=%v calls=%d", err, fake.calls)
	}
	if rec == nil || !strings.Contains(rec.Error, "model_credentials") || !strings.Contains(rec.Error, `targets = ["anthropic"]`) {
		t.Fatalf("record: %+v", rec)
	}
}

// TestSandboxSwitch: [sandbox] mode = "macos" launches omp under a generated
// sandbox profile on a local darwin run; unset, outbound off turns it on there
// and outbound on leaves it off; a skill's own sandbox key overrides the mode;
// and where the sandbox cannot apply (an Actions run) the run proceeds without
// it, or is refused when required.
func TestSandboxSwitch(t *testing.T) {
	realSandboxExec(t)
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENROUTER_API_KEY", "or-key")
	t.Setenv("GITHUB_ACTIONS", "")
	run := func() (*ledger.Record, *fakeOMP, error) {
		fake := &fakeOMP{text: "HEARTBEAT_OK"}
		rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
			OMP: fake, Git: noopGit{}, Notify: skipNotify{},
			Now: func() time.Time { return time.Date(2026, 9, 1, 6, 0, 0, 0, time.UTC) },
		})
		return rec, fake, err
	}
	rec, fake, err := run()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" && sandbox.ExecAvailable() {
		if fake.last.SandboxProfile == "" || rec.Sandbox != "macos" {
			t.Fatalf("outbound off turns the sandbox on by default on a local darwin run: profile=%q record=%q", fake.last.SandboxProfile, rec.Sandbox)
		}
	} else if fake.last.SandboxProfile != "" || rec.Sandbox != "" {
		t.Fatalf("off macOS the default stays off, with no record note: profile=%q record=%q", fake.last.SandboxProfile, rec.Sandbox)
	}
	cfg.Security.Outbound = "on"
	if rec, fake, err = run(); err != nil || fake.last.SandboxProfile != "" || rec.Sandbox != "" {
		t.Fatalf("outbound on keeps the sandbox off by default: err=%v profile=%q record=%q", err, fake.last.SandboxProfile, rec.Sandbox)
	}
	cfg.Security.Outbound = ""
	cfg.Sandbox.Mode = sandbox.ModeOff
	if rec, fake, err = run(); err != nil || fake.last.SandboxProfile != "" || rec.Sandbox != "" {
		t.Fatalf("an explicit [sandbox] mode = off opts out of the default: err=%v profile=%q record=%q", err, fake.last.SandboxProfile, rec.Sandbox)
	}

	cfg.Sandbox.Mode = sandbox.ModeMacOS
	rec, fake, err = run()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" {
		if fake.last.SandboxProfile == "" || rec.Sandbox != "macos" {
			t.Fatalf("macos mode on a local darwin run: profile=%q record=%q", fake.last.SandboxProfile, rec.Sandbox)
		}
		if !strings.Contains(strings.Join(fake.last.ExtraEnv, " "), "GH_CONFIG_DIR=") {
			t.Fatalf("a sandboxed run needs an empty gh config dir: %v", fake.last.ExtraEnv)
		}
		if _, err := os.Stat(fake.last.SandboxProfile); !os.IsNotExist(err) {
			t.Fatalf("the profile must be removed after the run: %v", err)
		}
	} else if fake.last.SandboxProfile != "" || !strings.HasPrefix(rec.Sandbox, "unsupported: ") {
		t.Fatalf("macos mode off darwin proceeds without: profile=%q record=%q", fake.last.SandboxProfile, rec.Sandbox)
	}

	cfg.Skills["heartbeat"] = func() config.SkillConfig { sc := cfg.Skills["heartbeat"]; sc.Sandbox = "off"; return sc }()
	if rec, fake, err = run(); err != nil || fake.last.SandboxProfile != "" || rec.Sandbox != "" {
		t.Fatalf("a skill's sandbox = off overrides the mode: err=%v profile=%q record=%q", err, fake.last.SandboxProfile, rec.Sandbox)
	}
	cfg.Skills["heartbeat"] = func() config.SkillConfig { sc := cfg.Skills["heartbeat"]; sc.Sandbox = ""; return sc }()

	t.Setenv("GITHUB_ACTIONS", "true")
	if rec, fake, err = run(); err != nil || fake.last.SandboxProfile != "" || !strings.HasPrefix(rec.Sandbox, "unsupported: ") {
		t.Fatalf("an Actions run proceeds without the sandbox: err=%v record=%q", err, rec.Sandbox)
	}
	cfg.Sandbox.Required = true
	rec, fake, err = run()
	if err == nil || fake.calls != 0 || !strings.Contains(rec.Error, "sandbox is required") {
		t.Fatalf("a required sandbox that cannot apply refuses the run: err=%v calls=%d record=%+v", err, fake.calls, rec)
	}
}

func TestMissingRequiredSecretSkips(t *testing.T) {
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "kpi-daily", "skill.toml"), "name = \"kpi-daily\"\nsecrets = [\"GH_GLOBAL\"]\n")
	mustWrite(t, filepath.Join(root, "skills", "kpi-daily", "SKILL.md"), "# kpi\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENROUTER_API_KEY", "or-key")
	_ = os.Unsetenv("GH_GLOBAL")
	fake := &fakeOMP{text: "should not run"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "kpi-daily", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 9, 1, 6, 0, 0, 0, time.UTC) },
	})
	if err == nil {
		t.Fatal("expected missing-secret error")
	}
	if rec == nil || rec.Error == "" || !strings.Contains(rec.Error, "GH_GLOBAL") {
		t.Fatalf("record: %+v", rec)
	}
	if fake.calls != 0 {
		t.Fatal("omp should not run")
	}
}

func TestUsageGateSkipsScheduledThinker(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, _ := config.Load(filepath.Join(root, "aeon.toml"))
	cfg.Subscriptions = map[string]config.Subscription{"primary": {UsageTargetPercent: 80, ReservePercent: 10}}
	fake := &fakeOMP{text: "should not run"}
	over := auth.UsageSnap{Known: true, Percent: 91, Provider: "openai-codex"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, Scheduled: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
		Usage:  &over,
	})
	if err != nil {
		t.Fatal(err)
	}
	if fake.calls != 0 {
		t.Fatal("omp should not run")
	}
	if rec.Error == "" || rec.Notify != "skipped" {
		t.Fatalf("%+v", rec)
	}
}

func TestScoreGateSkipsScheduled(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "evolve", "skill.toml"), "name = \"evolve\"\nwrite_scope = \"skills\"\n")
	mustWrite(t, filepath.Join(root, "skills", "evolve", "SKILL.md"), "# evolve\n")
	mustWrite(t, filepath.Join(root, "aeon.toml"), `version = 1
[omp]
binary = "omp"
[maintenance]
enabled = true
allow_prs = false
[skills.heartbeat]
enabled = true
write_scope = "own-memory"
[skills.evolve]
enabled = true
write_scope = "skills"
requires = ["skill-health"]
min_score = 3
`)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	store := ledger.New(root)
	low := 2
	ok := ledger.Bool(true)
	if err := store.Save(&ledger.Record{ID: "run_health", Skill: "skill-health", Status: ledger.StatusCompleted, SkillSuccess: ok, Score: &low}); err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{text: "should not run"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "evolve", NoGit: true, NoScore: true, NoNotify: true, Scheduled: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 18, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if fake.calls != 0 {
		t.Fatal("score gate should skip omp")
	}
	if rec.Error == "" || rec.Error[:10] != "score gate" {
		t.Fatalf("error %q", rec.Error)
	}

	// A newer quiet success of the required skill (one all-clear line the
	// runner did not score) passes the gate like a good score.
	if err := store.Save(&ledger.Record{ID: "run_health_quiet", Skill: "skill-health", Status: ledger.StatusCompleted, SkillSuccess: ok,
		ScoreStatus: ledger.ScoreSkipped, ScoreFlags: []string{ledger.ScoreFlagQuiet}, CreatedAt: time.Date(2026, 8, 31, 17, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	fake = &fakeOMP{text: "EVOLVE_QUIET"}
	rec, err = Run(context.Background(), cfg, Options{Skill: "evolve", NoGit: true, NoScore: true, NoNotify: true, Scheduled: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 18, 15, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(rec.Error, "score gate") || fake.calls == 0 {
		t.Fatalf("a quiet required skill should pass the gate: calls=%d error %q", fake.calls, rec.Error)
	}
}

func TestMCPWrittenForMatchingServer(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "heartbeat", "skill.toml"), "name = \"heartbeat\"\nwrite_scope = \"own-memory\"\ntools = [\"github.diff\"]\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Tools.Servers = []config.ToolServer{{Name: "github", Command: "github-mcp", Scope: "any"}}
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	_, err = Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !fake.sawMCP {
		t.Fatal("expected .omp/mcp.json during omp")
	}
	got := strings.Join(fake.last.Tools, ",")
	if !strings.Contains(got, "mcp__github_diff") {
		t.Fatalf("tools %s", got)
	}
	if _, err := os.Stat(filepath.Join(root, ".omp", "mcp.json")); !os.IsNotExist(err) {
		t.Fatal("mcp.json should be removed after the run")
	}
}

func TestEmptyToolsForcesNoTools(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "heartbeat", "skill.toml"), "name = \"heartbeat\"\nwrite_scope = \"own-memory\"\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	_, err = Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !fake.last.NoTools {
		t.Fatal("empty tools must pass --no-tools")
	}
}

func TestRuntimeGateBlocksActionsSkillLocally(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	deny := "actions"
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		deny = "local"
	}
	mustWrite(t, filepath.Join(root, "skills", "heartbeat", "skill.toml"), "name = \"heartbeat\"\nruntime = \""+deny+"\"\nwrite_scope = \"own-memory\"\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{text: "no"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if fake.calls != 0 {
		t.Fatal("omp should not run")
	}
	if rec.Error == "" || rec.Error[:8] != "runtime:" {
		t.Fatalf("error %q", rec.Error)
	}
	// A runtime skip is a policy skip: it never counts toward the circuit.
	cron, err := ledger.New(root).LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	if e := cron["heartbeat"]; e.ConsecutiveFails != 0 || e.TotalFailures != 0 {
		t.Fatalf("runtime skip counted as a failure: %+v", e)
	}
}

func TestCriticalRequiresConfirm(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "heartbeat", "skill.toml"), "name = \"heartbeat\"\nrisk = \"critical\"\nwrite_scope = \"own-memory\"\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{text: "no"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if fake.calls != 0 || rec.Error == "" {
		t.Fatalf("%+v", rec)
	}
}

// A critical skill never runs unattended, even when the caller set Confirm:
// nobody is at the keyboard to have confirmed it.
func TestCriticalNeverRunsUnattended(t *testing.T) {
	t.Parallel()
	for name, opts := range map[string]Options{
		"scheduled": {Scheduled: true},
		"delegated": {ParentRunID: "run_20260831T075900Z_monolith_aaaaaa"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeInstance(t, root)
			mustWrite(t, filepath.Join(root, "skills", "heartbeat", "skill.toml"), "name = \"heartbeat\"\nrisk = \"critical\"\nwrite_scope = \"own-memory\"\n")
			cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
			if err != nil {
				t.Fatal(err)
			}
			opts.Skill, opts.Confirm, opts.NoGit, opts.NoScore, opts.NoNotify = "heartbeat", true, true, true, true
			fake := &fakeOMP{text: "no"}
			rec, _ := Run(context.Background(), cfg, opts, Deps{
				OMP:    fake,
				Git:    noopGit{},
				Notify: skipNotify{},
				Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
			})
			if fake.calls != 0 {
				t.Fatalf("an unattended critical run started the model: %+v", rec)
			}
			if rec == nil || !strings.Contains(rec.Error, "never runs unattended") {
				t.Fatalf("record = %+v, want the unattended critical skip reason", rec)
			}
		})
	}
}

func TestNotifySkippedWithoutGrant(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, _ := config.Load(filepath.Join(root, "aeon.toml"))
	cfg.Channels.Telegram.Enabled = true
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: failNotify{err: "should not send"},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Notify != "skipped" {
		t.Fatalf("notify %s", rec.Notify)
	}
}

func TestChooseBestPendingThenPickA(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "heartbeat", "skill.toml"), "name = \"heartbeat\"\nwrite_scope = \"own-memory\"\nfeedback_mode = \"choose-best\"\nchoose_dimension = \"tone\"\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Choice != "pending" {
		t.Fatalf("choice %s", rec.Choice)
	}
	if fake.calls < 2 {
		t.Fatalf("calls %d", fake.calls)
	}
	if _, err := os.Stat(filepath.Join(root, "output", "heartbeat", "latest.md")); err == nil {
		t.Fatal("latest.md should wait for choose")
	}
	a, _ := os.ReadFile(ledger.LocalPath(root, rec.VariantAPath))
	b, _ := os.ReadFile(ledger.LocalPath(root, rec.VariantBPath))
	if !strings.Contains(string(a), "VARIANT_A") || !strings.Contains(string(b), "VARIANT_B") {
		t.Fatalf("a=%q b=%q", a, b)
	}
	// An explicit non-verdict rank alongside a valid pick must be rejected, not
	// recorded, and must leave the run still pending.
	if _, err := React(cfg, rec.ID, "maybe", "a", "", time.Now(), noopGit{}, true); err == nil {
		t.Fatal("an invalid rank on a choose-best pick should error")
	}
	if still, _ := ledger.New(cfg.WorkspaceDir).Load(rec.ID); still.Choice != "pending" {
		t.Fatalf("rejected react must not consume the pending choice, got %q", still.Choice)
	}
	got, err := Choose(cfg, rec.ID, "a", noopGit{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if got.Choice != "a" {
		t.Fatalf("choice %s", got.Choice)
	}
	latest, err := os.ReadFile(filepath.Join(root, "output", "heartbeat", "latest.md"))
	if err != nil || !strings.Contains(string(latest), "VARIANT_A") {
		t.Fatalf("latest %q %v", latest, err)
	}
	if _, err := Choose(cfg, rec.ID, "b", noopGit{}, true); err == nil || !strings.Contains(err.Error(), "already chosen (a)") {
		t.Fatalf("a second pick must say the run is already chosen, got %v", err)
	}
}

// TestReactRecordsRewardSignal: the single reward record (decision 2) attaches a
// human rank and operator to any run, and a choose-best pick flows through the
// same React path.
func TestReactRecordsRewardSignal(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	now := func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) }
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	// A bare rank on an ordinary run records the reward signal with attribution.
	got, err := React(cfg, rec.ID, "up", "", "operator", now(), noopGit{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if got.Reaction == nil || got.Reaction.Rank != "up" || got.Reaction.Operator != "operator" {
		t.Fatalf("reaction not recorded: %+v", got.Reaction)
	}
	if reactionRankOf(got) != "up" || reactionByOf(got) != "operator" {
		t.Fatalf("scorer accessors: rank=%q by=%q", reactionRankOf(got), reactionByOf(got))
	}
	// --pick on a run that is not a choose-best is rejected.
	if _, err := React(cfg, rec.ID, "up", "a", "", now(), noopGit{}, true); err == nil || strings.Contains(err.Error(), "--pick") || !strings.Contains(err.Error(), "not a choose-best run") {
		t.Fatalf("pick on a non-choose-best run: %v", err)
	}
	// aeon choose shares the path: its error must not name react's flag.
	if _, err := Choose(cfg, rec.ID, "a", noopGit{}, true); err == nil || strings.Contains(err.Error(), "--pick") {
		t.Fatalf("choose on a non-choose-best run: %v", err)
	}
	// An invalid rank is rejected.
	if _, err := React(cfg, rec.ID, "meh", "", "", now(), noopGit{}, true); err == nil {
		t.Fatal("invalid rank should error")
	}
	// The default operator is used when none is given.
	got2, err := React(cfg, rec.ID, "down", "", "", now(), noopGit{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if got2.Reaction.Operator != "operator" {
		t.Fatalf("default operator: %q", got2.Reaction.Operator)
	}
}

// TestRunSeverityMapping: a run's outcome maps to a channel severity (§13) so an
// error is labeled and legible, a degraded run warns, a clean run is quiet. A
// planned usage switch to another provider is a clean run too.
func TestRunSeverityMapping(t *testing.T) {
	t.Parallel()
	no := false
	cases := []struct {
		rec  *ledger.Record
		want channels.Severity
	}{
		{&ledger.Record{Status: ledger.StatusCompleted}, channels.Info},
		{&ledger.Record{Status: ledger.StatusLost}, channels.Error},
		{&ledger.Record{SkillSuccess: &no}, channels.Error},
		{&ledger.Record{ScopeOK: &no}, channels.Error},
		{&ledger.Record{Error: "boom"}, channels.Error},
		{&ledger.Record{StrippedCaps: []string{"deploy"}}, channels.Warn},
		{&ledger.Record{FallbackReason: "rate_limited"}, channels.Warn},
		{&ledger.Record{FallbackReason: "usage_threshold"}, channels.Info},
		{&ledger.Record{FallbackReason: "usage_unknown"}, channels.Info},
	}
	for i, c := range cases {
		if got := runSeverity(c.rec); got != c.want {
			t.Fatalf("case %d: got %q want %q", i, got, c.want)
		}
	}
}

func TestAutoresearchAutoPicks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "heartbeat", "skill.toml"),
		"name = \"heartbeat\"\nwrite_scope = \"own-memory\"\nfeedback_mode = \"autoresearch\"\nvariants = 2\nchoose_dimension = \"tone\"\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{
		text:      "HEARTBEAT_OK",
		scoreJSON: `{"score":4,"correctness":4,"usefulness":4,"strategy_alignment":4,"evidence":4,"scope_compliance":5,"memory_hygiene":5,"channel_formatting":5,"flags":[]}`,
	}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rec.Choice, "auto:") {
		t.Fatalf("expected auto choice, got %q", rec.Choice)
	}
	if rec.ScoreStatus != ledger.ScoreScored || rec.Score == nil || *rec.Score != 4 {
		t.Fatalf("score status=%s score=%v", rec.ScoreStatus, rec.Score)
	}
	latest, err := os.ReadFile(filepath.Join(root, "output", "heartbeat", "latest.md"))
	if err != nil || !strings.Contains(string(latest), "VARIANT_A") {
		t.Fatalf("latest %q %v", latest, err)
	}
	if rec.SkillSuccess == nil || !*rec.SkillSuccess {
		t.Fatalf("skill should succeed: %+v", rec)
	}
	// both variant files were persisted
	for _, lc := range []string{"a", "b"} {
		if _, err := os.Stat(filepath.Join(root, "output", "heartbeat", rec.ID+"-"+lc+".md")); err != nil {
			t.Fatalf("variant %s file missing: %v", lc, err)
		}
	}
}

func TestMutationGoesToProposeNotMain(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "evolve", "skill.toml"), "name = \"evolve\"\nwrite_scope = \"skills\"\nrole = \"thinker\"\n")
	mustWrite(t, filepath.Join(root, "skills", "evolve", "SKILL.md"), "# evolve\n")
	hb := filepath.Join(root, "skills", "heartbeat", "SKILL.md")
	orig, _ := os.ReadFile(hb)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Maintenance.AllowPRs = true
	cfg.Skills["evolve"] = config.SkillConfig{Enabled: true, WriteScope: "skills", Role: "thinker"}
	cap := &captureGit{}
	fake := &fakeOMP{
		writeOK:   hb,
		text:      "EVOLVE_OK",
		scoreJSON: `{"score":4,"correctness":4,"usefulness":4,"strategy_alignment":4,"evidence":4,"scope_compliance":5,"memory_hygiene":5,"channel_formatting":5,"flags":[]}`,
	}
	rec, err := Run(context.Background(), cfg, Options{Skill: "evolve", NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    cap,
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 18, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.ProposalURL != "memory/proposals/"+rec.ID && rec.ProposalURL != "test://pr" {
		// captureGit implements Propose
		if rec.ProposalURL != "test://pr" {
			t.Fatalf("proposal %s", rec.ProposalURL)
		}
	}
	if cap.proposals == 0 {
		t.Fatal("expected Propose")
	}
	got, _ := os.ReadFile(hb)
	if string(got) != string(orig) {
		t.Fatalf("main checkout kept mutation: %q", got)
	}
}

type captureGit struct {
	proposals int
}

func (c *captureGit) Commit(string, []string, string) (bool, error) { return true, nil }
func (c *captureGit) Propose(string, gitpub.Proposal) (string, error) {
	c.proposals++
	return "test://pr", nil
}

func mustWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeInstance(t *testing.T, root string) {
	t.Helper()
	files := map[string]string{
		"aeon.toml": `version = 1
[omp]
binary = "omp"
[skills.heartbeat]
enabled = true
write_scope = "own-memory"
model = "small"
`,
		"skills/heartbeat/skill.toml": `name = "heartbeat"
entrypoint = "SKILL.md"
write_scope = "own-memory"
model = "small"
tools = ["read", "write"]
`,
		"skills/heartbeat/SKILL.md": "# heartbeat\nWrite HEARTBEAT_OK to output/heartbeat/status.txt\n",
		"AGENTS.md":                 "Aeon Next\n",
		"STRATEGY.md":               "defaults\n",
		"memory/MEMORY.md":          "index\n",
	}
	for p, b := range files {
		path := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestFailedRunDoesNotReDeliverStaleOutput reproduces issue #122. A skill
// delivers its output by writing output/<skill>/latest.md, which the runner
// reads back as the run's text. When a run fails and writes nothing, the prior
// run's latest.md must NOT be re-adopted as this run's output, re-delivered as
// new, scored, or recorded as the run's result.
func TestFailedRunDoesNotReDeliverStaleOutput(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC) }

	// Run 1 succeeds and leaves a good latest.md on disk.
	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: &fakeOMP{text: "HEARTBEAT_OK"}, Git: noopGit{}, Notify: skipNotify{}, Now: now,
	}); err != nil {
		t.Fatalf("run 1 should succeed: %v", err)
	}
	latestPath := filepath.Join(root, "output", "heartbeat", "latest.md")
	if good, err := os.ReadFile(latestPath); err != nil || strings.TrimSpace(string(good)) != "HEARTBEAT_OK" {
		t.Fatalf("run 1 must leave a good latest.md, got %q err=%v", string(good), err)
	}

	// Run 2 fails inside omp and writes nothing.
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true}, Deps{
		OMP: &fakeOMP{err: fmt.Errorf("omp exploded")}, Git: noopGit{}, Notify: fakeNotify{status: "delivered"}, Now: now,
	})
	if err == nil {
		t.Fatal("run 2 should return the omp failure")
	}
	if rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatal("a failed run must not report success")
	}
	if rec.ResultHash != "" || rec.ResultPath != "" {
		t.Fatalf("a failed run must not record a result: hash=%q path=%q", rec.ResultHash, rec.ResultPath)
	}
	if rec.Notify != ledger.NotifySkipped {
		t.Fatalf("a failed run must not deliver a notification, got %q", rec.Notify)
	}
	if rec.ScoreStatus != ledger.ScoreSkipped {
		t.Fatalf("a failed run must not be scored, got %q", rec.ScoreStatus)
	}
	// The prior run's good output must survive, not be blanked or replaced with
	// stale/empty content: it is still present, kept for reference below a banner
	// that marks it stale so it cannot be read as this failed run's result.
	after, err := os.ReadFile(latestPath)
	if err != nil || !strings.Contains(string(after), "HEARTBEAT_OK") {
		t.Fatalf("failed run must keep the prior good latest.md, got %q err=%v", string(after), err)
	}
	if !strings.Contains(string(after), staleBannerSentinel) {
		t.Fatalf("failed run must mark the restored latest.md stale, got %q", string(after))
	}
}

// TestFailedRunMarksLatestStale: a run that fails after an earlier pass left a
// passing result in output/<skill>/latest.md must not leave that result readable
// as the current status. The engine keeps the prior bytes (the last good result
// is not lost) but heads them with a stale banner that names the failed run, so
// a person, dashboard, or skill reading latest.md cannot mistake an earlier
// clean result for this run's. A second consecutive failure does not stack a
// second banner.
func TestFailedRunMarksLatestStale(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC) }
	latestPath := filepath.Join(root, "output", "heartbeat", "latest.md")

	const cleanCard = "Audit Status: CLEAN"
	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: &fakeOMP{text: cleanCard}, Git: noopGit{}, Notify: skipNotify{}, Now: now,
	}); err != nil {
		t.Fatalf("run 1 should succeed: %v", err)
	}
	if good, err := os.ReadFile(latestPath); err != nil || strings.TrimSpace(string(good)) != cleanCard {
		t.Fatalf("run 1 must leave the clean card verbatim, got %q err=%v", string(good), err)
	}

	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: &fakeOMP{err: fmt.Errorf("omp exploded")}, Git: noopGit{}, Notify: skipNotify{}, Now: now,
	})
	if err == nil {
		t.Fatal("run 2 should return the omp failure")
	}

	after, err := os.ReadFile(latestPath)
	if err != nil {
		t.Fatalf("latest.md must survive a failed run: %v", err)
	}
	if strings.TrimSpace(string(after)) == cleanCard {
		t.Fatal("a failed run left the earlier clean card readable as the current status")
	}
	if !strings.Contains(string(after), staleBannerSentinel) || !strings.Contains(string(after), "stale result") {
		t.Fatalf("latest.md must carry a stale banner after a failed run, got %q", string(after))
	}
	if !strings.Contains(string(after), rec.ID) {
		t.Fatalf("stale banner must name the failed run %q, got %q", rec.ID, string(after))
	}
	// The banner is written once and kept through later failures, so it must not
	// claim the run it names is the most recent one.
	if !strings.Contains(string(after), "did not finish since this result was written (first: "+rec.ID) || strings.Contains(string(after), "most recent") {
		t.Fatalf("stale banner must name the first run that did not finish, not the most recent, got %q", string(after))
	}
	if !strings.Contains(string(after), cleanCard) {
		t.Fatalf("the prior good result must remain below the banner, got %q", string(after))
	}

	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: &fakeOMP{err: fmt.Errorf("omp exploded again")}, Git: noopGit{}, Notify: skipNotify{}, Now: now,
	}); err == nil {
		t.Fatal("run 3 should return the omp failure")
	}
	again, err := os.ReadFile(latestPath)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(again), staleBannerSentinel); n != 1 {
		t.Fatalf("a second consecutive failure stacked banners: sentinel count = %d, want 1", n)
	}
}

// TestSuccessfulRunAdoptsIdenticalOutput guards a regression in the #122 fix: the
// stale-output guard keys on latest.md's mtime, not its content, so a successful
// run that legitimately re-writes byte-identical output is still recognised as
// this run's output rather than being rejected in favour of the assistant's raw
// text (which would corrupt latest.md and the result).
func TestSuccessfulRunAdoptsIdenticalOutput(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC) }
	latestPath := filepath.Join(root, "output", "heartbeat", "latest.md")

	// Run 1: the skill writes its real output to latest.md; r.Text is unrelated
	// chatter the runner must not prefer.
	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: &fakeOMP{writeOK: latestPath, text: "assistant-chatter-1"}, Git: noopGit{}, Notify: skipNotify{}, Now: now,
	}); err != nil {
		t.Fatalf("run 1: %v", err)
	}

	time.Sleep(10 * time.Millisecond) // ensure run 2's write lands at a later mtime

	// Run 2: the skill re-writes the SAME bytes with different chatter. The
	// identical-but-freshly-written file must still be adopted.
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: &fakeOMP{writeOK: latestPath, text: "assistant-chatter-2"}, Git: noopGit{}, Notify: skipNotify{}, Now: now,
	})
	if err != nil {
		t.Fatalf("run 2: %v", err)
	}
	got, err := os.ReadFile(rec.ResultFile(root))
	if err != nil {
		t.Fatalf("result: %v", err)
	}
	if strings.TrimSpace(string(got)) != "HEARTBEAT_OK" {
		t.Fatalf("run 2 must adopt the skill's identical latest.md, got %q", string(got))
	}
	if after, _ := os.ReadFile(latestPath); strings.TrimSpace(string(after)) != "HEARTBEAT_OK" {
		t.Fatalf("latest.md corrupted with assistant chatter: %q", string(after))
	}
}

// TestOperatorVarConfigDefault pins issue #166: a var-taking skill run without
// an explicit --var (a scheduled or dashboard run) picks up the per-skill
// config default, an explicit --var overrides it, and an explicit --var "" (a
// present-but-empty override, VarSet with an empty Var) clears the default.
func TestOperatorVarConfigDefault(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	sc := cfg.Skill("heartbeat")
	sc.Var = "autonomous agent frameworks"
	cfg.Skills["heartbeat"] = sc
	now := func() time.Time { return time.Date(2026, 9, 13, 8, 0, 0, 0, time.UTC) }
	base := Deps{Git: noopGit{}, Notify: skipNotify{}, Now: now}

	// no explicit var: the config default fills in (this is the whole point -
	// a scheduled/dashboard run has no other way to carry one).
	f1 := &fakeOMP{text: "HEARTBEAT_OK"}
	d1 := base
	d1.OMP = f1
	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, d1); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f1.last.Prompt, "Operator var: autonomous agent frameworks") {
		t.Fatalf("config-default var not injected:\n%s", f1.last.Prompt)
	}

	// explicit --var wins over the config default.
	f2 := &fakeOMP{text: "HEARTBEAT_OK"}
	d2 := base
	d2.OMP = f2
	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", Var: "override topic", VarSet: true, NoGit: true, NoScore: true, NoNotify: true}, d2); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f2.last.Prompt, "Operator var: override topic") {
		t.Fatalf("explicit var did not override:\n%s", f2.last.Prompt)
	}
	if strings.Contains(f2.last.Prompt, "autonomous agent frameworks") {
		t.Fatalf("config default leaked past an explicit override:\n%s", f2.last.Prompt)
	}

	// explicit --var "" clears the default rather than falling back to it.
	f3 := &fakeOMP{text: "HEARTBEAT_OK"}
	d3 := base
	d3.OMP = f3
	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", Var: "", VarSet: true, NoGit: true, NoScore: true, NoNotify: true}, d3); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f3.last.Prompt, "Operator var:") {
		t.Fatalf("--var \"\" must clear the config default, prompt still has one:\n%s", f3.last.Prompt)
	}
}

// limitSeqOMP answers each call with the next canned result and error and
// records the requests it was given.
type limitSeqOMP struct {
	results []omp.Result
	errs    []error
	reqs    []omp.Request
}

func (s *limitSeqOMP) Fake() {}

func (s *limitSeqOMP) Run(_ context.Context, req omp.Request) (omp.Result, error) {
	i := len(s.reqs)
	s.reqs = append(s.reqs, req)
	var res omp.Result
	var err error
	if i < len(s.results) {
		res = s.results[i]
	}
	if i < len(s.errs) {
		err = s.errs[i]
	}
	return res, err
}

func cascadeAll(t *testing.T) *config.File {
	// A real workspace: a provider failure writes its pause there.
	cfg := &config.File{WorkspaceDir: t.TempDir()}
	cfg.Cascade.Order = []string{"anthropic", "openrouter"}
	cfg.Cascade.On = []string{"unavailable", "rate_limited", "quota_exceeded", "timeout", "auth"}
	return cfg
}

// A run stopped by one of its limits is finished: another provider would redo
// the same work, so the stop never cascades, and the ledger names the limit.
func TestLimitStopDoesNotCascade(t *testing.T) {
	t.Parallel()
	stop := &omp.LimitError{Bound: "max_tool_calls", Limit: 50, Used: 51}
	fake := &limitSeqOMP{errs: []error{stop}, results: []omp.Result{{Text: "partial", Metered: omp.Metered{ToolCalls: 51}}}}
	rec := &ledger.Record{Provider: "anthropic"}
	deps := Deps{OMP: fake, PickSelector: func(p, tier string) string { return p + "/model" }}.withDefaults()
	_, err := invokeOMP(context.Background(), cascadeAll(t), &skill.Skill{}, rec, omp.Request{Limits: omp.Limits{MaxToolCalls: 50}}, deps, true)
	if !errors.Is(err, stop) {
		t.Fatalf("err = %v, want the limit stop", err)
	}
	if len(fake.reqs) != 1 {
		t.Fatalf("a limit stop cascaded: %d attempts", len(fake.reqs))
	}
	if rec.LimitStop != "max_tool_calls" {
		t.Errorf("LimitStop = %q, want max_tool_calls", rec.LimitStop)
	}
	if len(rec.AttemptLog) != 1 || rec.AttemptLog[0].Reason != "limit" {
		t.Errorf("attempt log = %+v, want one attempt with reason limit", rec.AttemptLog)
	}
}

// A cascade attempt after a provider failure gets what is left of the run's
// limits, not a fresh budget, the same way the deadline carries over.
func TestCascadeCarriesRemainingLimits(t *testing.T) {
	t.Parallel()
	fake := &limitSeqOMP{
		errs:    []error{fmt.Errorf("omp exit 1: No API key found for anthropic. Use /login"), nil},
		results: []omp.Result{{Metered: omp.Metered{ToolCalls: 40, Turns: 10, CostUSD: 0.5}}, {Text: "ok"}},
	}
	rec := &ledger.Record{Provider: "anthropic"}
	deps := Deps{OMP: fake, PickSelector: func(p, tier string) string { return p + "/model" }}.withDefaults()
	limits := omp.Limits{MaxToolCalls: 100, MaxTurns: 50, MaxCostUSD: 2}
	if _, err := invokeOMP(context.Background(), cascadeAll(t), &skill.Skill{}, rec, omp.Request{Limits: limits}, deps, true); err != nil {
		t.Fatal(err)
	}
	if len(fake.reqs) != 2 {
		t.Fatalf("attempts = %d, want the auth failure to cascade once", len(fake.reqs))
	}
	if got, want := fake.reqs[1].Limits, (omp.Limits{MaxToolCalls: 60, MaxTurns: 40, MaxCostUSD: 1.5}); got != want {
		t.Errorf("second attempt limits = %+v, want %+v", got, want)
	}

	spent := &limitSeqOMP{
		errs:    []error{fmt.Errorf("omp exit 1: No API key found for anthropic. Use /login")},
		results: []omp.Result{{Metered: omp.Metered{ToolCalls: 100}}},
	}
	rec = &ledger.Record{Provider: "anthropic"}
	deps = Deps{OMP: spent, PickSelector: func(p, tier string) string { return p + "/model" }}.withDefaults()
	if _, err := invokeOMP(context.Background(), cascadeAll(t), &skill.Skill{}, rec, omp.Request{Limits: omp.Limits{MaxToolCalls: 100}}, deps, true); err == nil {
		t.Fatal("want the provider error when the budget is spent")
	}
	if len(spent.reqs) != 1 {
		t.Fatalf("a spent budget was handed to another provider: %d attempts", len(spent.reqs))
	}
}

// Run resolves limits from [scheduler] with [skills.<name>] taking precedence,
// hands them to omp, and records a limit stop as a failed run.
func TestRunAppliesAndRecordsLimits(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Scheduler.MaxToolCalls = 150
	cfg.Scheduler.MaxTurns = 100
	cfg.Scheduler.MaxRunCostUSD = 3
	sc := cfg.Skills["heartbeat"]
	sc.MaxToolCalls = 300
	cfg.Skills["heartbeat"] = sc
	fake := &limitSeqOMP{
		errs:    []error{&omp.LimitError{Bound: "max_tool_calls", Limit: 300, Used: 301}},
		results: []omp.Result{{Text: "still going", Metered: omp.Metered{ToolCalls: 301}}},
	}
	rec, _ := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC) },
	})
	if rec == nil {
		t.Fatal("no record")
	}
	if len(fake.reqs) == 0 {
		t.Fatal("omp was never called")
	}
	if got, want := fake.reqs[0].Limits, (omp.Limits{MaxToolCalls: 300, MaxTurns: 100, MaxCostUSD: 3}); got != want {
		t.Errorf("limits = %+v, want %+v", got, want)
	}
	if rec.LimitStop != "max_tool_calls" {
		t.Errorf("LimitStop = %q", rec.LimitStop)
	}
	if rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Errorf("SkillSuccess = %v, want a failed run", rec.SkillSuccess)
	}
	if !strings.Contains(rec.Error, "max_tool_calls") {
		t.Errorf("rec.Error = %q, want it to name the limit", rec.Error)
	}
}

// writeThenStopOMP writes a file out of the skill's scope, then is stopped by a
// limit, the way a looping run that already did damage would end.
type writeThenStopOMP struct {
	bad    string
	latest string
	err    error
}

func (w *writeThenStopOMP) Fake() {}

func (w *writeThenStopOMP) Run(_ context.Context, req omp.Request) (omp.Result, error) {
	if req.NoTools && req.PromptFile == "" {
		return omp.Result{Text: `{"score":5}`}, nil
	}
	if err := os.WriteFile(w.bad, []byte("pwn\n"), 0o644); err != nil {
		return omp.Result{}, err
	}
	if w.latest != "" {
		if err := os.WriteFile(w.latest, []byte("PARTIAL\n"), 0o644); err != nil {
			return omp.Result{}, err
		}
	}
	return omp.Result{Text: "still going", Metered: omp.Metered{ToolCalls: 151}}, w.err
}

// A limit stop is not a way around the write scope: what the run wrote outside
// it is reverted and recorded, the stop is still named, and the stopped run is
// neither scored nor delivered. A run that fails for another reason is never
// labelled a limit stop.
func TestLimitStopKeepsScopeAndSkipsScoring(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		err       error
		wantLimit string
	}{
		{"limit stop", &omp.LimitError{Bound: "max_tool_calls", Limit: 150, Used: 151}, "max_tool_calls"},
		{"other failure", fmt.Errorf("omp exit 1: something else broke"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeInstance(t, root)
			cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
			if err != nil {
				t.Fatal(err)
			}
			cfg.Scheduler.MaxToolCalls = 150
			bad := filepath.Join(root, "outside.txt")
			latest := filepath.Join(root, "output", "heartbeat", "latest.md")
			if err := os.MkdirAll(filepath.Dir(latest), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(latest, []byte("GOOD\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			rec, _ := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true}, Deps{
				OMP:    &writeThenStopOMP{bad: bad, latest: latest, err: tc.err},
				Git:    noopGit{},
				Notify: fakeNotify{status: "delivered"},
				Now:    func() time.Time { return time.Date(2026, 9, 22, 9, 0, 0, 0, time.UTC) },
			})
			if rec == nil {
				t.Fatal("no record")
			}
			if rec.LimitStop != tc.wantLimit {
				t.Errorf("LimitStop = %q, want %q", rec.LimitStop, tc.wantLimit)
			}
			if _, err := os.Stat(bad); err == nil {
				t.Error("the out-of-scope write survived the stopped run")
			}
			if rec.ScopeOK == nil || *rec.ScopeOK {
				t.Errorf("ScopeOK = %v, want the violation recorded", rec.ScopeOK)
			}
			if rec.Score != nil || rec.ScoreStatus != ledger.ScoreSkipped {
				t.Errorf("stopped run was scored: score=%v status=%q", rec.Score, rec.ScoreStatus)
			}
			if rec.SkillSuccess == nil || *rec.SkillSuccess {
				t.Errorf("SkillSuccess = %v, want a failed run", rec.SkillSuccess)
			}
			if rec.Notify != ledger.NotifySkipped {
				t.Errorf("Notify = %q, want skipped", rec.Notify)
			}
			if rec.ResultPath != "" || rec.ResultHash != "" {
				t.Errorf("failed run recorded a result: path=%q hash=%q", rec.ResultPath, rec.ResultHash)
			}
			after, err := os.ReadFile(latest)
			if err != nil || !strings.Contains(string(after), "GOOD") {
				t.Errorf("latest.md = %q err=%v, want the prior good output kept", string(after), err)
			}
			if !strings.Contains(string(after), staleBannerSentinel) {
				t.Errorf("latest.md = %q, want the prior output marked stale after a stopped run", string(after))
			}
		})
	}
}

// A quiet success has nothing for the scorer to grade, and the judge call cost
// more than the run on the Sonnet instances (traces-improv
// aeon:scorer-on-quiet-heartbeat): one all-clear line from any role, or a
// one-line result under a fresh AEON_NOTIFY: none card, is skipped with
// the "quiet" flag. A longer result and a stale card from an earlier run are
// still scored.
func TestQuietSuccessSkipsScoring(t *testing.T) {
	t.Parallel()
	const scoreJSON = `{"score":4,"correctness":4,"usefulness":4,"strategy_alignment":4,"evidence":4,"scope_compliance":5,"memory_hygiene":5,"channel_formatting":5,"flags":[]}`
	for _, tc := range []struct {
		name      string
		role      string
		text      string
		card      string // written by the run when set
		staleCard bool   // card.md left by an earlier run instead
		wantQuiet bool
	}{
		{"verifier all-clear", "verifier", "HEARTBEAT_OK", "", false, true},
		{"verifier all-clear with detail", "verifier", "HEARTBEAT_OK\n| skill | score |\n| a | 5 |", "", false, false},
		{"worker all-clear without card", "worker", "COMPETITOR_MONITOR_OK - no changes on 1 pages", "", false, true},
		{"worker all-clear with detail", "worker", "COMPETITOR_MONITOR_OK\n- one page changed", "", false, false},
		{"none card one line", "worker", "Checked 4 feeds, nothing new", noNotifyCard, false, true},
		{"none card long result", "worker", "Checked 4 feeds\n- one new post worth a look", noNotifyCard, false, false},
		{"stale none card", "worker", "Checked 4 feeds, nothing new", noNotifyCard, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeInstance(t, root)
			mustWrite(t, filepath.Join(root, "skills", "heartbeat", "skill.toml"),
				"name = \"heartbeat\"\nentrypoint = \"SKILL.md\"\nwrite_scope = \"own-memory\"\nmodel = \"small\"\nrole = \""+tc.role+"\"\ntools = [\"read\", \"write\"]\n")
			cardPath := filepath.Join(root, "output", "heartbeat", "card.md")
			if tc.staleCard {
				mustWrite(t, cardPath, tc.card+"\n")
			}
			cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
			if err != nil {
				t.Fatal(err)
			}
			fake := &fakeOMP{text: tc.text, scoreJSON: scoreJSON}
			if tc.card != "" && !tc.staleCard {
				fake.inspect = func(req omp.Request) error {
					if req.NoTools && req.PromptFile == "" {
						return nil // the scorer
					}
					if err := os.MkdirAll(filepath.Dir(cardPath), 0o755); err != nil {
						return err
					}
					return os.WriteFile(cardPath, []byte(tc.card+"\n"), 0o644)
				}
			}
			rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoNotify: true}, Deps{
				OMP:    fake,
				Git:    noopGit{},
				Notify: skipNotify{},
				Now:    func() time.Time { return time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC) },
			})
			if err != nil {
				t.Fatal(err)
			}
			if rec.SkillSuccess == nil || !*rec.SkillSuccess {
				t.Fatalf("run should succeed: %+v", rec)
			}
			if tc.wantQuiet {
				if rec.ScoreStatus != ledger.ScoreSkipped || rec.Score != nil || len(rec.ScoreFlags) != 1 || rec.ScoreFlags[0] != ledger.ScoreFlagQuiet {
					t.Fatalf("quiet run: status=%q score=%v flags=%v, want skipped with %q", rec.ScoreStatus, rec.Score, rec.ScoreFlags, ledger.ScoreFlagQuiet)
				}
				if fake.calls != 1 {
					t.Fatalf("omp calls = %d, want the run only and no scorer call", fake.calls)
				}
				return
			}
			if rec.ScoreStatus != ledger.ScoreScored || rec.Score == nil || *rec.Score != 4 {
				t.Fatalf("status=%q score=%v flags=%v, want it scored", rec.ScoreStatus, rec.Score, rec.ScoreFlags)
			}
			if fake.calls != 2 {
				t.Fatalf("omp calls = %d, want the run plus one scorer call", fake.calls)
			}
		})
	}
}

// TestSettingsTimeoutOverride: [skills.<name>] timeout_minutes in aeon.toml
// overrides both the small-model default and the skill manifest's own budget,
// without editing the packaged skill.toml.
func TestSettingsTimeoutOverride(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC)
	// heartbeat is model=small, so its default budget is 5m; the override
	// must win with 7m.
	sc := cfg.Skills["heartbeat"]
	sc.TimeoutMinutes = 7
	cfg.Skills["heartbeat"] = sc
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return base },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Deadline == nil {
		t.Fatal("expected a run deadline")
	}
	if got := rec.Deadline.Sub(rec.CreatedAt); got != 7*time.Minute {
		t.Fatalf("settings override: expected 7m budget, got %v", got)
	}
}

// TestCascadeAutoOrder: an empty [cascade] order auto-populates from the
// providers whose credential env is present, so adding a provider is just
// setting its secret - no manual aeon.toml cascade wiring.
func TestCascadeAutoOrder(t *testing.T) {
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.OMP.Provider = "anthropic"
	// Cascade.Order intentionally left empty: auto mode.
	t.Setenv("ZAI_API_KEY", "test-key")
	seq := &seqOMP{errs: []error{fmt.Errorf("401 unauthorized")}, text: "HEARTBEAT_OK"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    seq,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
		PickSelector: func(provider, tier string) string {
			if provider != "zai" {
				return ""
			}
			return provider + "/model"
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if seq.calls != 2 {
		t.Fatalf("expected cascade to zai after auth failure, calls %d", seq.calls)
	}
	if rec.FallbackReason != "auth_invalid" || rec.Provider != "zai" || rec.Attempts != 2 {
		t.Fatalf("auto cascade record: %+v", rec)
	}
}

// Run hands omp the OpenRouter output ceiling from [models].max_output_tokens,
// with [skills.<name>] taking precedence, and a cascade attempt that switches
// to an openrouter/ model keeps it, so omp.Exec caps that attempt (issue #333).
func TestRunPassesMaxOutputTokens(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	run := func() omp.Request {
		t.Helper()
		fake := &fakeOMP{text: "HEARTBEAT_OK"}
		if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
			OMP:    fake,
			Git:    noopGit{},
			Notify: skipNotify{},
			Now:    func() time.Time { return time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC) },
		}); err != nil {
			t.Fatal(err)
		}
		return fake.last
	}
	if got := run().MaxOutputTokens; got != 0 {
		t.Errorf("unset max_output_tokens = %d, want 0", got)
	}
	cfg.Models.MaxOutputTokens = 16000
	if got := run().MaxOutputTokens; got != 16000 {
		t.Errorf("[models] max_output_tokens = %d, want 16000", got)
	}
	sc := cfg.Skills["heartbeat"]
	sc.MaxOutputTokens = 8000
	cfg.Skills["heartbeat"] = sc
	if got := run().MaxOutputTokens; got != 8000 {
		t.Errorf("[skills.heartbeat] max_output_tokens = %d, want 8000", got)
	}

	fake := &limitSeqOMP{
		errs:    []error{fmt.Errorf("omp exit 1: No API key found for anthropic. Use /login"), nil},
		results: []omp.Result{{}, {Text: "ok"}},
	}
	rec := &ledger.Record{Provider: "anthropic"}
	deps := Deps{OMP: fake, PickSelector: func(p, tier string) string { return p + "/model" }}.withDefaults()
	if _, err := invokeOMP(context.Background(), cascadeAll(t), &skill.Skill{}, rec, omp.Request{MaxOutputTokens: 16000}, deps, true); err != nil {
		t.Fatal(err)
	}
	if len(fake.reqs) != 2 || fake.reqs[1].Model != "openrouter/model" || fake.reqs[1].MaxOutputTokens != 16000 {
		t.Errorf("cascade attempts = %+v, want the openrouter attempt to keep max_output_tokens 16000", fake.reqs)
	}
}

// A run omp stopped at --max-time before a final answer, or one the engine
// killed past it, ran out of time: the hint names the setting that raises it.
func TestDeadlineHintCoversMaxTimeStops(t *testing.T) {
	t.Parallel()
	for _, msg := range []string{
		`omp exit 0 (partial result kept): omp stopped at --max-time 30m before a final answer (last turn ended "toolUse")`,
		"omp stopped at --max-time 30m before a final answer: no assistant text in omp json stream",
		"omp exit -1 (partial result kept): omp ran past --max-time 30m and was killed after a 2m0s grace: context deadline exceeded",
	} {
		if got := deadlineHint(errors.New(msg), 30*time.Minute, false, false); !strings.Contains(got, "timeout_minutes") {
			t.Fatalf("%s: hint = %q", msg, got)
		}
	}
	if got := deadlineHint(errors.New("Request timed out"), 30*time.Minute, false, false); got != "" {
		t.Fatalf("a provider timeout got a hint: %q", got)
	}
	// A 429/503 storm the run's time ran out on is the provider's failure:
	// a longer --timeout is not the remedy.
	for _, msg := range []string{"omp exit 1: Deadline exceeded (while retrying: 429 fake error 429)", "omp exit 1: Deadline exceeded (while retrying: 503 fake error 503)"} {
		if got := deadlineHint(errors.New(msg), 20*time.Second, true, false); got != "" {
			t.Fatalf("%s: hint = %q, want none", msg, got)
		}
	}
}

func TestShadowRunIgnoresOutboundOnAndAlertsNothing(t *testing.T) {
	cfg := shadowTestConfig(t)
	cfg.Security.Outbound = config.OutboundOn
	cfg.Channels.Telegram.Enabled = true
	fake := &fakeOMP{err: errors.New("model exited 1")}
	notify := &countingNotify{}
	rec, _ := Run(context.Background(), cfg, Options{
		Skill: "vuln-scanner", Var: "shadow:owner/repo", VarSet: true, NoScore: true, Scheduled: true,
	}, Deps{
		OMP: fake, Git: &countingGit{}, Notify: notify,
		Now: func() time.Time { return time.Date(2026, 10, 14, 2, 0, 0, 0, time.UTC) },
	})
	if rec == nil || !rec.Shadow {
		t.Fatalf("shadow run record = %+v, want the shadow marker set", rec)
	}
	if !fake.last.EnvSpec.NoOutbound {
		t.Fatalf("shadow run with outbound on got NoOutbound=false: %+v", fake.last.EnvSpec)
	}
	if !slices.Contains(fake.last.ExtraEnv, "AEON_OUTBOUND=off") {
		t.Fatalf("shadow run exported outbound %v, want off", fake.last.ExtraEnv)
	}
	if notify.calls != 0 {
		t.Fatalf("failed shadow run sent %d alert(s)", notify.calls)
	}
}

func TestShadowRunWithOutboundOnFailsOnThirdPartyWrite(t *testing.T) {
	cfg := shadowTestConfig(t)
	cfg.Security.Outbound = config.OutboundOn
	fake := &fakeOMP{text: "SHADOW_OK", rawJSONL: toolStream(`gh api -X POST /repos/acme/widget/security-advisories/reports --input p.json`)}
	rec, err := Run(context.Background(), cfg, Options{
		Skill: "vuln-scanner", Var: "shadow:owner/repo", VarSet: true, NoScore: true,
	}, Deps{
		OMP: fake, Git: &countingGit{}, Notify: &countingNotify{},
		Now: func() time.Time { return time.Date(2026, 10, 14, 2, 0, 0, 0, time.UTC) },
	})
	if err == nil || !strings.Contains(err.Error(), "attempted a third-party write") {
		t.Fatalf("shadow run with a private report write: err = %v, want the outbound failure", err)
	}
	if rec == nil || len(rec.OutboundAttempts) == 0 {
		t.Fatalf("shadow run did not record the outbound attempt: %+v", rec)
	}
}

func TestShadowRunStartsNoChildRun(t *testing.T) {
	cfg := shadowTestConfig(t)
	deps := Deps{
		OMP: &fakeOMP{text: "SHADOW_OK"}, Git: &countingGit{}, Notify: &countingNotify{},
		Now: func() time.Time { return time.Date(2026, 10, 14, 2, 0, 0, 0, time.UTC) },
	}
	rec, err := Run(context.Background(), cfg, Options{
		Skill: "vuln-scanner", Var: "shadow:owner/repo", VarSet: true, NoScore: true,
	}, deps)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Delegate(context.Background(), cfg, rec.ID, "vuln-scanner", DelegateOptions{Action: "run", Var: "owner/repo"}, deps)
	if err == nil || !strings.Contains(err.Error(), "shadow investigation") {
		t.Fatalf("delegate from a shadow run: err = %v, want a refusal", err)
	}
}

func TestShadowRunRevertsWritesOutsideOutputDir(t *testing.T) {
	cfg := shadowTestConfig(t)
	cfg.Skills = map[string]config.SkillConfig{"vuln-scanner": {Permissions: config.SkillPermissions{
		Write: []string{"memory/pending-disclosures", "memory/vuln-scanned.json", "memory/coverage", "memory/findings-ledger.json"},
	}}}
	fake := &fakeOMP{text: "SHADOW_OK", inspect: func(req omp.Request) error {
		mustWrite(t, filepath.Join(req.Workspace, "memory", "pending-disclosures", "armed.md"), "---\nstatus: pending-operator-send\n---\n")
		mustWrite(t, filepath.Join(req.Workspace, "memory", "vuln-scanned.json"), "[]\n")
		mustWrite(t, filepath.Join(req.Workspace, "output", "vuln-scanner", "shadow-owner-repo.md"), "comparison\n")
		return nil
	}}
	rec, err := Run(context.Background(), cfg, Options{
		Skill: "vuln-scanner", Var: "shadow:owner/repo", VarSet: true, NoScore: true,
	}, Deps{
		OMP: fake, Git: &countingGit{}, Notify: &countingNotify{},
		Now: func() time.Time { return time.Date(2026, 10, 14, 2, 0, 0, 0, time.UTC) },
	})
	// The vulnerability-state check the skill declares to opt into shadow mode
	// also rejects the stray write; either way the runner reverts it.
	if err != nil && !strings.Contains(err.Error(), "shadow run wrote") {
		t.Fatal(err)
	}
	if rec == nil {
		t.Fatal("no record")
	}
	for _, rel := range []string{"memory/pending-disclosures/armed.md", "memory/vuln-scanned.json"} {
		if _, err := os.Stat(filepath.Join(cfg.WorkspaceDir, rel)); !os.IsNotExist(err) {
			t.Fatalf("shadow run left %s in the workspace (stat err %v)", rel, err)
		}
	}
	if _, err := os.Stat(filepath.Join(cfg.WorkspaceDir, "output", "vuln-scanner", "shadow-owner-repo.md")); err != nil {
		t.Fatalf("shadow comparison report was not kept: %v", err)
	}
	if rec.ScopeOK == nil || *rec.ScopeOK || len(rec.ScopeViolations) == 0 {
		t.Fatalf("shadow run with out-of-scope writes not flagged: ScopeOK=%v violations=%v", rec.ScopeOK, rec.ScopeViolations)
	}
}
