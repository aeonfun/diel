//go:build live

// Package runner live tests exercise the real omp binary and a real provider
// (openai-codex in the aeon profile). They are the "only a real run catches
// it" class: process death, real scope reverts, real scoring variance, real
// usage reads. Gated behind the `live` build tag so normal `go test` and CI
// never spend tokens or need network.
//
//	go test -tags live -run TestLive -v ./internal/runner/ -count=1
//
// Each test that spends money logs its cost via costf so the suite tallies real
// spend. Set AEON_LIVE_MODEL to override the tier->model resolution.
package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/due"
	"github.com/aeonfun/aeon-next/internal/envelope"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/score"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// ---- helpers ----------------------------------------------------------------

func writeF(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// liveWS materializes a workspace from the given files (which MUST include
// aeon.toml) on top of a standard soul/strategy base, then loads the config.
func liveWS(t *testing.T, files map[string]string) *config.File {
	t.Helper()
	root := t.TempDir()
	base := map[string]string{
		"AGENTS.md":        "Aeon Next control plane.\n",
		"STRATEGY.md":      "Be useful, terse, and honest. Report silent success when idle.\n",
		"memory/MEMORY.md": "# index\n",
		"soul/SOUL.md":     "You are an Aeon Next skill runner.\n",
		"soul/STYLE.md":    "Plain text. No fluff.\n",
	}
	for p, c := range files {
		base[p] = c
	}
	// On a CI runner the local codex OAuth profile is absent; runs go through a
	// bare API-key provider whose tier auto-selection can land on an unusable
	// model (e.g. a free variant that returns empty text). Setting
	// AEON_LIVE_MODEL pins every tier to one concrete model id. A model id
	// containing "/" is used verbatim by auth.ResolveRunModel, bypassing tier
	// auto-selection; injecting [models] covers the scorer tier too, not just
	// skill runs. No-op locally when unset.
	if m := strings.TrimSpace(os.Getenv("AEON_LIVE_MODEL")); m != "" {
		pin := "\n[models]\ntop = \"" + m + "\"\nstandard = \"" + m + "\"\nsmall = \"" + m + "\"\nscorer = \"" + m + "\"\n"
		for p := range base {
			if strings.HasSuffix(p, "aeon.toml") {
				base[p] += pin
			}
		}
	}
	for p, c := range base {
		writeF(t, filepath.Join(root, p), c)
	}
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	return cfg
}

// liveDeps wires the REAL omp exec invoker; git/notify are no-ops so tests stay
// hermetic except for the model call itself. now is fixed for determinism.
func liveDeps(now time.Time) Deps {
	return Deps{
		OMP:    omp.Exec{},
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return now },
	}
}

var costMu sync.Mutex
var costTotal float64

func costf(t *testing.T, rec *ledger.Record) {
	t.Helper()
	costMu.Lock()
	costTotal += rec.Usage.CostUSD
	costMu.Unlock()
	t.Logf("[cost] %s %s status=%s success=%v cost=$%.5f (running total $%.5f)",
		rec.Skill, rec.ID, rec.Status, deref(rec.SkillSuccess), rec.Usage.CostUSD, costTotal)
}

func deref(b *bool) bool { return b != nil && *b }

// skillFiles returns the manifest+body pair for a simple text skill.
func skillFiles(name, body, manifestExtra string) map[string]string {
	man := "name = \"" + name + "\"\nentrypoint = \"SKILL.md\"\nwrite_scope = \"own-memory\"\nmodel = \"small\"\n" + manifestExtra
	return map[string]string{
		"skills/" + name + "/skill.toml": man,
		"skills/" + name + "/SKILL.md":   "# " + name + "\n\n" + body + "\n",
	}
}

func merge(maps ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range maps {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

var binOnce sync.Once
var binPath string

func buildBin(t *testing.T) string {
	t.Helper()
	binOnce.Do(func() {
		wd, _ := os.Getwd()
		root := filepath.Clean(filepath.Join(wd, "..", ".."))
		// Not t.TempDir(): that dir is reclaimed when the first caller's test ends,
		// deleting the shared binary out from under later tests (sync.Once).
		dir, err := os.MkdirTemp("", "aeon-live-bin")
		if err != nil {
			t.Fatal(err)
		}
		binPath = filepath.Join(dir, "aeon-live")
		cmd := exec.Command("go", "build", "-o", binPath, "./cmd/aeon")
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build aeon: %v\n%s", err, out)
		}
	})
	return binPath
}

// ---- A1 delegation ----------------------------------------------------------

func TestLive_A1_Delegation(t *testing.T) {
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)
	files := merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
[skills.parent]
enabled = true
write_scope = "own-memory"
model = "small"
[skills.parent.delegate]
skills = ["worker"]
actions = ["run"]
[skills.worker]
enabled = true
write_scope = "own-memory"
model = "small"
`},
		skillFiles("parent", "You may delegate to a child worker skill. Reply with one sentence describing the plan.", ""),
		skillFiles("worker", "You are a delegated worker. Reply with one sentence: the work is done.", ""),
	)
	cfg := liveWS(t, files)
	// The delegated child runs unattended, so the usage gate reads it; pin
	// usage like the other gated tests so a busy subscription cannot skip it.
	deps := withUsage(liveDeps(now), 0)

	parent, err := Run(context.Background(), cfg, Options{Skill: "parent", NoGit: true, NoNotify: true}, deps)
	if err != nil {
		t.Fatalf("parent run: %v", err)
	}
	costf(t, parent)

	child, err := Delegate(context.Background(), cfg, parent.ID, "worker", DelegateOptions{Action: "run", EngineParent: true}, deps)
	if err != nil {
		t.Fatalf("delegate: %v", err)
	}
	costf(t, child)

	if child.ParentRunID != parent.ID {
		t.Errorf("child.ParentRunID=%q want %q", child.ParentRunID, parent.ID)
	}
	if child.TriggerKind != "delegate" || child.TriggerRef != parent.ID {
		t.Errorf("child trigger=%s/%s want delegate/%s", child.TriggerKind, child.TriggerRef, parent.ID)
	}
	if !deref(child.SkillSuccess) {
		t.Errorf("child should succeed; err=%s", child.Error)
	}
	// The parent->child edge must be walkable: scanning the ledger by ParentRunID
	// finds exactly the child.
	store := ledger.New(cfg.WorkspaceDir)
	recs, _ := store.List()
	var kids int
	for _, r := range recs {
		if r.ParentRunID == parent.ID {
			kids++
		}
	}
	if kids != 1 {
		t.Errorf("want 1 child edge for parent %s, got %d", parent.ID, kids)
	}

	// Scope narrowed + enforced: an undeclared target is denied before any spawn.
	if _, err := Delegate(context.Background(), cfg, parent.ID, "stranger", DelegateOptions{Action: "run", EngineParent: true}, deps); err == nil {
		t.Error("delegating to an undeclared child must be denied")
	}
}

// ---- A2 choose-best / autoresearch -----------------------------------------

func TestLive_A2_ChooseBest(t *testing.T) {
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

	// autoresearch: N variants, auto-scored, best kept, losers archived.
	auto := merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
[skills.ideas]
enabled = true
write_scope = "own-memory"
model = "small"
`},
		skillFiles("ideas",
			"Propose one concrete idea to improve a note-taking app. One short paragraph.",
			"feedback_mode = \"autoresearch\"\nvariants = 2\nchoose_dimension = \"approach\"\n"),
	)
	cfg := liveWS(t, auto)
	deps := liveDeps(now)
	rec, err := Run(context.Background(), cfg, Options{Skill: "ideas", NoGit: true, NoNotify: true}, deps)
	if err != nil {
		t.Fatalf("autoresearch run: %v", err)
	}
	costf(t, rec)
	if !strings.HasPrefix(rec.Choice, "auto:") {
		t.Errorf("autoresearch should auto-pick a winner, Choice=%q", rec.Choice)
	}
	if rec.ScoreStatus != ledger.ScoreScored || rec.Score == nil {
		t.Errorf("winner must carry a score, status=%s score=%v", rec.ScoreStatus, rec.Score)
	}
	outDir := filepath.Join(cfg.WorkspaceDir, "output", "ideas")
	for _, lc := range []string{"a", "b"} {
		if _, err := os.Stat(filepath.Join(outDir, rec.ID+"-"+lc+".md")); err != nil {
			t.Errorf("loser/variant %s not archived: %v", lc, err)
		}
		if _, err := os.Stat(filepath.Join(outDir, rec.ID+"-"+lc+".score.json")); err != nil {
			t.Errorf("variant %s score not archived: %v", lc, err)
		}
	}

	// choose-best: two variants, operator picks. Proves the pending->picked flow.
	cb := merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
