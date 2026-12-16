package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/diel/internal/auth"
	"github.com/aeonfun/diel/internal/config"
)

func TestInitWritesValidConfig(t *testing.T) {
	dir := t.TempDir()
	if err := MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "diel.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Skill("heartbeat").Enabled {
		t.Fatal("heartbeat should be enabled")
	}
	if _, err := os.Stat(filepath.Join(dir, "skills", "heartbeat", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".github", "workflows", "diel.yml")); err != nil {
		t.Fatal("init must scaffold Actions workflow")
	}
	// scripts/ is a first-class surface (helper executables a skill shells out
	// to), scaffolded with its README like soul/.
	if _, err := os.Stat(filepath.Join(dir, "scripts", "README.md")); err != nil {
		t.Fatal("init must scaffold the scripts/ directory")
	}
	// The ./diel launcher self-builds the engine on first use, so a fresh
	// clone runs with no separate bootstrap step. It must be scaffolded and
	// executable (go:embed drops the +x bit).
	ln, err := os.Stat(filepath.Join(dir, "diel"))
	if err != nil {
		t.Fatal("init must scaffold the ./diel launcher")
	}
	if ln.Mode()&0o100 == 0 {
		t.Fatalf("diel launcher must be executable, got mode %v", ln.Mode())
	}
	// The launcher is committed, so the deployment .gitignore must NOT ignore it.
	gi, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	for _, ln := range strings.Split(string(gi), "\n") {
		if strings.TrimSpace(ln) == "/diel" {
			t.Fatal(".gitignore must not ignore the committed /diel launcher")
		}
	}
	// A fresh init turns on only heartbeat; every other built-in skill is
	// scaffolded disabled until the operator enables it.
	for name, s := range cfg.Skills {
		if s.Enabled != (name == "heartbeat") {
			t.Fatalf("%s enabled=%v, want only heartbeat enabled", name, s.Enabled)
		}
	}
	if !cfg.Skill("heartbeat").Enabled {
		t.Fatal("heartbeat should be enabled by default")
	}
	// changelog is a recommended skill: scaffolded (disabled) so a fresh init
	// ships it.
	if _, err := os.Stat(filepath.Join(dir, "skills", "changelog", "SKILL.md")); err != nil {
		t.Fatal("init must scaffold the changelog skill")
	}
	if cfg.Skill("changelog").Enabled {
		t.Fatal("changelog should be installed disabled")
	}
	// The monolith skill ships with a fresh init: registered, no cron schedule
	// (the local heartbeat loop drives it), and a thinker so it can only
	// delegate, never write directly (section 17).
	if _, err := os.Stat(filepath.Join(dir, "skills", "monolith", "SKILL.md")); err != nil {
		t.Fatal("init must scaffold the monolith skill")
	}
	if m := cfg.Skill("monolith"); m.Enabled || m.Schedule != "" {
		t.Fatalf("monolith should be disabled with no schedule, got enabled=%v schedule=%q", m.Enabled, m.Schedule)
	}
	if ok, _ := cfg.CanDelegate("monolith", "digest", "run"); !ok {
		t.Fatal("monolith should be allowed to delegate a run to digest")
	}
	if _, err := os.Stat(filepath.Join(dir, "skills", "learning-loop", "SKILL.md")); err != nil {
		t.Fatal("init must scaffold the learning-loop skill")
	}
	learningLoop := cfg.Skill("learning-loop")
	if learningLoop.Enabled {
		t.Fatal("learning-loop should be installed disabled")
	}
	if learningLoop.Schedule != "" {
		t.Fatalf("learning-loop should be unscheduled, got %q", learningLoop.Schedule)
	}
	for _, rel := range []string{"memory/skills/learning-loop", "output/learning-loop"} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Fatalf("init must scaffold %s: %v", rel, err)
		}
	}
	// skill-writer, search-skill and history-miner: on-demand, disabled with no
	// schedule, same shape as monolith/learning-loop.
	for _, name := range []string{"skill-writer", "search-skill", "history-miner"} {
		if _, err := os.Stat(filepath.Join(dir, "skills", name, "SKILL.md")); err != nil {
			t.Fatalf("init must scaffold the %s skill", name)
		}
		s := cfg.Skill(name)
		if s.Enabled || s.Schedule != "" {
			t.Fatalf("%s should be disabled with no schedule, got enabled=%v schedule=%q", name, s.Enabled, s.Schedule)
		}
		for _, rel := range []string{"memory/skills/" + name, "output/" + name} {
			if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
				t.Fatalf("init must scaffold %s: %v", rel, err)
			}
		}
	}
}

