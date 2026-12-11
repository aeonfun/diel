package scaffold

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// stepIndex returns the byte offset of the step named name in a workflow, or -1.
func stepIndex(wf, name string) int {
	return strings.Index(wf, "- name: "+name+"\n")
}

// TestScaffoldWorkflowKeepsTokenOutOfEngineClone pins that the engine source is
// cloned without the source token in its URL (a URL token is persisted in the
// clone's .git/config, readable by the agent in the skill step), and that the
// clone is removed before any skill runs.
func TestScaffoldWorkflowKeepsTokenOutOfEngineClone(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("templates", "workflows-diel.yml"))
	if err != nil {
		t.Fatal(err)
	}
	wf := string(raw)
	if regexp.MustCompile(`https://[^"\s/]*\$\{?TOKEN`).MatchString(wf) || strings.Contains(wf, "x-access-token:${") {
		t.Fatalf("workflow embeds a token in a git URL")
	}
	if !strings.Contains(wf, "GIT_CONFIG_KEY_0=http.https://github.com/.extraheader") {
		t.Fatal("engine clone should authenticate via env-only git config")
	}
	rm, run := stepIndex(wf, "Remove engine source"), stepIndex(wf, "Run skill")
	if rm < 0 || run < 0 || rm > run || !strings.Contains(wf, `rm -rf "$RUNNER_TEMP/diel-src"`) {
		t.Fatalf("the engine source clone must be removed before the skill step (rm=%d run=%d)", rm, run)
	}
}

// TestScaffoldWorkflowSavesCachesBeforeTheAgent pins that no cache is saved by a
// post-job step (which runs after the agent could tamper with the binary or Go
// caches): every cache is restored with actions/cache/restore and saved with
// actions/cache/save in a step that precedes the skill run.
func TestScaffoldWorkflowSavesCachesBeforeTheAgent(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("templates", "workflows-diel.yml"))
	if err != nil {
		t.Fatal(err)
	}
	wf := string(raw)
	if regexp.MustCompile(`uses:\s*actions/cache@`).MatchString(wf) {
		t.Fatal("actions/cache saves post-job, after the skill ran; use cache/restore + cache/save")
	}
	if strings.Contains(wf, "setup-go") && !strings.Contains(wf, "cache: false") {
		t.Fatal("setup-go caching saves post-job; keep it off")
	}
	run := stepIndex(wf, "Run skill")
	if run < 0 {
		t.Fatal("no Run skill step")
	}
	saves := regexp.MustCompile(`uses:\s*actions/cache/save@`).FindAllStringIndex(wf, -1)
	if len(saves) != 3 {
		t.Fatalf("want 3 cache saves (binary, omp, toolchain), got %d", len(saves))
	}
	for _, s := range saves {
		if s[0] > run {
			t.Fatalf("a cache save runs after the skill step at offset %d", s[0])
		}
	}
	build := stepIndex(wf, "Build diel")
	saveBin := stepIndex(wf, "Save diel binary")
	installOMP, saveOMP := stepIndex(wf, "Install omp"), stepIndex(wf, "Save omp")
	if build < 0 || saveBin < build || installOMP < 0 || saveOMP < installOMP {
		t.Fatal("saves must follow the build and the checksum-verified omp install")
	}
	stage, saveTools := stepIndex(wf, "Stage toolchain"), stepIndex(wf, "Save toolchain")
	if stage < 0 || saveTools < stage || saveTools > run {
		t.Fatal("the toolchain must be staged and saved before any skill runs")
	}
}