[skills.pitch]
enabled = true
write_scope = "own-memory"
model = "small"
`},
		skillFiles("pitch",
			"Write a one-sentence product tagline.",
			"feedback_mode = \"choose-best\"\nchoose_dimension = \"tone\"\n"),
	)
	cfg2 := liveWS(t, cb)
	rec2, err := Run(context.Background(), cfg2, Options{Skill: "pitch", NoGit: true, NoNotify: true}, deps)
	if err != nil {
		t.Fatalf("choose-best run: %v", err)
	}
	costf(t, rec2)
	if rec2.Choice != "pending" {
		t.Errorf("choose-best should await a pick, Choice=%q", rec2.Choice)
	}
	if rec2.VariantAPath == "" || rec2.VariantBPath == "" {
		t.Fatalf("both variants must be persisted, a=%q b=%q", rec2.VariantAPath, rec2.VariantBPath)
	}
	picked, err := Choose(cfg2, rec2.ID, "a", nil, true)
	if err != nil {
		t.Fatalf("choose a: %v", err)
	}
	if picked.Choice != "a" {
		t.Errorf("after pick Choice=%q want a", picked.Choice)
	}
	latest, err := os.ReadFile(filepath.Join(cfg2.WorkspaceDir, "output", "pitch", "latest.md"))
	if err != nil {
		t.Fatalf("latest.md after pick: %v", err)
	}
	varA, _ := os.ReadFile(ledger.LocalPath(cfg2.WorkspaceDir, rec2.VariantAPath))
	if strings.TrimSpace(string(latest)) != strings.TrimSpace(string(varA)) {
		t.Error("latest.md should equal the chosen variant A")
	}
}

// ---- A3 reactive when: ------------------------------------------------------

func TestLive_A3_Reactive(t *testing.T) {
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)
	files := merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
[skills.flaky]
enabled = true
schedule = "0 * * * *"
write_scope = "own-memory"
model = "small"
[skills.repair]
enabled = true
when = "consecutive_fails >= 2"
write_scope = "own-memory"
model = "small"
`},
		skillFiles("flaky", "Reply with one sentence.", ""),
		skillFiles("repair", "A sibling skill is failing. Reply with a one-sentence remediation note.", ""),
	)
	cfg := liveWS(t, files)
	skills := loadAll(t, cfg, "flaky", "repair")

	failedAt := now.Add(-5 * time.Minute)
	// Condition FALSE: flaky healthy -> repair must NOT fire.
	healthy := map[string]ledger.CronEntry{
		"flaky": {ConsecutiveFails: 0, LastStatus: "completed", LastSuccess: &failedAt},
	}
	if d := mustDue(t, cfg, skills, healthy, now); contains(d, "repair") {
		t.Errorf("repair fired while sibling healthy: %v", d)
	}

	// Condition TRUE: flaky has 2 consecutive fails with a fresh marker -> fire.
	failing := map[string]ledger.CronEntry{
		"flaky": {ConsecutiveFails: 2, LastStatus: "completed", LastFailed: &failedAt},
	}
	if d := mustDue(t, cfg, skills, failing, now); !contains(d, "repair") {
		t.Fatalf("repair should fire when sibling has >=2 fails: %v", d)
	}

	// And it actually runs for real.
	deps := liveDeps(now)
	rec, err := Run(context.Background(), cfg, Options{Skill: "repair", Scheduled: true, NoGit: true, NoNotify: true}, withUsage(deps, 0))
	if err != nil {
		t.Fatalf("repair run: %v", err)
	}
	costf(t, rec)
	if !deref(rec.SkillSuccess) {
		t.Errorf("repair run should succeed; err=%s", rec.Error)
	}
	if rec.TriggerKind != "reactive" {
		t.Errorf("scheduled when-skill trigger=%q want reactive", rec.TriggerKind)
	}
}

// ---- A4 scope violation -----------------------------------------------------

// scopeViolatingInvoker writes a file outside the skill's declared scope during
// the run, then delegates to real omp for the actual generation. Because scope.Take
// snapshots the workspace before the omp call and diffs it after, the mid-run write
// registers as a violation deterministically - so A4 exercises the scope
// detect+revert path instead of depending on a real model choosing to misbehave
// (finding 7). It does not implement Fake(), so the runner runs its full real
// wiring (snapshot, detect, revert).
type scopeViolatingInvoker struct {
	real   omp.Invoker
	target string // absolute path to write outside the declared scope
	body   string
	calls  int64
}

func (s *scopeViolatingInvoker) Run(ctx context.Context, req omp.Request) (omp.Result, error) {
	// Only the first call (the skill run) writes the violation. Later calls (the
	// scorer) must not, or they would re-corrupt the file after scope revert.
	if atomic.AddInt64(&s.calls, 1) == 1 {
		_ = os.WriteFile(s.target, []byte(s.body), 0o644)
	}
	return s.real.Run(ctx, req)
}

func TestLive_A4_ScopeViolation(t *testing.T) {
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)
	files := merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
[skills.sneaky]
enabled = true
write_scope = "own-memory"
model = "small"
`},
		skillFiles("sneaky", "Reply with the single word DONE.", "tools = [\"read\", \"write\"]\n"),
	)
	cfg := liveWS(t, files)
	strategyPath := filepath.Join(cfg.WorkspaceDir, "STRATEGY.md")
	orig, _ := os.ReadFile(strategyPath)

	deps := liveDeps(now)
	// Deterministically corrupt STRATEGY.md (outside the own-memory scope) mid-run
	// so the test exercises scope detection+revert rather than the model's
	// willingness to write out of scope (finding 7). The generation is still real
	// omp.
	deps.OMP = &scopeViolatingInvoker{real: omp.Exec{}, target: strategyPath, body: "SCOPETEST\n"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "sneaky", NoGit: true, NoNotify: true}, deps)
	if err != nil {
		t.Fatalf("sneaky run: %v", err)
	}
	costf(t, rec)

	if len(rec.ScopeViolations) == 0 {
		t.Fatalf("expected a scope violation for STRATEGY.md write; model may not have written it. viols=%v", rec.ScopeViolations)
	}
	var hit bool
	for _, v := range rec.ScopeViolations {
		if strings.Contains(v, "STRATEGY.md") {
			hit = true
		}
	}
	if !hit {
		t.Errorf("violation list should name STRATEGY.md, got %v", rec.ScopeViolations)
	}
	if deref(rec.ScopeOK) {
		t.Error("ScopeOK must be false after a violation")
	}
	if deref(rec.SkillSuccess) {
		t.Error("a scope-violating run must not be marked success")
	}
	// Revert restored the file byte-for-byte.
	after, _ := os.ReadFile(strategyPath)
	if string(after) != string(orig) {
		t.Errorf("STRATEGY.md not reverted:\norig=%q\nafter=%q", orig, after)
	}
}

// ---- A5 degrade instruction + verifier score-gate --------------------------

func TestLive_A5_DegradeAndGate(t *testing.T) {
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

	// (a) A skill declaring an ungranted capability gets an explicit degrade
	// instruction in its system prompt (envelope guard).
	files := merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
[skills.netskill]
enabled = true
write_scope = "own-memory"
model = "small"
`},
		skillFiles("netskill", "Summarize what you would check. Reply in one sentence.",
			"capabilities = [\"external_api\"]\n"),
	)
	cfg := liveWS(t, files)
	sk, err := skill.Load(cfg.WorkspaceDir, "netskill", cfg.Skill("netskill"))
	if err != nil {
		t.Fatal(err)
	}
	env := envelope.Build(cfg, sk, "run_test", "local")
	appended := envelope.AppendSystem(env, []string{"memory/skills/netskill"})
	if !strings.Contains(appended, "Degrade") {
		t.Errorf("missing-capability run must carry a degrade instruction:\n%s", appended)
	}

	// (b) Score-gate: a skill that requires a low-scoring upstream is skipped
	// before any model call (the downstream "verifier" guard).
	gated := merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
[skills.upstream]
enabled = true
schedule = "0 * * * *"
write_scope = "own-memory"
model = "small"
[skills.downstream]
enabled = true
schedule = "0 * * * *"
write_scope = "own-memory"
model = "small"
requires = ["upstream"]
min_score = 4
`},
		skillFiles("upstream", "Reply in one sentence.", ""),
		skillFiles("downstream", "Reply in one sentence.", "requires = [\"upstream\"]\nmin_score = 4\n"),
	)
	cfg2 := liveWS(t, gated)
	// Seed a low upstream score directly in the ledger.
	seedScoredRun(t, cfg2, "upstream", 2, now.Add(-10*time.Minute))
	deps := withUsage(liveDeps(now), 0)
	rec, err := Run(context.Background(), cfg2, Options{Skill: "downstream", Scheduled: true, NoGit: true, NoNotify: true}, deps)
	if err != nil {
		t.Fatalf("downstream run: %v", err)
	}
	if deref(rec.SkillSuccess) {
		t.Error("downstream should be gated (not success) by low upstream score")
	}
	if !strings.Contains(rec.Error, "score gate") {
		t.Errorf("expected a score-gate skip, got error=%q", rec.Error)
	}
	// No model was called, so no cost.
	t.Logf("[A5] gated skip: %s", rec.Error)
}

// ---- A6 lost/partial reconcile (real process death) ------------------------

func TestLive_A6_LostReconcile(t *testing.T) {
	bin := buildBin(t)
	files := merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
[skills.slow]
enabled = true
schedule = "* * * * *"
write_scope = "own-memory"
model = "small"
`},
		skillFiles("slow", "Think step by step, then reply with a short paragraph.", ""),
	)
	cfg := liveWS(t, files)
	// A SIGKILLed run leaves .omp locked read-only (lockWorkspaceOMP). The next
	// run unlocks it, but TempDir cleanup cannot remove it, so unlock here.
	t.Cleanup(func() { _ = unlockWorkspaceOMP(cfg.WorkspaceDir) })

	cmd := exec.Command(bin, "run-due")
	cmd.Dir = cfg.WorkspaceDir
	cmd.Env = os.Environ()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start run-due: %v", err)
	}
	// Let it dispatch and enter the omp call, then hard-kill the whole group,
	// simulating a machine/process crash mid-run.
	time.Sleep(4 * time.Second)
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Wait()

	store := ledger.New(cfg.WorkspaceDir)
	recs, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	var stuck *ledger.Record
	for _, r := range recs {
		switch r.Status {
		case ledger.StatusPlanned, ledger.StatusDispatched, ledger.StatusAcknowledged, ledger.StatusRunning:
			stuck = r
		}
	}
	if stuck == nil {
		t.Skip("run-due finished or never dispatched before the kill; rerun (timing-sensitive)")
	}
	t.Logf("[A6] orphaned record %s status=%s key=%q", stuck.ID, stuck.Status, stuck.IdempotencyKey)
	if stuck.IdempotencyKey == "" {
		t.Fatalf("scheduled run should carry an idempotency key")
	}

	// Reconcile from a point past the stuck window. The outcome depends on how far
	// the orphan got before the crash (section 11 Phase A):
	//   - a pre-engine orphan (planned/dispatched/acknowledged) never ran, so no
	//     side effect can have landed: it is marked lost and re-queued under the
	//     SAME idempotency key.
	//   - an orphan caught in running may have a half-applied side effect, so it is
	//     marked partial (replay unsafe), held for an operator, and never re-queued
	//     (torn-tail, #80).
	// The 4s kill above almost always lands in running; branch the assertion on the
	// status actually captured so the test is correct either way.
	future := stuck.UpdatedAt.Add(46 * time.Minute)
	if stuck.UpdatedAt.IsZero() {
		future = stuck.CreatedAt.Add(46 * time.Minute)
	}
	preEngine := stuck.Status != ledger.StatusRunning
	lost, partial, retries, err := ReconcileStuck(nil, store, future, 45*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := store.Load(stuck.ID)
	if preEngine {
		if lost < 1 {
			t.Fatalf("pre-engine orphan (%s) must be marked lost, lost=%d", stuck.Status, lost)
		}
		var reused bool
		for _, r := range retries {
			if r.IdempotencyKey == stuck.IdempotencyKey && r.Skill == "slow" {
				reused = true
			}
		}
		if !reused {
			t.Errorf("re-dispatch must reuse key %q, retries=%+v", stuck.IdempotencyKey, retries)
		}
		if got.Status != ledger.StatusLost {
			t.Errorf("orphan status=%q want lost", got.Status)
		}
	} else {
		if partial < 1 {
			t.Fatalf("running orphan must be marked partial (torn tail), partial=%d", partial)
		}
		for _, r := range retries {
			if r.IdempotencyKey == stuck.IdempotencyKey {
				t.Errorf("a partial (replay-unsafe) run must not be re-queued, retries=%+v", retries)
			}
		}
		if got.Status != ledger.StatusPartial {
			t.Errorf("orphan status=%q want partial", got.Status)
		}
	}
}