func TestInitShipsVerificationSkills(t *testing.T) {
	dir := t.TempDir()
	if err := MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "diel.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"verify", "proof"} {
		if _, err := os.Stat(filepath.Join(dir, "skills", name, "SKILL.md")); err != nil {
			t.Fatalf("init must scaffold the %s skill: %v", name, err)
		}
		if cfg.Skill(name).Enabled {
			t.Fatalf("%s should be installed disabled", name)
		}
		for _, rel := range []string{"memory/skills/" + name, "output/" + name} {
			if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
				t.Fatalf("init must scaffold %s: %v", rel, err)
			}
		}
	}
}

// TestScaffoldShipsConfigurableSourceRepo pins that a fresh workspace carries
// the [actions] section (so `diel source set` can edit it) and that the
// generated workflow builds from a configured source_repo when one is set,
// falling back to a self-build otherwise.
func TestScaffoldShipsConfigurableSourceRepo(t *testing.T) {
	dir := t.TempDir()
	if err := MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	toml, err := os.ReadFile(filepath.Join(dir, "diel.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(toml), "[actions]") || !strings.Contains(string(toml), "source_repo") {
		t.Fatalf("scaffold diel.toml missing [actions] source_repo:\n%s", toml)
	}
	wf, err := os.ReadFile(filepath.Join(dir, ".github", "workflows", "diel.yml"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(wf)
	// The build step must read source_repo and both branch on it (clone-from) and
	// keep the self-build fallback. The binary builds to $RUNNER_TEMP so it never
	// collides with a "diel/" subdir workspace in the checkout.
	for _, want := range []string{"source_repo", "fetch -q --depth 1", `go build -o "$BIN" ./cmd/diel`, `BIN="$RUNNER_TEMP/diel-bin"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("workflow build step missing %q:\n%s", want, s)
		}
	}
	// A private source repo needs a read-capable token; github.token cannot read
	// another private repo, so the workflow prefers an operator token and falls back.
	if !strings.Contains(s, "GH_OPERATOR_TOKEN") {
		t.Fatalf("workflow must offer an operator source token fallback:\n%s", s)
	}
	// A GitHub instance can run on a Claude setup-token; skipping only when API
	// keys are absent would make every subscription-only tick a no-op.
	for _, want := range []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_OAUTH_TOKEN", "ANTHROPIC_API_KEY"} {
		if !strings.Contains(s, want) {
			t.Fatalf("workflow auth mapping missing %q:\n%s", want, s)
		}
	}
	// The engine's gate (diel auth gate) counts every credential omp reads,
	// the setup-token included, not a hand-kept list of API keys.
	if !strings.Contains(s, `"$BIN" auth gate`) {
		t.Fatalf("run step must gate on diel auth gate:\n%s", s)
	}
	if strings.Contains(s, "local subscriptions are not on this runner") {
		t.Fatalf("skip message still claims subscriptions cannot run on Actions:\n%s", s)
	}
	// run-due exits nonzero when any due skill fails, so an unconditional publish
	// step inherits success() and discards the commits every other skill in that
	// tick already made. Publication must not be gated on the skill outcome.
	pub := s[strings.Index(s, "name: Push publication"):]
	if end := strings.Index(pub, "\n      - name:"); end > 0 {
		pub = pub[:end]
	}
	if !strings.Contains(pub, "!cancelled()") {
		t.Fatalf("publish step must run despite a failed skill, got:\n%s", pub)
	}
	// Reactive event triggers ship commented out (no reactive skill by default).
	if strings.Contains(s, "\n  issues:\n") || strings.Contains(s, "\n  pull_request:\n") {
		t.Fatalf("reactive triggers should be commented out by default:\n%s", s)
	}
}

// TestScaffoldGitignoreKeepsState pins that a fresh workspace ships a .gitignore
// that ignores build/scratch but NOT the committed state (memory/, output/).
// Ignoring those leaves every deployed run's publish stuck "pending".
func TestScaffoldGitignoreKeepsState(t *testing.T) {
	dir := t.TempDir()
	if err := MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	gi, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil {
		t.Fatalf("init must ship a deployment .gitignore: %v", err)
	}
	s := string(gi)
	for _, want := range []string{".diel/", ".scan/", "/diel-bin"} {
		if !strings.Contains(s, want) {
			t.Fatalf(".gitignore missing %q:\n%s", want, s)
		}
	}
	for _, banned := range []string{"memory/events", "output/", "cron-state"} {
		for _, ln := range strings.Split(s, "\n") {
			ln = strings.TrimSpace(ln)
			if ln != "" && !strings.HasPrefix(ln, "#") && strings.Contains(ln, banned) {
				t.Fatalf(".gitignore must not ignore committed state (%q via line %q)", banned, ln)
			}
		}
	}
}

// TestScaffoldSubdirWorkspace pins A4: init into a subdirectory of a git repo
// writes the workflow to the REPO ROOT (GitHub only runs root workflows) with
// DIEL_WORKSPACE pointing at the subdir, and does not put it under the
// workspace.
func TestScaffoldSubdirWorkspace(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "diel")
	if err := MustInit(sub, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(sub, ".github", "workflows", "diel.yml")); err == nil {
		t.Fatal("workflow must not be written under the subdir workspace")
	}
	wf, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "diel.yml"))
	if err != nil {
		t.Fatalf("workflow must be at the repo root: %v", err)
	}
	if !strings.Contains(string(wf), `DIEL_WORKSPACE: "diel"`) {
		t.Fatalf("workflow must point DIEL_WORKSPACE at the subdir:\n%s", wf)
	}
}

// TestScaffoldWorkflowPublishesViaSync pins that the generated workflow's publish
// step goes through `diel sync` (which self-heals a rollup rebase conflict)
// rather than a raw git pull/push loop that would stall on the derived rollups.
func TestScaffoldWorkflowPublishesViaSync(t *testing.T) {
	dir := t.TempDir()
	if err := MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	wf, err := os.ReadFile(filepath.Join(dir, ".github", "workflows", "diel.yml"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(wf)
	if !strings.Contains(s, `"$BIN" sync`) {
		t.Fatalf("publish step should push via diel sync:\n%s", s)
	}
	if strings.Contains(s, "git pull --rebase --autostash origin") {
		t.Fatalf("publish step should no longer use the raw git pull/push loop:\n%s", s)
	}
}

// TestScaffoldWorkflowWiresSubscriptionLogins pins that a fresh instance can run
// on a Claude Code / Grok / Cursor subscription OAuth token, not only a paid API
// key: the workflow maps each durable-token secret to the env var omp reads, and
// the run gate proceeds when one is present.
func TestScaffoldWorkflowWiresSubscriptionLogins(t *testing.T) {
	dir := t.TempDir()
	if err := MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	wf, err := os.ReadFile(filepath.Join(dir, ".github", "workflows", "diel.yml"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(wf)
	for _, want := range []string{
		"ANTHROPIC_OAUTH_TOKEN: ${{ secrets.CLAUDE_CODE_OAUTH_TOKEN }}",
		"XAI_OAUTH_TOKEN: ${{ secrets.DIEL_TOKEN_XAI_OAUTH }}",
		"CURSOR_ACCESS_TOKEN: ${{ secrets.DIEL_TOKEN_CURSOR }}",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("workflow must wire subscription login %q:\n%s", want, s)
		}
	}
	// The pinned omp reads no Z.ai durable token: a ZAI_OAUTH_TOKEN mapping
	// would look like a login and sign nothing in.
	if strings.Contains(s, "ZAI_OAUTH_TOKEN") {
		t.Fatalf("workflow maps ZAI_OAUTH_TOKEN, which the pinned omp does not read:\n%s", s)
	}
}

// TestScaffoldWorkflowForwardsDispatchVar runs the generated "Run skill" step
// against a stub binary: a manual dispatch must reach `diel run` with the
// operator's var, and a scheduled or pinged run must never pick one up.
func TestScaffoldWorkflowForwardsDispatchVar(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	dir := t.TempDir()
	if err := MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	wf, err := os.ReadFile(filepath.Join(dir, ".github", "workflows", "diel.yml"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(wf)
	if !strings.Contains(s, "      var:\n") || !strings.Contains(s, "INPUT_VAR: ${{ inputs.var }}") {
		t.Fatalf("workflow_dispatch must accept var and map it to INPUT_VAR:\n%s", s)
	}
	script := filepath.Join(dir, "run-skill.sh")
	if err := os.WriteFile(script, []byte(runStepScript(t, s, "Run skill")), 0o755); err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	argv := filepath.Join(tmp, "argv")
	stub := "#!/usr/bin/env bash\nprintf '%s\\n' \"$*\" > \"$STUB_ARGV\"\n"
	if err := os.WriteFile(filepath.Join(tmp, "diel-bin"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		event, skill, v, want string
	}{
		{"workflow_dispatch", "digest", "topic: go 1.25", "run digest --var topic: go 1.25"},
		{"workflow_dispatch", "digest", "", "run digest"},
		{"workflow_dispatch", "", "topic", "run-due"},
		{"schedule", "", "topic", "run-due"},
		{"repository_dispatch", "digest", "topic", "run-due"},
	} {
		_ = os.Remove(argv)
		cmd := exec.Command("bash", script)
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"RUNNER_TEMP=" + tmp,
			"STUB_ARGV=" + argv,
			"OPENROUTER_API_KEY=stub",
			"GITHUB_EVENT_NAME=" + tc.event,
			"INPUT_SKILL=" + tc.skill,
			"INPUT_VAR=" + tc.v,
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s skill=%q var=%q: %v\n%s", tc.event, tc.skill, tc.v, err, out)
		}
		got, err := os.ReadFile(argv)
		if err != nil {
			t.Fatalf("%s skill=%q var=%q: binary not invoked: %v", tc.event, tc.skill, tc.v, err)
		}
		if strings.TrimSpace(string(got)) != tc.want {
			t.Errorf("%s skill=%q var=%q: argv %q, want %q", tc.event, tc.skill, tc.v, strings.TrimSpace(string(got)), tc.want)
		}
	}
}

// TestScaffoldWorkflowRunGate runs the generated "Run skill" step against a
// stub whose `auth gate` exits with each code: 0 runs the skill, 3 skips the
// tick green (no provider secret yet), anything else fails the step, so a
// provider a runner cannot sign in to never goes green doing nothing.
func TestScaffoldWorkflowRunGate(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	dir := t.TempDir()
	if err := MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	wf, err := os.ReadFile(filepath.Join(dir, ".github", "workflows", "diel.yml"))
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "run-skill.sh")
	if err := os.WriteFile(script, []byte(runStepScript(t, string(wf), "Run skill")), 0o755); err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	argv := filepath.Join(tmp, "argv")
	stub := "#!/usr/bin/env bash\nif [ \"$1 $2\" = \"auth gate\" ]; then exit \"$GATE_CODE\"; fi\nprintf '%s\\n' \"$*\" > \"$STUB_ARGV\"\n"
	if err := os.WriteFile(filepath.Join(tmp, "diel-bin"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		code   string
		fails  bool
		ranRun bool
	}{{"0", false, true}, {"3", false, false}, {"1", true, false}} {
		_ = os.Remove(argv)
		cmd := exec.Command("bash", script)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "RUNNER_TEMP=" + tmp, "STUB_ARGV=" + argv, "GATE_CODE=" + tc.code, "GITHUB_EVENT_NAME=schedule"}
		out, err := cmd.CombinedOutput()
		if (err != nil) != tc.fails {
			t.Fatalf("gate %s: err %v, want failure %v\n%s", tc.code, err, tc.fails, out)
		}
		if _, err := os.Stat(argv); (err == nil) != tc.ranRun {
			t.Fatalf("gate %s: skill ran = %v, want %v", tc.code, err == nil, tc.ranRun)
		}
	}
}

// runStepScript returns the `run: |` body of the named step, de-indented, so a
// test can execute the exact shell the workflow ships.
func runStepScript(t *testing.T, workflow, step string) string {
	t.Helper()
	lines := strings.Split(workflow, "\n")
	start := -1
	for i, ln := range lines {
		if ln == "      - name: "+step {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatalf("step %q not found", step)
	}
	const indent = "          "
	var body []string
	in := false
	for _, ln := range lines[start+1:] {
		if !in {
			if strings.HasPrefix(ln, "      - name: ") {
				break
			}
			in = ln == "        run: |"
			continue
		}
		if ln != "" && !strings.HasPrefix(ln, indent) {
			break
		}
		body = append(body, strings.TrimPrefix(ln, indent))
	}
	if len(body) == 0 {
		t.Fatalf("step %q has no run body", step)
	}
	return strings.Join(body, "\n") + "\n"
}

// TestScaffoldProceedsOnPayAsYouGo pins that a fresh instance driven by a
// provider API key (no discoverable omp usage row) does not gate its scheduled
// non-verifier skills. The short scaffold ships no subscription table, so the
// subscription is unconfigured and OverTarget has no cap to hold work to; a
// template that adds one must also carry allow_unknown_usage.
func TestScaffoldProceedsOnPayAsYouGo(t *testing.T) {
	dir := t.TempDir()
	if err := MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "diel.toml"))
	if err != nil {
		t.Fatal(err)
	}
	sub := cfg.PrimarySubscription()
	if sub.Configured() && !sub.AllowUnknownUsage {
		t.Fatal("scaffold must ship allow_unknown_usage so pay-as-you-go instances are not fully gated")
	}
	unknown := auth.UsageSnap{Known: false}
	if auth.OverTarget(unknown, sub, time.Now().UTC()) {
		t.Fatal("undiscoverable quota must not gate scheduled work on a scaffolded instance")
	}
}

func TestInitDoesNotOverwrite(t *testing.T) {
	dir := t.TempDir()
	if err := MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "STRATEGY.md")
	if err := os.WriteFile(path, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if string(b) != "mine\n" {
		t.Fatalf("overwrote: %q", b)
	}
}

// TestGithubMonitorRejectsRepoOverride pins #169: the runner injects an
// "Operator var: ..." line into every skill's prompt whenever --var is
// supplied, but github-monitor's repository_read grant is scoped to the
// workspace's own origin (see githubGrantName in internal/runner), not to
// whatever var a caller passes. The skill's own instructions must say so
// explicitly, or an operator could reasonably expect --var owner/repo to
// redirect the scan to a repo the grant was never scoped to.
func TestGithubMonitorRejectsRepoOverride(t *testing.T) {
	b, err := templates.ReadFile("templates/skills/github-monitor/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "Do not use an `Operator var` to target a different repository") {
		t.Fatal("github-monitor's SKILL.md must explicitly reject an operator repo override (issue #169)")
	}
}

// TestScaffoldShipsRunLimits: a fresh instance runs unattended with a tool-call
// and turn limit in force, not with them off.
func TestScaffoldShipsRunLimits(t *testing.T) {
	dir := t.TempDir()
	if err := MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "diel.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Scheduler.MaxToolCalls != 300 || cfg.Scheduler.MaxTurns <= 0 {
		t.Fatalf("scaffold limits: max_tool_calls=%d max_turns=%d, want 300 tool calls and a turn limit", cfg.Scheduler.MaxToolCalls, cfg.Scheduler.MaxTurns)
	}
}

// TestChangelogSkipsBookkeepingCommits: changelog filters Diel's own
// "diel: " and "chat: update settings" commits at the git level and keeps
// squash-merged PRs.
func TestChangelogSkipsBookkeepingCommits(t *testing.T) {
	b, err := templates.ReadFile("templates/skills/changelog/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--invert-grep --grep='^diel: ' --grep='^chat: update settings$'", "(#N)"} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("changelog SKILL.md lacks %q", want)
		}
	}
}

// TestGithubMonitorHasCommitsSection: the Do step asks for commits, so the
// format has a Commits section that skips Diel's bookkeeping commits.
func TestGithubMonitorHasCommitsSection(t *testing.T) {
	b, err := templates.ReadFile("templates/skills/github-monitor/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Commits", "at most 10", "`diel: `", "chat: update settings"} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("github-monitor SKILL.md lacks %q", want)
		}
	}
}

// TestSkillWriterMovesCodeToScripts: skill-writer puts long code in
// skills/<name>/scripts/ and calls it by path, so the drafted skill's model does
// not retype it every run, while keeping its no-diel.toml and
// never-overwrite limits and its own read/write-only tools.
func TestSkillWriterMovesCodeToScripts(t *testing.T) {
	b, err := templates.ReadFile("templates/skills/skill-writer/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"`skills/<name>/scripts/`",
		"python3 -I skills/<name>/scripts/",
		"needs `\"bash\"` in its `tools`",
		"lines over 2048 bytes are cut",
		"Do not edit `diel.toml`",
		"Never overwrite or modify an existing skill.",
		"Do not write top-level `scripts/`",
		"Do not use bash or git",
	} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("skill-writer SKILL.md lacks %q", want)
		}
	}
	m, err := templates.ReadFile("templates/skills/skill-writer/skill.toml")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`write_scope = "skills"`, `tools = ["read", "write"]`} {
		if !strings.Contains(string(m), want) {
			t.Fatalf("skill-writer skill.toml lacks %q", want)
		}
	}
}