// TestScaffoldWorkflowKeepsATimedOutTicksWork pins the tick safety net: the
// job exports its deadline to run-due, and a cancelled or timed-out job still
// bundles and uploads the commits it could not push, and uploads its run dirs.
func TestScaffoldWorkflowKeepsATimedOutTicksWork(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("templates", "workflows-diel.yml"))
	if err != nil {
		t.Fatal(err)
	}
	wf := string(raw)
	body := func(name string) string {
		i := stepIndex(wf, name)
		if i < 0 {
			t.Fatalf("no %s step", name)
		}
		b := wf[i:]
		if j := strings.Index(b[1:], "\n      - "); j >= 0 {
			b = b[:j+1]
		}
		return b
	}
	timeout := regexp.MustCompile(`(?m)^    timeout-minutes: (\d+)$`).FindStringSubmatch(wf[strings.Index(wf, "\n  run:\n"):])
	deadline := regexp.MustCompile(`date -u -d '\+(\d+) minutes'`).FindStringSubmatch(body("Set tick deadline"))
	if timeout == nil || deadline == nil || !strings.Contains(body("Set tick deadline"), "DIEL_JOB_DEADLINE=") {
		t.Fatal("the job must export DIEL_JOB_DEADLINE from its timeout")
	}
	if timeout[1] != "130" || deadline[1] != "125" {
		t.Fatalf("timeout-minutes %s with a deadline %s minutes in: keep the deadline 5 minutes inside the timeout", timeout[1], deadline[1])
	}
	if stepIndex(wf, "Set tick deadline") > stepIndex(wf, "Run skill") {
		t.Fatal("the deadline must be set before the skill step")
	}
	for _, name := range []string{"Bundle unpublished commits", "Upload unpublished state", "Collect run dirs", "Upload run dirs"} {
		if !strings.Contains(body(name), "always()") {
			t.Errorf("%s must run on a cancelled or timed-out job", name)
		}
	}
	// A cancelled job signals only the step's shell: the engine must be that
	// process (exec) to stop omp and commit the run before the kill.
	for _, ln := range strings.Split(body("Run skill"), "\n") {
		if l := strings.TrimSpace(ln); strings.Contains(l, `"$BIN" run`) && !strings.HasPrefix(l, `exec "$BIN" run`) {
			t.Errorf("Run skill must exec the engine so a cancel reaches it: %q", l)
		}
	}
	if !strings.Contains(body("Bundle unpublished commits"), "git bundle create \"$OUT/unpublished.bundle\" HEAD --not '@{u}'") {
		t.Error("the unpublished artifact must carry the commits as a bundle")
	}
	if !strings.Contains(body("Upload run dirs"), "retention-days: 14") {
		t.Error("run dirs are kept 14 days")
	}
	collect := regexp.MustCompile(`for f in ([^;]*);`).FindString(body("Collect run dirs"))
	for _, f := range []string{"omp.jsonl", "turns.json", "notify.json", "langfuse.json"} {
		if !strings.Contains(collect, f) {
			t.Errorf("run dirs must include %s", f)
		}
	}
	for _, f := range []string{"checkpoint", "handoff", "event-input", "input.json"} {
		if strings.Contains(collect, f) {
			t.Errorf("run dirs must not include %s", f)
		}
	}
}

// TestWorkflowsKeepCheckoutCredentialOffDisk pins that every workflow that runs
// an agent checks out with persist-credentials: false. Otherwise checkout
// writes github.token into the workspace git config, where a skill with bash
// reads it even without a repository grant. The engine's own pull and push
// authenticate from GH_TOKEN in the step env instead, so the steps that run
// the engine must carry it.
func TestWorkflowsKeepCheckoutCredentialOffDisk(t *testing.T) {
	files := []string{filepath.Join("templates", "workflows-diel.yml")}
	repo, err := filepath.Glob(filepath.Join("..", "..", ".github", "workflows", "*.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range repo {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		// A workflow that installs omp runs an agent with bash.
		if strings.Contains(string(raw), "OMP_VERSION:") {
			files = append(files, f)
		}
	}
	if len(files) < 2 {
		t.Fatalf("found no repo workflow that runs omp; the pattern is stale: %v", files)
	}
	step := regexp.MustCompile(`(?s)- uses: actions/checkout@[^\n]*\n(.*?)(?:\n      - |\z)`)
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		wf := string(raw)
		checkouts := step.FindAllStringSubmatch(wf, -1)
		if len(checkouts) == 0 {
			t.Fatalf("%s: no checkout step", f)
		}
		for _, m := range checkouts {
			if !regexp.MustCompile(`(?m)^\s+persist-credentials: false\s*$`).MatchString(m[1]) {
				t.Errorf("%s: checkout persists github.token into the workspace git config", f)
			}
		}
		if stepIndex(wf, "Push publication") < 0 {
			continue // runs agents but never publishes (live, eval)
		}
		for _, name := range []string{"Run skill", "Push publication"} {
			i := stepIndex(wf, name)
			if i < 0 {
				t.Fatalf("%s: no %s step", f, name)
			}
			body := wf[i+len("- name: "+name+"\n"):]
			if j := strings.Index(body, "\n      - "); j >= 0 {
				body = body[:j]
			}
			if !strings.Contains(body, "GH_TOKEN: ${{ github.token }}") {
				t.Errorf("%s: %s runs engine git with no GH_TOKEN; the checkout keeps no credential", f, name)
			}
		}
	}
}