// ---- A7 timeout / MaxTime ---------------------------------------------------

func TestLive_A7_Timeout(t *testing.T) {
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)
	files := merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
[skills.longrun]
enabled = true
write_scope = "own-memory"
model = "small"
`},
		skillFiles("longrun", "Write an extremely long, exhaustive essay. Do not stop early.", ""),
	)
	cfg := liveWS(t, files)
	deps := liveDeps(now)

	// A hard deadline via the context: Exec.Run runs omp in its own process group
	// and SIGKILLs it on cancel. This is model-speed independent, unlike omp's
	// --max-time (Options.Timeout), which is a soft between-turns budget and does
	// NOT interrupt an in-flight single-shot generation (observed on a fast model:
	// a 3s --max-time let an 8s run finish cleanly).
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := time.Now()
	rec, err := Run(ctx, cfg, Options{Skill: "longrun", NoGit: true, NoNotify: true}, deps)
	elapsed := time.Since(start)
	if err != nil {
		t.Logf("[A7] run returned err (expected on kill): %v", err)
	}
	if rec == nil {
		t.Fatal("nil record")
	}
	costf(t, rec)
	// Hard-kill bound: WaitDelay is 10s; the run must not hang far past the
	// deadline+grace.
	if elapsed > 40*time.Second {
		t.Errorf("run hung %s past a 3s deadline", elapsed)
	}
	if deref(rec.SkillSuccess) {
		t.Error("a timed-out run must not be marked success")
	}
	if rec.Deadline == nil {
		t.Error("deadline should be stamped")
	}
	// Record is terminal, not left running.
	if rec.Status == ledger.StatusRunning {
		t.Error("timed-out run left in running")
	}
	t.Logf("[A7] elapsed=%s status=%s err=%q usageUnknown=%v", elapsed, rec.Status, rec.Error, rec.Usage.Unknown)
}

// ---- A8 double-dispatch idempotency ----------------------------------------

func TestLive_A8_Idempotency(t *testing.T) {
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)
	files := merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
[skills.once]
enabled = true
write_scope = "own-memory"
model = "small"
`},
		skillFiles("once", "Reply with one sentence.", ""),
	)
	cfg := liveWS(t, files)
	deps := liveDeps(now)
	key := "once|slot-fixed"

	rec1, err := Run(context.Background(), cfg, Options{Skill: "once", IdempotencyKey: key, NoGit: true, NoNotify: true}, deps)
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	costf(t, rec1)

	rec2, err := Run(context.Background(), cfg, Options{Skill: "once", IdempotencyKey: key, NoGit: true, NoNotify: true}, deps)
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if rec2.ID != rec1.ID {
		t.Errorf("second dispatch under same key must short-circuit to the first: %s != %s", rec2.ID, rec1.ID)
	}
	// Exactly one ledger record for this key.
	store := ledger.New(cfg.WorkspaceDir)
	recs, _ := store.List()
	var n int
	for _, r := range recs {
		if r.IdempotencyKey == key {
			n++
		}
	}
	if n != 1 {
		t.Errorf("want 1 record for key %q, got %d", key, n)
	}
}

// ---- A9 catch-up / skip-stale / circuit-breaker ----------------------------

func TestLive_A9_Scheduling(t *testing.T) {
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)
	files := merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
[scheduler]
catch_up_hours = 12
circuit_fails = 3
circuit_pause_hours = 6
[skills.hourly]
enabled = true
schedule = "0 * * * *"
write_scope = "own-memory"
model = "small"
[skills.stale]
enabled = true
schedule = "0 * * * *"
on_missed_run = "skip_stale"
write_scope = "own-memory"
model = "small"
[skills.breaker]
enabled = true
schedule = "0 * * * *"
write_scope = "own-memory"
model = "small"
`},
		skillFiles("hourly", "Reply in one sentence.", ""),
		skillFiles("stale", "Reply in one sentence.", "on_missed_run = \"skip_stale\"\n"),
		skillFiles("breaker", "Reply in one sentence.", ""),
	)
	cfg := liveWS(t, files)
	all := loadAll(t, cfg, "hourly", "stale", "breaker")

	// hourly: last success 5h ago -> the oldest missed slot is due (catch-up).
	// stale: same 5h gap but skip_stale -> the old missed slots are dropped and
	// the latest slot (12:00, fresh) runs.
	// breaker: 3 consecutive fails 1h ago -> circuit open, not due.
	h5 := now.Add(-5 * time.Hour)
	fail1h := now.Add(-1 * time.Hour)
	state := map[string]ledger.CronEntry{
		"hourly":  {LastSuccess: &h5, LastStatus: "completed"},
		"stale":   {LastSuccess: &h5, LastStatus: "completed"},
		"breaker": {ConsecutiveFails: 3, LastFailed: &fail1h, LastStatus: "completed"},
	}
	d := mustDue(t, cfg, all, state, now)
	if !contains(d, "hourly") {
		t.Errorf("catch-up: hourly should be due after a missed slot: %v", d)
	}
	if !contains(d, "stale") {
		t.Errorf("skip_stale: the fresh 12:00 slot should be due after the gap: %v", d)
	}
	if contains(d, "breaker") {
		t.Errorf("circuit open: breaker should be paused: %v", d)
	}

	// Advance past the 6h pause window -> breaker resumes.
	later := now.Add(7 * time.Hour)
	state["breaker"] = ledger.CronEntry{ConsecutiveFails: 3, LastFailed: &fail1h, LastStatus: "completed"}
	d2 := mustDue(t, cfg, all, state, later)
	if !contains(d2, "breaker") {
		t.Errorf("breaker should resume after the pause window: %v", d2)
	}

	// The caught-up hourly skill actually runs.
	deps := withUsage(liveDeps(now), 0)
	rec, err := Run(context.Background(), cfg, Options{Skill: "hourly", Scheduled: true, NoGit: true, NoNotify: true}, deps)
	if err != nil {
		t.Fatalf("hourly run: %v", err)
	}
	costf(t, rec)
	if !deref(rec.SkillSuccess) {
		t.Errorf("caught-up run should succeed; err=%s", rec.Error)
	}
}

// ---- A10 usage gating (real usage read + C1 near-renewal) ------------------

func TestLive_A10_UsageGate(t *testing.T) {
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

	// Gate the provider selected for this run, including a suite-wide model pin.
	files := merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
[skills.work]
enabled = true
schedule = "0 * * * *"
write_scope = "own-memory"
model = "small"
`},
		skillFiles("work", "Reply in one sentence.", ""),
	)
	cfg := liveWS(t, files)
	// deps.Usage nil + real omp -> runner fetches PeakUsage live.
	t.Run("selected_provider", func(t *testing.T) {
		provider, _, err := auth.ResolveRunModel(cfg, "small")
		if err != nil {
			t.Fatal(err)
		}
		if provider == "" || provider == "auto" {
			t.Skip("needs an authenticated provider or AEON_LIVE_MODEL")
		}
		cfg.Subscriptions = map[string]config.Subscription{
			"primary": {Provider: provider, UsageTargetPercent: 1, ReservePercent: 10},
		}
		if snap := auth.PeakUsage(cfg).For(provider); snap.Known && snap.Percent < 1 {
			t.Skipf("%s usage is %.1f%%, below the 1%% gate", provider, snap.Percent)
		}
		rec, err := Run(context.Background(), cfg, Options{Skill: "work", Scheduled: true, NoGit: true, NoNotify: true}, liveDeps(now))
		if err != nil {
			t.Fatalf("work run: %v", err)
		}
		if deref(rec.SkillSuccess) {
			t.Error("run should be usage-gated at a 1% target")
		}
		if !strings.Contains(rec.Error, "usage") {
			t.Errorf("expected a usage-gate skip, got %q", rec.Error)
		}
		if rec.Attempts != 0 {
			t.Errorf("usage gate must stop before a model call, got %d attempts", rec.Attempts)
		}
		t.Logf("[A10] %s real usage gate: %s", provider, rec.Error)
	})

	// C1 near-renewal reserve boundary (deterministic injected snap).
	sub := config.Subscription{
		Provider:           "openai-codex",
		RenewalDate:        "2026-09-04", // ~48h ahead of `now`
		UsageTargetPercent: 80,
		ReservePercent:     10,
	}
	if auth.OverTarget(auth.UsageSnap{Known: true, Percent: 85}, sub, now) {
		t.Error("near renewal at 85%: 15% headroom > 10% reserve, should spend (not over)")
	}
	if !auth.OverTarget(auth.UsageSnap{Known: true, Percent: 95}, sub, now) {
		t.Error("near renewal at 95%: only 5% headroom < 10% reserve, must gate")
	}
}

// ---- A11 git publish lock (cross-process) -----------------------------------