// TestModelsCommentMatchesInit: init --provider leaves the [models] tiers
// empty, so the shipped comment must not say it pins them.
func TestModelsCommentMatchesInit(t *testing.T) {
	b, err := templates.ReadFile("templates/diel.toml")
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(strings.Fields(string(b)), " ")
	if strings.Contains(s, "with a # provider pins") || strings.Contains(s, "with a provider pins") {
		t.Fatal("diel.toml still says init pins the provider's models")
	}
	if !strings.Contains(s, "Empty uses the provider's default") {
		t.Fatal("diel.toml does not say an empty tier uses the provider's default")
	}
}

// TestLauncherRunsInstalledEngineWithoutSource pins the dead dev-build daemon:
// a workspace a source build initialized has no source_repo and no Go source,
// so every tick tried `go build ./cmd/diel` there and failed. The launcher
// now runs the installed engine ($DIEL_ENGINE, else diel on PATH) and
// says which.
func TestLauncherRunsInstalledEngineWithoutSource(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	ws := t.TempDir()
	if err := MustInit(ws, false); err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	argv := filepath.Join(tmp, "argv")
	stub := func(dir, name string) string {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, name)
		body := "#!/usr/bin/env bash\nprintf '%s %s\\n' " + name + " \"$*\" > \"$STUB_ARGV\"\n"
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	pathDir := filepath.Join(tmp, "path")
	stub(pathDir, "diel")
	engine := stub(filepath.Join(tmp, "engine"), "engine")
	for _, tc := range []struct {
		name, engineEnv, path, want string
	}{
		{"daemon names the engine", engine, pathDir + ":/usr/bin:/bin", "engine run-due"},
		{"diel on PATH", "", pathDir + ":/usr/bin:/bin", "diel run-due"},
		// The workspace on PATH must not make the launcher exec itself.
		{"launcher on PATH is skipped", "", ws + ":" + pathDir + ":/usr/bin:/bin", "diel run-due"},
	} {
		_ = os.Remove(argv)
		cmd := exec.Command("bash", filepath.Join(ws, "diel"), "run-due")
		cmd.Env = []string{"PATH=" + tc.path, "HOME=" + tmp, "STUB_ARGV=" + argv, "DIEL_ENGINE=" + tc.engineEnv}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: launcher failed: %v\n%s", tc.name, err, out)
		}
		got, _ := os.ReadFile(argv)
		if strings.TrimSpace(string(got)) != tc.want {
			t.Fatalf("%s: ran %q, want %q\n%s", tc.name, got, tc.want, out)
		}
		if !strings.Contains(string(out), "running the installed engine") {
			t.Fatalf("%s: launcher should say which engine it used:\n%s", tc.name, out)
		}
	}

	// Nothing to build and nothing installed: a clear error, not a go build.
	cmd := exec.Command("bash", filepath.Join(ws, "diel"), "run-due")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + tmp}
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "source set") {
		t.Fatalf("no engine anywhere: err=%v, want a clear error\n%s", err, out)
	}
}