// TestScaffoldWorkflowAlertsOnSetupFailure pins that a tick which fails before
// any skill runs (unreadable engine source, broken build) names the cause and
// alerts the operator from a step that precedes the skill step, since no engine
// is there to do it.
func TestScaffoldWorkflowAlertsOnSetupFailure(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("templates", "workflows-diel.yml"))
	if err != nil {
		t.Fatal(err)
	}
	wf := string(raw)
	// One fetch path (a branch, a tag or a pinned commit) in each job that
	// builds the engine: the run job and the outbound dispatch job.
	if strings.Count(wf, "|| fetch_failed") != 2 || strings.Count(wf, "title=Engine source not readable") != 2 {
		t.Fatal("every engine fetch path should report an unreadable source by name")
	}
	alert, run := stepIndex(wf, "Alert setup failure"), stepIndex(wf, "Run skill")
	if alert < 0 || run < 0 || alert > run {
		t.Fatalf("the setup-failure alert must precede the skill step (alert=%d run=%d)", alert, run)
	}
	if !strings.HasPrefix(wf[alert:], "- name: Alert setup failure\n        if: failure()\n") {
		t.Fatal("the setup-failure alert must run only when a setup step failed")
	}
}

// TestSecretsVerifyWorkflow pins the verify workflow's boundary: dispatch
// only, no permissions, no checkout, no engine, and secrets only through the
// 40 named slots, each one fingerprinted and never echoed.
func TestSecretsVerifyWorkflow(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("templates", "workflows-diel-secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	wf := string(raw)
	for _, want := range []string{"workflow_dispatch:", "permissions: {}", "run-name: verify secrets ${{ inputs.nonce }}", `NONCE: ${{ inputs.nonce }}`, `NAMES: ${{ inputs.names }}`} {
		if !strings.Contains(wf, want) {
			t.Errorf("verify workflow lacks %q", want)
		}
	}
	for _, bad := range []string{"actions/checkout", "toJSON(secrets)", "push:", "schedule:", "${{ inputs.names }}\n        run", "echo \"$value", "OMP_VERSION"} {
		if strings.Contains(wf, bad) {
			t.Errorf("verify workflow carries %q", bad)
		}
	}
	if n := strings.Count(wf, "${{ secrets["); n != 40 || strings.Count(wf, "secrets.") != 0 {
		t.Fatalf("want exactly 40 dynamic secret slots and no named secret, got %d slots", n)
	}
	// The run script reads inputs only from env, never interpolated.
	script := wf[strings.Index(wf, "run: |"):]
	if strings.Contains(script, "${{") {
		t.Fatal("the run script interpolates an expression; inputs must reach it through env")
	}
	mf, err := Managed(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range mf {
		found = found || strings.HasSuffix(f.Path, ".github/workflows/diel-secrets.yml")
	}
	if !found {
		t.Fatal("diel update must ship the verify workflow")
	}
}

// TestWorkflowsPinActionsToCommitSHA pins every action an instance workflow or
// the engine's own CI calls to a full 40-char commit SHA with a version comment,
// so repos can turn on GitHub's "require actions pinned to a full-length commit
// SHA" setting: a tag or branch ref fails the run once it is on, and instance
// workflows are regenerated from these templates on every update. Local ./ refs
// and docker:// images pinned by sha256 digest are fine as they are.
func TestWorkflowsPinActionsToCommitSHA(t *testing.T) {
	uses := regexp.MustCompile(`(?m)^\s*(?:-\s+)?uses:\s*["']?([^"'\s#]+)["']?(.*)$`)
	pinned := regexp.MustCompile(`^[\w.-]+/[\w.-]+(?:/[^@]+)?@[0-9a-f]{40}$`)
	digest := regexp.MustCompile(`^docker://[^@]+@sha256:[0-9a-f]{64}$`)
	comment := regexp.MustCompile(`^\s+# v\d`)
	check := func(name string, raw []byte) int {
		n := 0
		for _, m := range uses.FindAllStringSubmatch(string(raw), -1) {
			ref, rest := m[1], m[2]
			if strings.HasPrefix(ref, "./") || digest.MatchString(ref) {
				continue
			}
			n++
			if !pinned.MatchString(ref) {
				t.Errorf("%s: %q is not pinned to a full commit SHA", name, ref)
			} else if !comment.MatchString(rest) {
				t.Errorf("%s: %q needs a version comment like # v1.2.3", name, ref)
			}
		}
		return n
	}
	total := 0
	err := fs.WalkDir(Templates(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".yml") {
			return err
		}
		raw, err := fs.ReadFile(Templates(), p)
		if err != nil {
			return err
		}
		total += check("templates/"+p, raw)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	own, _ := filepath.Glob(filepath.Join("..", "..", ".github", "workflows", "*.y*ml"))
	for _, p := range own {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		total += check(p, raw)
	}
	if total == 0 {
		t.Fatal("found no uses: lines; the scan is broken")
	}
}