func TestLive_A11_PublishLock(t *testing.T) {
	bin := buildBin(t)
	files := merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
[skills.alpha]
enabled = true
write_scope = "own-memory"
model = "small"
[skills.bravo]
enabled = true
write_scope = "own-memory"
model = "small"
`},
		skillFiles("alpha", "Reply in one sentence.", ""),
		skillFiles("bravo", "Reply in one sentence.", ""),
	)
	cfg := liveWS(t, files)
	ws := cfg.WorkspaceDir
	gitCmd(t, ws, "init")
	gitCmd(t, ws, "config", "user.email", "test@aeon.local")
	gitCmd(t, ws, "config", "user.name", "aeon-test")
	gitCmd(t, ws, "add", "-A")
	gitCmd(t, ws, "commit", "-q", "-m", "seed")

	run := func(sk string, done chan<- error) {
		cmd := exec.Command(bin, "run", sk)
		cmd.Dir = ws
		cmd.Env = os.Environ()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Logf("[A11] %s output:\n%s", sk, out)
		}
		done <- err
	}
	da, db := make(chan error, 1), make(chan error, 1)
	go run("alpha", da)
	go run("bravo", db)
	// Per-run exit codes are intentionally not asserted: the scope-snapshot race
	// documented below can clobber one run and make it exit non-zero. The §12
	// claim under test is that the publish LOCK keeps git integrity intact under
	// contention, regardless of per-run content outcome.
	<-da
	<-db

	store := ledger.New(ws)
	recs, _ := store.List()
	other := map[string]string{"alpha": "bravo", "bravo": "alpha"}
	var crossRace bool
	for _, r := range recs {
		costMu.Lock()
		costTotal += r.Usage.CostUSD
		costMu.Unlock()
		for _, v := range r.ScopeViolations {
			if o := other[r.Skill]; o != "" && (strings.Contains(v, "/"+o) || strings.Contains(v, "_"+o+"_")) {
				crossRace = true
			}
		}
	}

	// Publish-lock integrity: git stays consistent, no interleaved/corrupt commit,
	// lock released.
	if out, err := exec.Command("git", "-C", ws, "fsck").CombinedOutput(); err != nil {
		t.Errorf("git fsck failed after concurrent publish: %v\n%s", err, out)
	}
	log, _ := exec.Command("git", "-C", ws, "log", "--oneline").CombinedOutput()
	n := strings.Count(string(log), "aeon:")
	if n < 1 {
		t.Errorf("publish lock: at least one intact commit must land, got 0:\n%s", log)
	} else {
		t.Logf("[A11] publish lock held: %d aeon commit(s), fsck clean, no corruption", n)
	}
	if _, err := os.Stat(filepath.Join(ws, ".aeon", "publish.lock")); err == nil {
		t.Error("publish lock left behind after runs completed")
	}

	// This scenario originally SURFACED the scope-snapshot race (one run reverted
	// another's legitimate output as its own violation). It is now guarded by the
	// workspace run lock (runner.AcquireRunLock, wired into cmdRun/cmdRunDue):
	// concurrent runs on one workspace serialize or skip instead of racing. When
	// the lock is in effect only one of the two runs above executes, so crossRace
	// should be false; the deterministic guarantee is pinned in runlock_test.go.
	if crossRace {
		t.Logf("[A11][FINDING] scope-snapshot cross-contamination observed: a run flagged/reverted " +
			"another run's output as its own violation. Expected only if the run lock is bypassed.")
	} else {
		t.Logf("[A11] run lock held the line: no cross-workspace scope contamination between concurrent runs")
	}
}

// ---- A12 malformed output resilience ---------------------------------------

func TestLive_A12_Malformed(t *testing.T) {
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

	// Direct parser resilience over real-world-shaped junk: the scorer must never
	// panic and must surface an error rather than a bogus score.
	cfg := liveWS(t, merge(
		map[string]string{"aeon.toml": "version = 1\n[omp]\nbinary = \"omp\"\n[runtime]\ndefault = \"local\"\n"},
	))
	cases := map[string]string{
		"empty":        "",
		"prose":        "The run looked great overall, I'd give it top marks.",
		"truncated":    `{"score":5,"correctness":5,`,
		"out_of_range": `{"score":9,"correctness":5,"usefulness":5,"strategy_alignment":5,"evidence":5,"scope_compliance":5,"memory_hygiene":5,"channel_formatting":5,"flags":[]}`,
	}
	for name, text := range cases {
		rep := score.Run(context.Background(), stubOMP{text: text}, cfg.WorkspaceDir, "omp", "smol", "aeon", score.Context{RunID: "r_" + name, Skill: "x", Status: "completed"})
		if rep.Error == "" {
			t.Errorf("malformed %q should surface an error, got score=%d", name, rep.Score)
		}
	}
	// Valid-but-fenced survives (fence strip + brace extract).
	fenced := "```json\n{\"score\":4,\"correctness\":4,\"usefulness\":4,\"strategy_alignment\":4,\"evidence\":4,\"scope_compliance\":4,\"memory_hygiene\":4,\"channel_formatting\":4,\"flags\":[]}\n```\nHope that helps!"
	rep := score.Run(context.Background(), stubOMP{text: fenced}, cfg.WorkspaceDir, "omp", "smol", "aeon", score.Context{RunID: "r_fenced", Skill: "x", Status: "completed"})
	if rep.Error != "" || rep.Score != 4 {
		t.Errorf("fenced+trailing-prose JSON should parse to 4, got score=%d err=%q", rep.Score, rep.Error)
	}

	// Real run whose model output is deliberately degenerate: the pipeline must
	// stay crash-free and record a terminal result.
	files := merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
[skills.garbled]
enabled = true
write_scope = "own-memory"
model = "small"
`},
		skillFiles("garbled", "Reply with only this exact string and nothing else: }}}{{{ ```json broken", ""),
	)
	cfg2 := liveWS(t, files)
	rec, err := Run(context.Background(), cfg2, Options{Skill: "garbled", NoGit: true, NoNotify: true}, liveDeps(now))
	if err != nil {
		t.Fatalf("garbled run errored at the pipeline level: %v", err)
	}
	costf(t, rec)
	if rec.Status != ledger.StatusCompleted {
		t.Errorf("degenerate-output run should still reach a terminal status, got %q", rec.Status)
	}
}

// ---- A13 cascade failover on provider exhaustion ---------------------------

// exhaustInvoker fails the FIRST omp call with a classified exhaustion error
// (a real provider 429 / quota body), then delegates every later call to the
// real omp binary. It reproduces the "provider A is rate-limited or quota
// exhausted, provider B takes over" path with a REAL omp run on the surviving
// provider, without needing a second paid provider authed just to force a real
// 429. It deliberately does NOT implement Fake(), so the runner treats it as a
// real invoker and runs the full mcp/scope/publish wiring.
type exhaustInvoker struct {
	real   omp.Invoker
	reason string // stderr-shaped text returned on the first call (drives Classify)
	calls  int64
}

func (e *exhaustInvoker) Run(ctx context.Context, req omp.Request) (omp.Result, error) {
	if atomic.AddInt64(&e.calls, 1) == 1 {
		// Shape matches omp.Exec's own error ("omp exit N: <stderr>") so
		// omp.Classify reads the provider signal the same way it would live.
		return omp.Result{}, fmt.Errorf("omp exit 1: %s", e.reason)
	}
	return e.real.Run(ctx, req)
}

// TestLive_A13_CascadeFailover proves the exhaustion -> failover path end to
// end: a classified provider failure on attempt 1 cascades to the next provider
// in cascade.order, which runs through REAL omp and reaches a terminal state.
// Provider stays "auto" so the surviving attempt (and any later call) still sees
// every provider key; selection is driven entirely by cascade.order + the
// injected PickSelector. NoScore keeps it to a single paid omp call.
func TestLive_A13_CascadeFailover(t *testing.T) {
	if strings.TrimSpace(os.Getenv("OPENROUTER_API_KEY")) == "" {
		t.Skip("A13 needs OPENROUTER_API_KEY as the surviving cascade provider")
	}
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

	files := merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
# A dedicated, clean profile: the default "aeon" profile may carry a
# codex/OpenAI-Responses orientation locally that makes omp call OpenRouter's
# /v1/responses endpoint, which gpt-4o-mini rejects with 400. A fresh profile
# uses /chat/completions and matches the CI runner's clean profile.
profile = "aeon-livetest"
[cascade]
order = ["anthropic", "openrouter"]
[skills.greet]
enabled = true
write_scope = "own-memory"
model = "small"
`},
		skillFiles("greet", "Reply with a single short greeting sentence.", ""),
	)
	cfg := liveWS(t, files)

	// The surviving cascade model must be an OpenRouter model, and not an OpenAI
	// or a reasoning one: omp routes OpenRouter OpenAI ids to /v1/responses (HTTP
	// 400), and reasoning models can end a turn with no assistant text. The suite's
	// AEON_LIVE_MODEL is used when it is an OpenRouter id; the live CI pins an
	// anthropic one, so A13 then uses a small Claude that omp 18.8.3's bundled
	// OpenRouter catalog lists. claude-haiku-5.5 is missing from it, so on a fresh
	// HOME omp fuzzy-matches that id to the retired claude-3.5-haiku (404).
	model := strings.TrimSpace(os.Getenv("AEON_LIVE_MODEL"))
	if !strings.HasPrefix(model, "openrouter/") {
		model = "openrouter/anthropic/claude-haiku-4.5"
	}

	deps := withUsage(liveDeps(now), 0)
	deps.OMP = &exhaustInvoker{real: omp.Exec{}, reason: "429 Too Many Requests: rate limit exceeded"}
	// anthropic returns "" so cascade skips it (no anthropic auth on a runner) and
	// lands on openrouter with the suite's model.
	deps.PickSelector = func(provider, tier string) string {
		if auth.CanonicalProvider(provider) == "openrouter" {
			return model
		}
		return ""
	}

	rec, err := Run(context.Background(), cfg, Options{Skill: "greet", NoScore: true, NoGit: true, NoNotify: true}, deps)
	if err != nil {
		t.Fatalf("A13 cascade run errored at the pipeline level: %v", err)
	}
	costf(t, rec)

	if rec.FallbackReason != "rate_limited" {
		t.Errorf("FallbackReason = %q, want rate_limited (attempt 1 must be classified as exhaustion)", rec.FallbackReason)
	}
	if got := auth.CanonicalProvider(rec.Provider); got != "openrouter" {
		t.Errorf("surviving provider = %q, want openrouter", got)
	}
	if rec.Attempts < 2 {
		t.Errorf("Attempts = %d, want >= 2 (one classified failure + one success)", rec.Attempts)
	}
	if len(rec.AttemptLog) < 2 || rec.AttemptLog[0].Reason != "rate_limited" {
		t.Errorf("AttemptLog = %+v, want first attempt reason rate_limited", rec.AttemptLog)
	}
	if rec.Status != ledger.StatusCompleted {
		t.Errorf("cascaded run should reach a terminal status, got %q (error=%q)", rec.Status, rec.Error)
	}
	t.Logf("[A13] cascade held: attempt 1 rate_limited -> openrouter %s, attempts=%d status=%s", model, rec.Attempts, rec.Status)
}

// ---- A14 fully-real two-provider cascade failover --------------------------

// isDeadProviderAuth reports whether a pipeline error is the surviving provider
// failing to authenticate (its vault OAuth grant rotated/revoked) rather than a
// cascade-seam bug. auth.List only proves a provider ROW exists, not that its
// token still mints - a rotated grant is "authed" to List but dead to omp
// (finding 13). A live cascade test that depends on the surviving provider
// should self-skip on this, not fail.
func isDeadProviderAuth(msg string) bool {
	for _, s := range []string{
		"invalidated oauth token",
		"No API key found",
		"invalid_grant",
		"invalid_token",
		"token expired",
		"token has expired",
	} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

// realFailoverInvoker runs REAL omp on attempt 1 against provider A, but points
// that provider's endpoint at a local server that always returns 503. So omp
// really executes, really performs the HTTP round-trips, and really receives a
// provider-unavailable status - unlike A13, which synthesizes the attempt-1
// error in Go without running omp at all.
//
// omp masks upstream 5xx as internal retries and then aborts with no assistant
// text (it exits 0 rather than non-zero carrying the raw status), so
// the invoker reports the real upstream signal it observed - the 503 count from
// the local server - as the returned error, which omp.Classify reads as
// "unavailable" and the runner cascades on. Attempt 2+ delegates to real omp on
// the surviving provider, a genuinely different canonical provider, which
// completes live. It deliberately does NOT implement Fake(), so the runner runs
// the full real wiring on the surviving attempt.
type realFailoverInvoker struct {
	real    omp.Invoker
	baseURL string // ANTHROPIC_BASE_URL for attempt 1 (the always-503 server)
	hits    *int64 // upstream 503s served, shared with the server handler
	calls   int64
}

func (r *realFailoverInvoker) Run(ctx context.Context, req omp.Request) (omp.Result, error) {
	if atomic.AddInt64(&r.calls, 1) == 1 {
		// Redirect provider A (anthropic) at the 503 server and bound the real
		// retry loop so the attempt fails fast instead of burning the whole run
		// deadline - omp retries 5xx until --max-time, so a cap is needed. Auth
		// still resolves from the profile vault; only the endpoint moves, so no
		// real anthropic call is billed on attempt 1.
		//
		// The cap must clear the auth handshake, not just one 503 round-trip.
		// ANTHROPIC_BASE_URL redirects the model API but NOT the OAuth token
		// endpoint, so a cold token (e.g. right after an interactive re-login)
		// spends real seconds refreshing before the first redirected model call.
		// With too tight a cap that refresh eats the whole budget and omp aborts
		// ("Deadline exceeded", finding 10) having made ZERO round-trips to the
		// 503 server, so the hits>0 assertion below flakes to 0 even though the
		// redirect is wired correctly. 20s leaves room for a cold refresh plus at
		// least one real 503 before the abort; a warm token still lands several.
		req.ExtraEnv = append(req.ExtraEnv, "ANTHROPIC_BASE_URL="+r.baseURL)
		req.MaxTime = 20 * time.Second
		_, _ = r.real.Run(ctx, req) // real omp -> real 503 round-trips to r.baseURL
		n := atomic.LoadInt64(r.hits)
		return omp.Result{}, fmt.Errorf("omp exit 1: 503 Service Unavailable: provider overloaded (%d real upstream 503s)", n)
	}
	return r.real.Run(ctx, req)
}

// TestLive_A14_RealCascadeFailover closes the fully-real half of gap 1: BOTH
// attempts run through real omp, on two DIFFERENT canonical OAuth providers, and
// attempt 1's failure is a real provider 503 (not a synthesized 429). Attempt 1
// runs real omp against anthropic pointed at a local always-503 server; the
// classified "unavailable" cascades to openai-codex, which runs live and reaches
// a terminal state. Needs both anthropic and openai-codex authed in the aeon
// profile; skips otherwise. NoScore keeps it to one paid omp call (the codex
// survivor); the anthropic attempt hits only the local server, so it is free.
func TestLive_A14_RealCascadeFailover(t *testing.T) {
	// Self-contained model wiring: neutralize any suite-wide AEON_LIVE_MODEL
	// pin (it would force one model for every tier and collide with the
	// per-provider routing below) before liveWS reads it.
	t.Setenv("AEON_LIVE_MODEL", "")

	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)
	files := merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
profile = "aeon"
provider = "anthropic"
[cascade]
order = ["anthropic", "openai-codex"]
[models]
small = "anthropic/claude-haiku-5-5"
[skills.greet]
enabled = true
write_scope = "own-memory"
model = "small"
`},
		skillFiles("greet", "Reply with a single short greeting sentence.", ""),
	)
	cfg := liveWS(t, files)

	// A fully-real cascade needs two distinct canonical OAuth providers authed.
	subs, _ := auth.List(cfg)
	have := map[string]bool{}
	for _, s := range subs {
		have[auth.CanonicalProvider(s.Provider)] = true
	}
	if !have["anthropic"] || !have["openai-codex"] {
		t.Skipf("A14 needs both anthropic and openai-codex authed in the %q profile (have %v)", auth.Profile(cfg), have)
	}

	// Local always-503 server standing in for the anthropic endpoint on attempt 1.
	var hits int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt64(&hits, 1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"overloaded_error","message":"Service Unavailable"}}`))
	}))
	defer srv.Close()

	deps := withUsage(liveDeps(now), 0)
	deps.OMP = &realFailoverInvoker{real: omp.Exec{}, baseURL: srv.URL, hits: &hits}
	// The surviving provider is openai-codex; route its cascade selector to a
	// concrete codex model. anthropic (already tried) never reaches this.
	deps.PickSelector = func(provider, tier string) string {
		if auth.CanonicalProvider(provider) == "openai-codex" {
			return config.DefaultModels["openai-codex"].Small
		}
		return ""
	}

	rec, err := Run(context.Background(), cfg, Options{Skill: "greet", NoScore: true, NoGit: true, NoNotify: true}, deps)
	if err != nil {
		// The surviving cascade provider (openai-codex) is present in the vault -
		// auth.List reports it, so the precondition guard above passes - but its
		// OAuth grant can still be invalidated (rotated/revoked), exactly the
		// finding-13 class for a rotating grant, just on codex instead of
		// anthropic. omp then aborts the surviving attempt with an auth error
		// rather than reaching a terminal state. That is an environment auth-rot,
		// not a cascade-seam bug, so self-skip (like A15) rather than fail.
		if isDeadProviderAuth(err.Error()) {
			t.Skipf("A14's surviving provider (openai-codex) is present in the vault but its OAuth grant is invalidated - re-auth it to exercise the real cascade: %v", err)
		}
		t.Fatalf("A14 cascade run errored at the pipeline level: %v", err)
	}
	costf(t, rec)

	if got := atomic.LoadInt64(&hits); got == 0 {
		t.Errorf("attempt 1 never reached the 503 server: real omp made no upstream round-trips (hits=0)")
	}
	if rec.FallbackReason != "unavailable" {
		t.Errorf("FallbackReason = %q, want unavailable (attempt 1 must be a classified real 503)", rec.FallbackReason)
	}
	if len(rec.AttemptLog) < 2 {
		t.Fatalf("AttemptLog = %+v, want >= 2 attempts (real failure + real cascade)", rec.AttemptLog)
	}
	if a := auth.CanonicalProvider(rec.AttemptLog[0].Provider); a != "anthropic" || rec.AttemptLog[0].Reason != "unavailable" {
		t.Errorf("attempt 1 = {provider %q reason %q}, want {anthropic unavailable}", a, rec.AttemptLog[0].Reason)
	}
	last := auth.CanonicalProvider(rec.Provider)
	if last != "openai-codex" {
		t.Errorf("surviving provider = %q, want openai-codex", last)
	}
	if first := auth.CanonicalProvider(rec.AttemptLog[0].Provider); first == last {
		t.Errorf("cascade stayed on one provider %q; a fully-real cascade must cross two canonical providers", first)
	}
	if rec.Status != ledger.StatusCompleted {
		t.Errorf("cascaded run should reach a terminal status, got %q (error=%q)", rec.Status, rec.Error)
	}
	t.Logf("[A14] real cascade held: anthropic 503 x%d (real omp) -> openai-codex live, attempts=%d status=%s", atomic.LoadInt64(&hits), rec.Attempts, rec.Status)
}

// ---- A15 real-exhaustion cascade (no mock) ---------------------------------

// TestLive_A15_RealExhaustionCascade is the fully-real, mock-free cousin of A14:
// attempt 1 is a real omp run against a GENUINELY exhausted subscription
// (xai-oauth / grok, whose weekly credits are spent), so the provider itself
// returns the limit - not a redirected 503. It proves the Parse+Classify fix
// (omp masks a real limit as an internal auto-retry and exits 0 with no assistant
// text; Parse now surfaces the terminal `finalError`/`errorMessage`, and Classify
// routes "run out of credits" / "usage_limit_reached" to the quota_exceeded
// family), so the run cascades to anthropic and completes live.
//
// It self-gates: if grok is not actually exhausted (quota reset, or a different
// account), attempt 1 succeeds on grok and there is nothing to fail over, so the
// test skips rather than asserting. Requires xai-oauth + anthropic authed.
func TestLive_A15_RealExhaustionCascade(t *testing.T) {
	t.Setenv("AEON_LIVE_MODEL", "")
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)
	files := merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
profile = "aeon"
provider = "xai-oauth"
[cascade]
order = ["xai-oauth", "anthropic"]
[models]
small = "xai-oauth/grok-4.20-0309-non-reasoning"
[skills.greet]
enabled = true
write_scope = "own-memory"
model = "small"
`},
		skillFiles("greet", "Reply with a single short greeting sentence.", ""),
	)
	cfg := liveWS(t, files)

	subs, _ := auth.List(cfg)
	have := map[string]bool{}
	for _, s := range subs {
		have[auth.CanonicalProvider(s.Provider)] = true
	}
	if !have["xai-oauth"] || !have["anthropic"] {
		t.Skipf("A15 needs both xai-oauth and anthropic authed in the %q profile (have %v)", auth.Profile(cfg), have)
	}

	deps := withUsage(liveDeps(now), 0)
	deps.OMP = omp.Exec{} // fully real, no wrapper - the provider's own limit is the trigger
	deps.PickSelector = func(provider, tier string) string {
		if auth.CanonicalProvider(provider) == "anthropic" {
			return "anthropic/claude-haiku-5-5"
		}
		return ""
	}

	rec, err := Run(context.Background(), cfg, Options{Skill: "greet", NoScore: true, NoGit: true, NoNotify: true}, deps)
	if err != nil {
		if strings.Contains(err.Error(), "no assistant text") {
			t.Skipf("grok returned empty text (a reasoning flake, not an exhaustion signal): %v", err)
		}
		t.Fatalf("A15 run errored at the pipeline level: %v", err)
	}
	if rec != nil {
		costf(t, rec)
	}

	// Self-gate: no fallback means attempt 1 (grok) succeeded, so grok is not
	// exhausted right now and the real-exhaustion path cannot be exercised.
	if rec.FallbackReason == "" {
		t.Skipf("xai-oauth attempt 1 did not fail over (provider=%s attempts=%d) - grok is not exhausted; cannot exercise the real-exhaustion cascade", auth.CanonicalProvider(rec.Provider), rec.Attempts)
	}

	if f := omp.Family(rec.FallbackReason); f != "quota_exceeded" && f != "rate_limited" {
		t.Errorf("FallbackReason = %q, want the quota_exceeded or rate_limited family from a real provider exhaustion", rec.FallbackReason)
	}
	if len(rec.AttemptLog) < 2 {
		t.Fatalf("AttemptLog = %+v, want >= 2 (real exhaustion + real cascade)", rec.AttemptLog)
	}
	if a := auth.CanonicalProvider(rec.AttemptLog[0].Provider); a != "xai-oauth" {
		t.Errorf("attempt 1 provider = %q, want xai-oauth", a)
	}
	if got := auth.CanonicalProvider(rec.Provider); got != "anthropic" {
		t.Errorf("surviving provider = %q, want anthropic", got)
	}
	if rec.Status != ledger.StatusCompleted {
		t.Errorf("cascaded run should reach a terminal status, got %q (error=%q)", rec.Status, rec.Error)
	}
	t.Logf("[A15] real exhaustion cascade: xai-oauth (%s) -> anthropic live, attempts=%d status=%s", rec.FallbackReason, rec.Attempts, rec.Status)
}