// The init diel.toml used to be 438 lines, a third of them copies of each
// skill's skill.toml that pinned the manifest's values (UX-04). A skill table
// now carries only what the operator sets: enabled, schedule, var, and the
// permissions and delegate tables no manifest holds.
func TestShortConfigLeavesSkillsToManifests(t *testing.T) {
	b, err := templates.ReadFile("templates/diel.toml")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), "\n"); n > 200 {
		t.Fatalf("diel.toml template is %d lines; keep it to what a first run needs", n)
	}
	cur := ""
	for _, ln := range strings.Split(string(b), "\n") {
		ln = strings.TrimSpace(ln)
		if strings.HasPrefix(ln, "[") {
			cur = strings.Trim(ln, "[]")
			continue
		}
		if ln == "" || strings.HasPrefix(ln, "#") || !strings.HasPrefix(cur, "skills.") || strings.Count(cur, ".") > 1 {
			continue
		}
		key, _, _ := strings.Cut(ln, "=")
		switch strings.TrimSpace(key) {
		case "enabled", "schedule", "var":
		default:
			t.Errorf("[%s] %s repeats skill.toml; leave it to the manifest", cur, strings.TrimSpace(key))
		}
	}
	dir := t.TempDir()
	if err := MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "diel.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Channels.UsageFooter() || cfg.Scheduler.MaxToolCalls != 300 || !cfg.Maintenance.Enabled || len(cfg.Grants["notify"].Capabilities) != 1 {
		t.Fatalf("short template lost a default the long one set: %+v", cfg)
	}
}