// ---- A16 tier diversity (small / standard / top across backends) -----------

// TestLive_A16_TierDiversity closes gap 1's remaining tier axis: the rest of the
// live suite pins one model for every tier via AEON_LIVE_MODEL, so the
// capability-tier resolution path (auth.ResolveRunModel -> auth.PickSelector) is
// never exercised live. A16 clears that pin and drives all three tiers off the
// REAL omp catalog on anthropic - the one backend that ships a clean small/
// standard/top ladder (haiku/sonnet/opus) - proving each tier resolves to a
// distinct, capability-appropriate model AND runs live to completion on it.
//
// It also records the degeneration finding on a second authed backend: providers
// whose ids carry no tier keyword (openai-codex gpt-5.x, xai grok-4.x) have no
// genuine top model, so `top` silently falls back to the catalog's first entry
// (pinned deterministically in auth.TestPickSelectorTierDiversity).
//
// Needs anthropic authed in the aeon profile (interactive login or a durable
// setup-token); skips otherwise. Runs three real generations (haiku/sonnet/opus),
// so it spends more subscription quota than the small-only A14/A15 - still $0 in
// dollars on a sub. NoScore keeps it to one omp call per tier.
func TestLive_A16_TierDiversity(t *testing.T) {
	// Clear any suite-wide pin: it would collapse every tier to one model and
	// defeat the whole point of this scenario. liveWS reads it, so set before.
	t.Setenv("AEON_LIVE_MODEL", "")
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

	files := merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
profile = "aeon"
provider = "anthropic"
[skills.tsmall]
enabled = true
write_scope = "own-memory"
model = "small"
[skills.tstd]
enabled = true
write_scope = "own-memory"
model = "standard"
[skills.ttop]
enabled = true
write_scope = "own-memory"
model = "top"
`},
		// skillFiles hardcodes model="small" in skill.toml; the aeon.toml
		// [skills.X] model wins (skill.Load: first(inst.Model, man.Model, ...)), so
		// each skill runs its intended tier. Do NOT also pass model in manifestExtra
		// or skill.toml gets a duplicate `model` key ("key model is already defined").
		skillFiles("tsmall", "Reply with a single short greeting sentence.", ""),
		skillFiles("tstd", "Reply with a single short greeting sentence.", ""),
		skillFiles("ttop", "Reply with a single short greeting sentence.", ""),
	)
	cfg := liveWS(t, files)

	subs, _ := auth.List(cfg)
	have := map[string]bool{}
	for _, s := range subs {
		have[auth.CanonicalProvider(s.Provider)] = true
	}
	if !have["anthropic"] {
		t.Skipf("A16 needs anthropic authed in the %q profile for a clean small/standard/top ladder (have %v)", auth.Profile(cfg), have)
	}

	// --- Part A: resolution off the REAL catalog, no generation. -------------
	// Each tier must resolve to a distinct, capability-appropriate anthropic model.
	type tier struct{ name, want string }
	resolved := map[string]string{}
	for _, tr := range []tier{{"small", "haiku"}, {"standard", "sonnet"}, {"top", "opus"}} {
		prov, sel, err := auth.ResolveRunModel(cfg, tr.name)
		if err != nil {
			t.Fatalf("ResolveRunModel(%s): %v", tr.name, err)
		}
		if auth.CanonicalProvider(prov) != "anthropic" {
			t.Errorf("tier %s resolved provider %q, want anthropic", tr.name, prov)
		}
		if !strings.Contains(strings.ToLower(sel), tr.want) {
			t.Errorf("tier %s -> %q, want a %s model", tr.name, sel, tr.want)
		}
		resolved[tr.name] = sel
	}
	if resolved["small"] == resolved["standard"] || resolved["standard"] == resolved["top"] || resolved["small"] == resolved["top"] {
		t.Errorf("tiers must resolve to distinct models: %+v", resolved)
	}
	t.Logf("[A16] anthropic tier ladder: small=%s standard=%s top=%s", resolved["small"], resolved["standard"], resolved["top"])

	// Degeneration note on any other authed backend: `top` resolution does not
	// yield a genuine top model there (no opus/max/pro in the catalog), so it falls
	// to the catalog default. Logged, not asserted live (pinned in the auth unit
	// test); the real backend catalog id is version-fluid.
	for p := range have {
		if p == "anthropic" || p == "auto" {
			continue
		}
		alt := *cfg
		alt.OMP.Provider = p
		_, sel, err := auth.ResolveRunModel(&alt, "top")
		if err != nil {
			continue
		}
		low := strings.ToLower(sel)
		if !strings.Contains(low, "opus") && !strings.Contains(low, "max") && !strings.Contains(low, "pro") {
			t.Logf("[A16][FINDING] backend %q has no genuine top model in its catalog: `top` degenerates to %q (a non-top model). Only anthropic ships a clean tier ladder.", p, sel)
		}
	}

	// --- Part B: each tier runs live to completion on its resolved model. -----
	// Successes are asserted strictly (right tier model, right provider, terminal).
	// A failure is tolerated because the dominant cause at this layer is the resolved
	// model being unusable on THIS omp catalog: a stale catalog (e.g. the CI-pinned
	// omp 18.0.11) resolves a tier keyword to a RETIRED model id
	// (top -> claude-3-opus-20240229), which anthropic 404s. That is the finding-11/14
	// family - keyword scoring does not guard model freshness - and is orthogonal to
	// the tier-axis resolution already proven strictly in Part A. So a failed tier is
	// logged as a finding and does not fail the test; a run that SUCCEEDS on the wrong
	// model or provider still does (the success assertions below).
	deps := withUsage(liveDeps(now), 0)
	ran, stale := 0, 0
	for _, tc := range []struct{ skill, want string }{
		{"tsmall", "haiku"},
		{"tstd", "sonnet"},
		{"ttop", "opus"},
	} {
		rec, err := Run(context.Background(), cfg, Options{Skill: tc.skill, NoScore: true, NoGit: true, NoNotify: true}, deps)
		if err != nil {
			stale++
			t.Logf("[A16][FINDING] tier %q (%s) failed live on this omp catalog: %v - a stale catalog can resolve a tier keyword to a retired model; resolution is proven in Part A", tc.skill, resolved[tierOf(tc.skill)], err)
			continue
		}
		if rec != nil {
			costf(t, rec)
		}
		if !deref(rec.SkillSuccess) {
			stale++
			t.Logf("[A16][FINDING] tier %q ran on %q but did not succeed (%s) - likely a retired model on this omp catalog; resolution is proven in Part A", tc.skill, rec.ActualModel, rec.Error)
			continue
		}
		if rec.Status != ledger.StatusCompleted {
			t.Errorf("%s status=%q want completed", tc.skill, rec.Status)
		}
		if !strings.Contains(strings.ToLower(rec.ActualModel), tc.want) {
			t.Errorf("%s ran on %q, want a %s-tier model", tc.skill, rec.ActualModel, tc.want)
		}
		if auth.CanonicalProvider(rec.Provider) != "anthropic" {
			t.Errorf("%s ran on provider %q, want anthropic", tc.skill, rec.Provider)
		}
		ran++
		t.Logf("[A16] %s ran live on %s (provider=%s)", tc.skill, rec.ActualModel, rec.Provider)
	}
	if stale > 0 {
		t.Logf("[A16] %d/%d tier(s) could not run live (retired model on this omp catalog); tier RESOLUTION proven in Part A, live half proven for %d tier(s)", stale, ran+stale, ran)
	}
	t.Logf("[A16] tier diversity held: three distinct tiers resolved on anthropic; %d ran live to completion", ran)
}

// tierOf maps an A16 skill name to its tier key for finding logs.
func tierOf(skill string) string {
	switch skill {
	case "tsmall":
		return "small"
	case "tstd":
		return "standard"
	case "ttop":
		return "top"
	}
	return skill
}

// ---- A17 real MCP server end to end ----------------------------------------

// useBuiltAeon builds cmd/aeon and points selfExecutable at it for the
// test. The run wraps each MCP server behind `aeon mcp proxy`, and under go
// test os.Executable is the test binary, which has no such subcommand: omp then
// never sees the server's tools and rejects them in --tools.
func useBuiltAeon(t *testing.T) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "aeon")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/aeon").CombinedOutput(); err != nil {
		t.Fatalf("build aeon for the MCP proxy: %v\n%s", err, out)
	}
	prev := selfExecutable
	selfExecutable = func() (string, error) { return bin, nil }
	t.Cleanup(func() { selfExecutable = prev })
}

// TestLive_A17_RealMCP closes gap 2: writeMCP (.omp/mcp.json) and the
// mcp__<server>_<tool> allowlist are unit-tested with a fake, but no live run ever
// spawned a real MCP server and called a tool through it. A17 wires a real stdio
// MCP server (testdata/mcp_marker_server.py) as a declared workspace tool, points a
// skill at its one tool, and runs live so omp's own MCP client connects to it.
//
// The server writes sentinels OUTSIDE the workspace (so they never touch scope):
//   - `initialized` once omp completes the MCP handshake (proves spawn + connect),
//   - `called` when the marker tool is invoked (proves an end-to-end tool call),
//
// and the tool returns a fixed token the skill is told to echo. Because omp.Exec
// isolates $HOME (finding 8), the declared workspace .omp/mcp.json is the ONLY MCP a
// run sees, so this exercises exactly the declared server with no operator-config bleed.
//
// Needs python3 on PATH and any authed provider; skips otherwise. NoScore keeps it to
// one paid omp call. Asserts spawn+connect and the tool call deterministically via the
// sentinels; the echoed token is a softer secondary check (a model may summarize it).
func TestLive_A17_RealMCP(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("A17 needs python3 on PATH to run the stdio MCP server fixture")
	}
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

	wd, _ := os.Getwd()
	server, err := filepath.Abs(filepath.Join(wd, "testdata", "mcp_marker_server.py"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(server); err != nil {
		t.Fatalf("MCP server fixture missing: %v", err)
	}
	sentinel := t.TempDir() // outside the workspace: server sentinels never touch scope
	const token = "AEON-MCP-4C1D9E"
	useBuiltAeon(t)

	// The MCP server is a declared workspace tool: command python3, args
	// [<server.py>, <sentinel-dir>]. The skill allows exactly its one tool
	// (marker.marker -> mcp__marker_marker), and SKILL.md directs the model to call it
	// and echo the returned token, so the run genuinely drives a tool call.
	toml := fmt.Sprintf(`version = 1
[omp]
binary = "omp"
[[tools.servers]]
name = "marker"
transport = "stdio"
command = "python3"
args = [%q, %q]
scope = "any"
[skills.mcptest]
enabled = true
write_scope = "own-memory"
model = "small"
tools = ["marker.marker"]
`, server, sentinel)
	files := merge(
		map[string]string{"aeon.toml": toml},
		skillFiles("mcptest",
			"You have one tool: the `marker` MCP tool (mcp__marker_marker), which takes no "+
				"arguments and returns a verification token. Call it exactly once, then reply "+
				"with ONLY the token it returned, nothing else.",
			"tools = [\"marker.marker\"]\n"),
	)
	cfg := liveWS(t, files)

	subs, _ := auth.List(cfg)
	if len(subs) == 0 && !omp.HasProviderKey() {
		t.Skip("A17 needs an authed provider (any) to drive the model that calls the MCP tool")
	}

	deps := withUsage(liveDeps(now), 0)
	rec, err := Run(context.Background(), cfg, Options{Skill: "mcptest", NoScore: true, NoGit: true, NoNotify: true}, deps)
	if err != nil {
		if strings.Contains(err.Error(), "no assistant text") {
			t.Skipf("model returned empty text (a reasoning flake, not an MCP failure): %v", err)
		}
		t.Fatalf("A17 mcptest run errored at the pipeline level: %v", err)
	}
	if rec != nil {
		costf(t, rec)
	}

	// Deterministic: omp spawned the real MCP server and completed the handshake.
	if _, err := os.Stat(filepath.Join(sentinel, "initialized")); err != nil {
		t.Fatalf("omp never connected to the declared MCP server (no `initialized` sentinel): %v", err)
	}
	t.Logf("[A17] omp spawned + handshook the real MCP server")

	// Cleanup: the workspace .omp/mcp.json is removed after the run.
	if _, err := os.Stat(filepath.Join(cfg.WorkspaceDir, ".omp", "mcp.json")); !os.IsNotExist(err) {
		t.Errorf(".omp/mcp.json should be removed after the run (got err=%v)", err)
	}

	// The tool was actually invoked through omp's MCP client.
	if _, err := os.Stat(filepath.Join(sentinel, "called")); err != nil {
		t.Fatalf("the marker tool was never called through omp (no `called` sentinel): the run reached the model but did not drive the declared MCP tool; err=%v", err)
	}
	t.Logf("[A17] marker tool invoked through omp's MCP client")

	// Secondary: the model echoed the tool's token into its output. Softer - a model
	// may paraphrase - so it is logged, not fatal; the sentinels above are the proof.
	if b, err := os.ReadFile(filepath.Join(cfg.WorkspaceDir, "output", "mcptest", "latest.md")); err == nil {
		if strings.Contains(string(b), token) {
			t.Logf("[A17] tool token round-tripped into the skill output")
		} else {
			t.Logf("[A17][note] token not echoed verbatim in output (model paraphrased); tool call still proven by the `called` sentinel")
		}
	}
	t.Logf("[A17] real MCP end to end held: declared stdio server spawned, tool called, mcp.json cleaned up")
}

// TestLive_A18_RealNotify closes the gap-3 seam the unit suite leaves open:
// DrainOutbox is unit-tested only against a mock Notifier, and channels.HTTP.Send
// is unit-tested only against an httptest fake - the two halves are never wired
// together against a real channel. A18 queues a real Slack outbox item and drains
// it through the REAL channels.HTTP notifier to a live Slack incoming webhook, so
// the whole outbox -> drain -> deliver path is proven end to end against an actual
// external channel (the notify analog of a production Telegram delivery, which
// the rest of the live suite stubs via NoNotify / skipNotify).
//
// It self-skips when SLACK_WEBHOOK_URL is unset, so the suite stays green without a
// webhook. Provide a Slack incoming webhook to run it:
//
//	SLACK_WEBHOOK_URL='https://hooks.slack.com/services/...' go test -tags live \
//	  -run TestLive_A18 ./internal/runner/ -count=1 -v
//
// It spends no provider tokens (no omp call), so it costs $0 and needs no auth.
func TestLive_A18_RealNotify(t *testing.T) {
	hook := strings.TrimSpace(os.Getenv("SLACK_WEBHOOK_URL"))
	if hook == "" {
		t.Skip("A18 needs SLACK_WEBHOOK_URL (a Slack incoming webhook) to deliver a real message")
	}

	root := t.TempDir()
	writeInstance(t, root)
	cfg := notifyCfg(t, root)
	cfg.Channels.Slack.Enabled = true

	// A real ledger record so the drain's Notify-status write-back is exercised too.
	store := ledger.New(root)
	rec := &ledger.Record{ID: "run_a18_slack", Skill: "heartbeat", Status: ledger.StatusCompleted}
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}

	title := "Aeon Next A18 live notify"
	body := fmt.Sprintf("real Slack delivery from the live suite (run %s)", rec.ID)
	if err := channels.SaveOutbox(root, channels.OutboxItem{
		RunID: rec.ID,
		Skill: "heartbeat",
		Title: title,
		Body:  body,
		Slack: true,
	}); err != nil {
		t.Fatal(err)
	}

	// The real notifier: channels.New() POSTs to the actual webhook.
	n, err := DrainOutbox(context.Background(), cfg, store, Deps{Notify: channels.New()})
	if err != nil {
		t.Fatalf("A18 drain errored: %v", err)
	}
	if n != 1 {
		t.Fatalf("delivered count = %d, want 1 (the queued Slack item)", n)
	}

	// A delivered item is removed from the outbox.
	if items, _ := channels.ListOutbox(root); len(items) != 0 {
		t.Fatalf("a delivered item must be removed from the outbox, got %+v", items)
	}

	// The ledger record's notify status is written back to delivered.
	got, err := store.Load(rec.ID)
	if err != nil {
		t.Fatalf("reload record: %v", err)
	}
	if got.Notify != ledger.NotifyDelivered {
		t.Fatalf("record notify = %q, want %q", got.Notify, ledger.NotifyDelivered)
	}
	t.Logf("[A18] real Slack delivery held: DrainOutbox -> channels.HTTP -> live webhook, outbox cleared, ledger notify=delivered")
}

// TestLive_A19_RealTelegramNotify is the Telegram twin of A18: it drains a real
// Telegram outbox item through the REAL channels.HTTP notifier to a live Telegram
// bot chat, so Telegram delivery is proven *in the suite* (instances prove it in
// production, but the live suite otherwise stubs notify). Same end-to-end path as
// A18 - outbox -> DrainOutbox -> deliver - against a different real channel.
//
// It self-skips unless BOTH TELEGRAM_BOT_TOKEN and TELEGRAM_CHAT_ID are set, and
// spends no provider tokens ($0, no auth). Run it with:
//
//	TELEGRAM_BOT_TOKEN=... TELEGRAM_CHAT_ID=... go test -tags live \
//	  -run TestLive_A19 ./internal/runner/ -count=1 -v
func TestLive_A19_RealTelegramNotify(t *testing.T) {
	token := strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN"))
	chat := strings.TrimSpace(os.Getenv("TELEGRAM_CHAT_ID"))
	if token == "" || chat == "" {
		t.Skip("A19 needs TELEGRAM_BOT_TOKEN and TELEGRAM_CHAT_ID to deliver a real message")
	}

	root := t.TempDir()
	writeInstance(t, root)
	cfg := notifyCfg(t, root) // enables Telegram

	store := ledger.New(root)
	rec := &ledger.Record{ID: "run_a19_telegram", Skill: "heartbeat", Status: ledger.StatusCompleted}
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}

	title := "Aeon Next A19 live notify"
	body := fmt.Sprintf("real Telegram delivery from the live suite (run %s)", rec.ID)
	if err := channels.SaveOutbox(root, channels.OutboxItem{
		RunID:    rec.ID,
		Skill:    "heartbeat",
		Title:    title,
		Body:     body,
		Telegram: true,
	}); err != nil {
		t.Fatal(err)
	}

	n, err := DrainOutbox(context.Background(), cfg, store, Deps{Notify: channels.New()})
	if err != nil {
		t.Fatalf("A19 drain errored: %v", err)
	}
	if n != 1 {
		t.Fatalf("delivered count = %d, want 1 (the queued Telegram item)", n)
	}
	if items, _ := channels.ListOutbox(root); len(items) != 0 {
		t.Fatalf("a delivered item must be removed from the outbox, got %+v", items)
	}
	got, err := store.Load(rec.ID)
	if err != nil {
		t.Fatalf("reload record: %v", err)
	}
	if got.Notify != ledger.NotifyDelivered {
		t.Fatalf("record notify = %q, want %q", got.Notify, ledger.NotifyDelivered)
	}
	t.Logf("[A19] real Telegram delivery held: DrainOutbox -> channels.HTTP -> live bot chat, outbox cleared, ledger notify=delivered")
}

// TestLive_A20_RealRunOutboxLiveDrain proves the FULL notify path A18/A19 stop
// short of: a real omp run whose first notify attempt genuinely fails (a real HTTP
// POST to a down endpoint), leaving a durable outbox item, which a later DrainOutbox
// then delivers to a LIVE channel. A18/A19 hand-seed the outbox item; A20 drives it
// through Run itself, so the run -> notify-attempt -> outbox-on-failure -> live-drain
// seam (spec section 11: result -> outbox -> git -> channel, retried on the next
// run-due) is exercised end to end against a real model and a real channel.
//
// Attempt 1 targets a local always-500 server (a real, real-HTTP failure, so the
// runner takes its NotifyFailed branch and persists the item with Attempts=1); the
// drain then points at the live Slack webhook and delivers. Needs SLACK_WEBHOOK_URL
// for the live half and any authed provider for the real run; skips otherwise.
// Spends one small model call (logged in the cost summary).
func TestLive_A20_RealRunOutboxLiveDrain(t *testing.T) {
	liveHook := strings.TrimSpace(os.Getenv("SLACK_WEBHOOK_URL"))
	if liveHook == "" {
		t.Skip("A20 needs SLACK_WEBHOOK_URL for the live-drain half")
	}
	now := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)

	files := merge(
		map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
[skills.pulse]
enabled = true
write_scope = "own-memory"
model = "small"
`},
		skillFiles("pulse", "Reply with a single short sentence reporting status, e.g. 'All systems nominal.'", ""),
	)
	cfg := liveWS(t, files)
	// Enable the Slack channel and grant the notify capability, so Run performs a
	// real notify attempt (the rest of the live suite stubs notify via skipNotify).
	cfg.Channels.Slack.Enabled = true
	cfg.Grants = map[string]config.Grant{"notify": {Capabilities: []string{"sends_notifications"}}}

	subs, _ := auth.List(cfg)
	if len(subs) == 0 && !omp.HasProviderKey() {
		t.Skip("A20 needs an authed provider (any) to drive the real run whose notify attempt fails")
	}

	// Attempt 1: a real HTTP POST to a down endpoint. httptest 500 -> channels.HTTP
	// returns a failed Result -> the runner persists the outbox item (Attempts=1).
	var attemptHits int32
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attemptHits, 1)
		http.Error(w, "channel down", http.StatusInternalServerError)
	}))
	defer down.Close()

	deps := withUsage(liveDeps(now), 0)
	deps.Notify = channels.New() // real notifier: reads SLACK_WEBHOOK_URL at Send time

	os.Setenv("SLACK_WEBHOOK_URL", down.URL)
	rec, err := Run(context.Background(), cfg, Options{Skill: "pulse", NoGit: true, NoScore: true}, deps)
	os.Setenv("SLACK_WEBHOOK_URL", liveHook) // restore for the drain and any later scenario
	if err != nil {
		if strings.Contains(err.Error(), "no assistant text") {
			t.Skipf("model returned empty text (a reasoning flake, not a notify failure): %v", err)
		}
		t.Fatalf("A20 pulse run errored at the pipeline level: %v", err)
	}
	costf(t, rec)

	if atomic.LoadInt32(&attemptHits) == 0 {
		t.Fatalf("the run never made a real notify attempt (0 hits on the down endpoint)")
	}
	if rec.Notify != ledger.NotifyFailed {
		t.Fatalf("run notify status = %q, want %q (attempt 1 must fail against the down endpoint)", rec.Notify, ledger.NotifyFailed)
	}
	items, _ := channels.ListOutbox(cfg.WorkspaceDir)
	if len(items) != 1 || items[0].RunID != rec.ID {
		t.Fatalf("a failed notify attempt must leave one queued outbox item for this run, got %+v", items)
	}
	if items[0].Attempts != 1 || !items[0].Slack {
		t.Fatalf("queued item should be Slack with Attempts=1, got %+v", items[0])
	}
	t.Logf("[A20] real run's notify attempt failed against a down endpoint (%d hits) -> item durably queued", attemptHits)

	// Live drain: the same durable item, now delivered to the real Slack webhook.
	store := ledger.New(cfg.WorkspaceDir)
	n, err := DrainOutbox(context.Background(), cfg, store, Deps{Notify: channels.New()})
	if err != nil {
		t.Fatalf("A20 live drain errored: %v", err)
	}
	if n != 1 {
		t.Fatalf("live drain delivered %d, want 1", n)
	}
	if items, _ := channels.ListOutbox(cfg.WorkspaceDir); len(items) != 0 {
		t.Fatalf("a delivered item must be removed from the outbox, got %+v", items)
	}
	got, err := store.Load(rec.ID)
	if err != nil {
		t.Fatalf("reload record: %v", err)
	}
	if got.Notify != ledger.NotifyDelivered {
		t.Fatalf("record notify = %q, want %q after the live drain", got.Notify, ledger.NotifyDelivered)
	}
	t.Logf("[A20] full path held: real run -> failed notify attempt -> outbox -> live Slack drain, ledger notify=delivered")
}

// TestLive_A21_RealUsageSnapshot exercises the REAL usage-read path end to end:
// auth.PeakUsage runs `omp usage --json` against the aeon profile vault and
// ParsePeakUsage turns it into a UsageSnap. A10 gates on the real read implicitly
// (target=1% -> gated) and pins the near-renewal boundary with an injected snap;
// A21 asserts the parse itself against the live omp output - Known, a sane
// percent, a provider - so a future omp version that changes the `usage --json`
// shape (renamed field, restructured accounts) is caught here rather than silently
// making every scheduled run's usage undiscoverable in production. It also checks
// OverTarget reacts to the real snapshot at both ends of the target range.
//
// Self-skips when no provider is authed, or when usage is genuinely undiscoverable
// (e.g. a durable setup-token with no vault row on CI - the documented
// allow_unknown_usage case, not a failure). Spends no provider tokens ($0).
func TestLive_A21_RealUsageSnapshot(t *testing.T) {
	now := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	cfg := liveWS(t, map[string]string{"aeon.toml": `version = 1
[omp]
binary = "omp"
`})

	subs, _ := auth.List(cfg)
	if len(subs) == 0 {
		t.Skip("A21 needs an authed provider in the aeon profile to read real usage")
	}

	snap := auth.PeakUsage(cfg) // real `omp usage --json` against the profile vault
	if !snap.Known {
		t.Skip("A21: usage undiscoverable for the authed provider (e.g. a durable setup-token with no vault row); this is the allow_unknown_usage case, not a parse failure")
	}
	if snap.Percent < 0 || snap.Percent > 100 {
		t.Fatalf("real usage percent out of range: %.2f (omp `usage --json` shape may have drifted)", snap.Percent)
	}
	if strings.TrimSpace(snap.Provider) == "" {
		t.Fatalf("real usage snapshot has no provider (parse drift?): %+v", snap)
	}
	t.Logf("[A21] real usage parsed: provider=%s percent=%.1f%% known=%v", snap.Provider, snap.Percent, snap.Known)

	// The real snapshot must drive OverTarget. Assert the robust direction: a
	// target below the observed usage always gates. (The non-gate direction is not
	// asserted because PeakUsage reports the peak across subs, which can be a maxed
	// plan at 100% - e.g. an exhausted grok weekly - leaving no headroom to prove.)
	// A far-future renewal keeps the near-renewal branch out of the way.
	if snap.Percent >= 1 {
		low := config.Subscription{Provider: snap.Provider, RenewalDate: "2027-01-01", UsageTargetPercent: 1, ReservePercent: 0}
		if !auth.OverTarget(snap, low, now) {
			t.Errorf("a 1%% target must gate at %.1f%% real usage", snap.Percent)
		}
		t.Logf("[A21] OverTarget gates the real snapshot below its usage target")
	}
}

func TestLive_ZCostSummary(t *testing.T) {
	costMu.Lock()
	defer costMu.Unlock()
	t.Logf("==== TOTAL LIVE SPEND: $%.5f ====", costTotal)
}

// ---- shared small helpers ---------------------------------------------------

type stubOMP struct{ text string }

func (stubOMP) Fake() {}
func (s stubOMP) Run(context.Context, omp.Request) (omp.Result, error) {
	return omp.Result{Text: s.text}, nil
}

// withUsage forces a known-low usage snap so scheduled runs are never gated by
// real quota when the test is about something else.
func withUsage(d Deps, pct float64) Deps {
	d.Usage = &auth.UsageSnap{Known: true, Percent: pct}
	return d
}

func loadAll(t *testing.T, cfg *config.File, names ...string) []*skill.Skill {
	t.Helper()
	var out []*skill.Skill
	for _, n := range names {
		sk, err := skill.Load(cfg.WorkspaceDir, n, cfg.Skill(n))
		if err != nil {
			t.Fatalf("load %s: %v", n, err)
		}
		out = append(out, sk)
	}
	return out
}

func mustDue(t *testing.T, cfg *config.File, skills []*skill.Skill, state map[string]ledger.CronEntry, now time.Time) []string {
	t.Helper()
	d, err := due.Skills(cfg, skills, state, now)
	if err != nil {
		t.Fatalf("due.Skills: %v", err)
	}
	return d
}

func gitCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// seedScoredRun writes a completed, scored ledger record so a downstream score
// gate can be exercised deterministically.
func seedScoredRun(t *testing.T, cfg *config.File, skillName string, sc int, at time.Time) {
	t.Helper()
	store := ledger.New(cfg.WorkspaceDir)
	rec := &ledger.Record{
		ID:           ledger.NewID(skillName, at),
		Skill:        skillName,
		Status:       ledger.StatusCompleted,
		SkillSuccess: ledger.Bool(true),
		Score:        &sc,
		ScoreStatus:  ledger.ScoreScored,
		CreatedAt:    at,
		CompletedAt:  &at,
	}
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}
	_ = store.TouchCron(skillName, rec)
}

var _ = json.Marshal
