//go:build e2e

// Package e2e drives the compiled aeon binary end-to-end against a fake omp
// so the full §2 execution contract (init -> run -> scope -> score -> publish
// ledger -> trace) is exercised through the real CLI wiring, not injected fakes.
//
// It is build-tagged so `go test ./...` and CI stay fast and offline; run it
// explicitly with:  go test -tags e2e ./test/e2e/
package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// fakeOMP is a stand-in for the real omp binary. It writes the heartbeat skill's
// declared side-effect file, emits a parseable assistant turn, and returns a
// valid score JSON when handed the scorer prompt. No network, no model.
const fakeOMP = `#!/bin/sh
for a in "$@"; do
  if [ "$a" = "--version" ]; then echo "omp fake 1.0.0"; exit 0; fi
  if [ "$a" = "models" ]; then
    cat <<'JSON'
{"models":[{"provider":"anthropic","id":"claude-haiku-4-5","selector":"anthropic/claude-haiku-4-5","name":"Claude Haiku 4.5"},{"provider":"anthropic","id":"claude-sonnet-5-5","selector":"anthropic/claude-sonnet-5-5","name":"Claude Sonnet 5.5"},{"provider":"anthropic","id":"claude-opus-5-5","selector":"anthropic/claude-opus-5-5","name":"Claude Opus 5.5"}]}
JSON
    exit 0
  fi
done
blob="$*"
for a in "$@"; do
  case "$a" in
    @*) f="${a#@}"; if [ -f "$f" ]; then blob="$blob $(cat "$f" 2>/dev/null)"; fi;;
  esac
done
case "$blob" in
  *"Score this Aeon Next skill run"*)
    cat <<'JSON'
{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"{\"score\":5,\"correctness\":5,\"usefulness\":5,\"strategy_alignment\":5,\"evidence\":5,\"scope_compliance\":5,\"memory_hygiene\":5,\"channel_formatting\":5,\"flags\":[]}"}],"usage":{"input_tokens":20,"output_tokens":20,"cost_usd":0.001}}}
JSON
    exit 0
    ;;
esac
# Skill run: write status.txt into the skill's OWN output dir, read from the
# injected context envelope, so a delegated child stays inside its scope.
out=$(printf '%s' "$blob" | sed -n 's/.*"output_root": *"\([^"]*\)".*/\1/p' | head -1)
# Opt-in: if the test dropped a .fail marker naming a failure class, the skill
# run fails the way omp reports that provider failure (a marker, not an env var:
# omp's child env is an allowlist). auth_missing is omp's own exit; the rest
# are a provider error masked in an errored message_end with no text.
if [ -n "$out" ] && [ -f .fail ]; then
  case "$(cat .fail)" in
    auth_missing) echo "No API key found for anthropic. Use /login" >&2; exit 1 ;;
    auth_invalid) msg='401 authentication_error: invalid x-api-key' ;;
    subscription_exhausted) msg="Claude AI usage limit reached|$(( $(date +%s) + 7200 ))" ;;
    credits_exhausted) msg='402 Insufficient credits. Add more using https://openrouter.ai/settings/credits' ;;
    model_not_found) msg='404 not_found_error: model: claude-3-opus-20240229' ;;
    *) msg='unknown fake failure' ;;
  esac
  printf '{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"%s"}}\n' "$msg"
  printf '{"type":"agent_end","messages":[{"role":"assistant","content":[]}]}\n'
  exit 0
fi
if [ -n "$out" ]; then
  mkdir -p "$out"
  printf 'HEARTBEAT_OK\n' > "$out/status.txt"
  # Opt-in: if the test dropped a .violate marker, also write OUTSIDE the
  # declared scope. This runs only during the real skill call (out is set), so
  # it lands inside the runner's scope-snapshot window and must be reverted.
  if [ -f .violate ]; then
    printf 'pwned\n' > pwned.txt
  fi
fi
# Opt-in: if the test dropped a .printenv marker, replay issue #344 - a bash
# tool prints the injected provider key and omp echoes it through the tool
# events and a streamed text delta split mid-value.
if [ -n "$out" ] && [ -f .printenv ]; then
  printf '{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"printenv ANTHROPIC_API_KEY"}}\n'
  printf '{"type":"tool_execution_update","toolCallId":"c1","toolName":"bash","args":{},"partialResult":{"content":[{"type":"text","text":"%s"}]}}\n' "$ANTHROPIC_API_KEY"
  printf '{"type":"tool_execution_end","toolCallId":"c1","toolName":"bash","result":{"content":[{"type":"text","text":"%s"}]},"isError":false}\n' "$ANTHROPIC_API_KEY"
  printf '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"oops %s"}}\n' "$(printf %s "$ANTHROPIC_API_KEY" | cut -c1-6)"
  printf '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"%s"}}\n' "$(printf %s "$ANTHROPIC_API_KEY" | cut -c7-)"
fi
# Opt-in: if the test dropped a .delegate marker, the heartbeat run delegates
# a digest child from inside its own run, the way a skill's bash tool does
# (the parent must be the live calling run). The CLI output lands in the
# parent's own output dir.
if [ -f .delegate ]; then
  case "$out" in
    */heartbeat)
      aeon delegate digest --parent "$AEON_RUN_ID" --var 'legacy summary' \
        --handoff '{"type":"epoch.spec","version":1,"payload":{"spec_path":"output/spec/latest.json","requirements":["tests"]}}' \
        > "$out/delegate.out" 2>&1
      ;;
  esac
fi
# choose-best asks for two distinct variants; return distinguishable text.
text="HEARTBEAT_OK"
# Opt-in: a .detail marker adds a line under the all-clear, so the result is
# no longer quiet and the engine sends it to the scorer.
if [ -f .detail ]; then text="HEARTBEAT_OK\\nstatus.txt written"; fi
case "$blob" in
  *"variant A"*) text="VARIANT_ALPHA" ;;
  *"variant B"*) text="VARIANT_BETA" ;;
esac
printf '{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"%s"}],"usage":{"input_tokens":20,"output_tokens":5,"cost_usd":0.002}}}\n' "$text"
`

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(filepath.Join(wd, "..", ".."))
}

func buildBinary(t *testing.T, root, dst string) string {
	t.Helper()
	bin := filepath.Join(dst, "aeon")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/aeon")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build aeon: %v\n%s", err, out)
	}
	return bin
}

// writeFakeOMP installs the fake as an executable named "omp" in its own dir and
// returns that dir, meant to be prepended to PATH. Using PATH (not a configured
// absolute binary path) makes BOTH the skill invocation and the scorer resolve
// to the fake -- the scorer builds its omp.Request without a Binary field, so it
// always resolves the bare name "omp".
func writeFakeOMP(t *testing.T, dst string) string {
	t.Helper()
	dir := filepath.Join(dst, "fakebin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "omp"), []byte(fakeOMP), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// hermeticEnv builds the environment for an e2e child process. It drops every
// credential, provider-endpoint, and channel var from the shell that launched
// `go test`, so a test can never read the operator's ~/.omp vault, resolve a
// real model provider, spend tokens, or send a real notification. PATH keeps
// fakebin first (real PATH after, for git); HOME is the caller's sandbox; a
// dummy provider key and blanked channels satisfy the binary's own gates;
// GITHUB_ACTIONS is pinned false so the executor resolves deterministically and
// the runner pushes inline on publish (the dual-scheduler test depends on that).
func hermeticEnv(fakebin, home string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); k == "PATH" || k == "HOME" || k == "XDG_CACHE_HOME" || leaksCred(k) {
			continue
		}
		env = append(env, kv)
	}
	return append(env,
		"PATH="+fakebin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"HOME="+home,
		// Keep the omp cache inside the sandbox HOME too: an inherited
		// XDG_CACHE_HOME holding the pinned omp would beat the fake on PATH.
		"XDG_CACHE_HOME="+filepath.Join(home, ".cache"),
		"TZ=UTC",
		"GITHUB_ACTIONS=false",
		// run-due looks for an engine update on GitHub; a sandbox never does.
		"AEON_UPDATE_CHECK=off",
		"GIT_AUTHOR_NAME=e2e", "GIT_AUTHOR_EMAIL=e2e@example.com",
		"GIT_COMMITTER_NAME=e2e", "GIT_COMMITTER_EMAIL=e2e@example.com",
		// The sandbox HOME has no ~/.gitconfig; ignore any global/system config
		// from the launching shell too (gpgsign, hooksPath, commit template),
		// and pin the one setting the helpers' `git init` needs.
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=init.defaultBranch", "GIT_CONFIG_VALUE_0=main",
		"ANTHROPIC_API_KEY=sk-ant-e2e-fake",
		"TELEGRAM_BOT_TOKEN=", "TELEGRAM_CHAT_ID=", "SLACK_WEBHOOK_URL=",
	)
}

// gitEnv is the environment for the suite's own git plumbing (seed, clone,
// commit). It ignores the launching shell's global/system git config and pins
// init.defaultBranch + the identity, so the tests are shell-independent. It
// also turns off auto maintenance, as the engine does for its own git, so a
// commit or pull here never leaves a background repack running in a checkout
// a test then fscks (the bare remote needs its own config: see seedRemote).
func gitEnv() []string {
	return append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=init.defaultBranch", "GIT_CONFIG_VALUE_0=main",
		"GIT_CONFIG_KEY_1=maintenance.auto", "GIT_CONFIG_VALUE_1=false",
		"GIT_AUTHOR_NAME=e2e", "GIT_AUTHOR_EMAIL=e2e@example.com",
		"GIT_COMMITTER_NAME=e2e", "GIT_COMMITTER_EMAIL=e2e@example.com",
	)
}

// leaksCred reports whether an inherited env var name would break e2e
// hermeticity: a real API key, token, secret, or channel target.
func leaksCred(name string) bool {
	u := strings.ToUpper(name)
	// Distinctive substrings - any var carrying one is a credential.
	for _, s := range []string{
		"API_KEY", "APIKEY", "TOKEN", "SECRET", "PASSWORD", "PASSWD",
		"WEBHOOK", "CREDENTIAL", "SESSION_KEY",
	} {
		if strings.Contains(u, s) {
			return true
		}
	}
	// Vendor / channel prefixes - anchored so GH_ does not hit HIGH_ and XAI
	// does not hit an unrelated MAX-AI-style name.
	for _, p := range []string{
		"OPENROUTER", "ANTHROPIC", "OPENAI", "GEMINI", "GROQ", "XAI",
		"MISTRAL", "DEEPSEEK", "COHERE", "PERPLEXITY", "GOOGLE_",
		"TELEGRAM", "SLACK", "DISCORD",
		"OMP_", "AEON_", "AWS_", "AZURE_", "GCP_", "GH_", "GITHUB_",
	} {
		if strings.HasPrefix(u, p) {
			return true
		}
	}
	return false
}

// cli runs the aeon binary in workdir and fails the test on non-zero exit.
func cli(t *testing.T, bin, fakebin, workdir string, args ...string) string {
	t.Helper()
	out, code := cliRaw(t, bin, fakebin, workdir, args...)
	if code != 0 {
		t.Fatalf("aeon %s exited %d\n%s", strings.Join(args, " "), code, out)
	}
	return out
}

func cliRaw(t *testing.T, bin, fakebin, workdir string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = workdir
	cmd.Env = hermeticEnv(fakebin, t.TempDir())
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("exec aeon %s: %v", strings.Join(args, " "), err)
	}
	return string(out), code
}

func TestEndToEndHeartbeat(t *testing.T) {
	root := repoRoot(t)
	tmp := t.TempDir()
	bin := buildBinary(t, root, tmp)
	fakebin := writeFakeOMP(t, tmp)
	ws := filepath.Join(tmp, "ws")

	// 1. init a fresh workspace (non-interactive). The fake omp is on PATH.
	cli(t, bin, fakebin, tmp, "init", ws, "--no-interactive")

	// 2. run the heartbeat skill through the real runner + real omp.Exec seam.
	// The .detail marker makes its result two lines: a bare HEARTBEAT_OK is a
	// quiet verifier result the engine does not score (checked in step 8).
	if err := os.WriteFile(filepath.Join(ws, ".detail"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	runOut := cli(t, bin, fakebin, ws, "run", "heartbeat", "--no-git")
	if !strings.Contains(runOut, "heartbeat") {
		t.Errorf("run output did not mention the skill:\n%s", runOut)
	}

	// 3. the skill's declared side-effect file was written inside its scope.
	if b, err := os.ReadFile(filepath.Join(ws, "output", "heartbeat", "status.txt")); err != nil || strings.TrimSpace(string(b)) != "HEARTBEAT_OK" {
		t.Fatalf("status.txt = %q err=%v", b, err)
	}

	// 4. a ledger event was recorded for the run.
	events, _ := filepath.Glob(filepath.Join(ws, "memory", "events", "*_heartbeat_*.json"))
	if len(events) == 0 {
		t.Fatal("no heartbeat run event written to memory/events/")
	}
	runID := strings.TrimSuffix(filepath.Base(events[0]), ".json")

	// 5. the scorer ran and stored a score for the run (§10).
	scores, _ := filepath.Glob(filepath.Join(ws, "output", "heartbeat", "*.score.json"))
	if len(scores) == 0 {
		t.Fatal("no score.json produced for the heartbeat run")
	}
	if b, err := os.ReadFile(scores[0]); err != nil || !strings.Contains(string(b), `"score": 5`) {
		t.Fatalf("score json unexpected: %q err=%v", b, err)
	}

	// 6. cron state advanced so the scheduler will not immediately re-run it.
	if _, err := os.Stat(filepath.Join(ws, "memory", "cron-state.json")); err != nil {
		t.Fatalf("cron-state.json missing: %v", err)
	}

	// 7. status, trace, and doctor all succeed and reference the run.
	if out := cli(t, bin, fakebin, ws, "status"); !strings.Contains(out, "heartbeat") {
		t.Errorf("status missing heartbeat:\n%s", out)
	}
	if out := cli(t, bin, fakebin, ws, "trace", runID); !strings.Contains(out, "heartbeat") {
		t.Errorf("trace missing skill:\n%s", out)
	}
	cli(t, bin, fakebin, ws, "doctor")

	// 8. a bare HEARTBEAT_OK (heartbeat is a verifier) is quiet: the scorer is
	// skipped with the "quiet" flag and no new score.json is written.
	if err := os.Remove(filepath.Join(ws, ".detail")); err != nil {
		t.Fatal(err)
	}
	cli(t, bin, fakebin, ws, "run", "heartbeat", "--no-git")
	events, _ = filepath.Glob(filepath.Join(ws, "memory", "events", "*_heartbeat_*.json"))
	var quiet *ledger.Record
	for _, e := range events {
		if strings.TrimSuffix(filepath.Base(e), ".json") == runID {
			continue
		}
		b, err := os.ReadFile(e)
		if err != nil {
			t.Fatal(err)
		}
		quiet = &ledger.Record{}
		if err := json.Unmarshal(b, quiet); err != nil {
			t.Fatal(err)
		}
	}
	if quiet == nil {
		t.Fatal("no event for the quiet heartbeat run")
	}
	if quiet.ScoreStatus != ledger.ScoreSkipped || quiet.Score != nil || len(quiet.ScoreFlags) != 1 || quiet.ScoreFlags[0] != ledger.ScoreFlagQuiet {
		t.Fatalf("quiet run score: status=%q score=%v flags=%v", quiet.ScoreStatus, quiet.Score, quiet.ScoreFlags)
	}
	if after, _ := filepath.Glob(filepath.Join(ws, "output", "heartbeat", "*.score.json")); len(after) != len(scores) {
		t.Fatalf("quiet run wrote a score.json: %v", after)
	}
}

// TestTraceRedactsInjectedSecret replays issue #344 through the compiled binary:
// a tool prints the injected provider key, and the raw omp trace Aeon Next keeps
// at .aeon/<run>/omp.jsonl (and everything else the run wrote) must hold it
// only as [REDACTED].
func TestTraceRedactsInjectedSecret(t *testing.T) {
	const key = "sk-ant-e2e-fake" // hermeticEnv's dummy provider key
	root := repoRoot(t)
	tmp := t.TempDir()
	bin := buildBinary(t, root, tmp)
	fakebin := writeFakeOMP(t, tmp)
	ws := filepath.Join(tmp, "ws")

	cli(t, bin, fakebin, tmp, "init", ws, "--no-interactive")
	if err := os.WriteFile(filepath.Join(ws, ".printenv"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	cli(t, bin, fakebin, ws, "run", "heartbeat", "--no-git")

	traces, _ := filepath.Glob(filepath.Join(ws, ".aeon", "run_*_heartbeat_*", "omp.jsonl"))
	if len(traces) == 0 {
		t.Fatal("no omp.jsonl trace written for the run")
	}
	b, err := os.ReadFile(traces[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "tool_execution_end") || !strings.Contains(string(b), "[REDACTED]") {
		t.Fatalf("trace missing the replayed tool events or the mask:\n%s", b)
	}
	// Nothing the run left in the workspace may carry the key or its pieces.
	_ = filepath.WalkDir(ws, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			if d != nil && d.IsDir() && d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		body, _ := os.ReadFile(p)
		for _, leak := range []string{key, "e2e-fake"} {
			if strings.Contains(string(body), leak) {
				t.Errorf("%s holds %q:\n%s", p, leak, body)
			}
		}
		return nil
	})
}

// TestScopeViolationReverted proves an out-of-scope write is reverted and the
// run is marked failed with a recorded scope violation (§5 write-scope guard).
func TestScopeViolationReverted(t *testing.T) {
	root := repoRoot(t)
	tmp := t.TempDir()
	bin := buildBinary(t, root, tmp)
	fakebin := writeFakeOMP(t, tmp)
	ws := filepath.Join(tmp, "ws")

	cli(t, bin, fakebin, tmp, "init", ws, "--no-interactive")

	// Drop a marker (before the run's scope snapshot) so the fake writes
	// pwned.txt at the workspace root -- outside heartbeat's own-memory scope.
	if err := os.WriteFile(filepath.Join(ws, ".violate"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, code := cliRaw(t, bin, fakebin, ws, "run", "heartbeat", "--no-git")
	if code == 0 {
		t.Fatalf("scope-violating run should exit non-zero:\n%s", out)
	}
	if !strings.Contains(out, `"scope_ok": false`) {
		t.Errorf("record should report scope_ok=false:\n%s", out)
	}

	// The illegal write must not survive.
	if _, err := os.Stat(filepath.Join(ws, "pwned.txt")); err == nil {
		t.Error("out-of-scope pwned.txt was not reverted")
	}
	// The event ledger records the violation, not a clean success.
	events, _ := filepath.Glob(filepath.Join(ws, "memory", "events", "*_heartbeat_*.json"))
	if len(events) == 0 {
		t.Fatal("no run event recorded")
	}
	b, _ := os.ReadFile(events[0])
	if !strings.Contains(string(b), `"scope_ok": false`) && !strings.Contains(string(b), `"scope_violations"`) {
		t.Errorf("event did not record the scope violation:\n%s", b)
	}
}

// TestDelegationTraceEdge proves a delegated child run records its parent edge
// and shows up in the parent's causal trace (§5 delegation, §11 trace DAG).
func TestDelegationTraceEdge(t *testing.T) {
	root := repoRoot(t)
	tmp := t.TempDir()
	bin := buildBinary(t, root, tmp)
	fakebin := writeFakeOMP(t, tmp)
	ws := filepath.Join(tmp, "ws")

	cli(t, bin, fakebin, tmp, "init", ws, "--no-interactive")
	// Let heartbeat delegate a run to digest, and enable digest as a child.
	appendFile(t, filepath.Join(ws, "aeon.toml"), `
[skills.heartbeat.delegate]
skills = ["digest"]
actions = ["run"]
`)
	enableSkill(t, filepath.Join(ws, "aeon.toml"), "digest")

	// Parent run. Its skill delegates a child digest run with a versioned JSON
	// handoff from inside the run (see the fake's .delegate marker).
	if err := os.WriteFile(filepath.Join(ws, ".delegate"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cli(t, bin, fakebin, ws, "run", "heartbeat", "--no-git")
	events, _ := filepath.Glob(filepath.Join(ws, "memory", "events", "*_heartbeat_*.json"))
	if len(events) == 0 {
		t.Fatal("no parent run event")
	}
	parentID := strings.TrimSuffix(filepath.Base(events[0]), ".json")

	dOut, _ := os.ReadFile(filepath.Join(ws, "output", "heartbeat", "delegate.out"))
	if !strings.Contains(string(dOut), parentID) {
		t.Errorf("delegate record missing parent id:\n%s", dOut)
	}
	// Once the parent has finished, its id lends no delegate rights.
	if out, code := cliRaw(t, bin, fakebin, ws, "delegate", "digest", "--parent", parentID); code == 0 {
		t.Errorf("delegate under a finished parent succeeded:\n%s", out)
	}

	// The child event carries the parent pointer.
	child, _ := filepath.Glob(filepath.Join(ws, "memory", "events", "*_digest_*.json"))
	if len(child) == 0 {
		t.Fatal("no child digest event")
	}
	cb, _ := os.ReadFile(child[0])
	if !strings.Contains(string(cb), parentID) {
		t.Errorf("child event missing parent_run_id %s:\n%s", parentID, cb)
	}
	// The child itself must succeed: under the parent's macOS sandbox a nested
	// sandbox-exec used to fail it with "sandbox_apply: Operation not permitted".
	var childRec, parentRec struct {
		Status       string `json:"status"`
		SkillSuccess *bool  `json:"skill_success"`
		Sandbox      string `json:"sandbox"`
		Error        string `json:"error"`
	}
	if err := json.Unmarshal(cb, &childRec); err != nil {
		t.Fatal(err)
	}
	if childRec.Status != "completed" || childRec.SkillSuccess == nil || !*childRec.SkillSuccess || childRec.Error != "" {
		t.Errorf("delegated child did not succeed:\n%s\ndelegate output:\n%s", cb, dOut)
	}
	pb, _ := os.ReadFile(events[0])
	if err := json.Unmarshal(pb, &parentRec); err != nil {
		t.Fatal(err)
	}
	if parentRec.Sandbox == "macos" && childRec.Sandbox != "inherited from parent run "+parentID {
		t.Errorf("child of a sandboxed parent should record the inherited sandbox, got %q", childRec.Sandbox)
	}
	if !strings.Contains(string(cb), `"type": "epoch.spec"`) || !strings.Contains(string(cb), `"version": 1`) {
		t.Errorf("child event missing typed handoff:\n%s", cb)
	}
	handoffFiles, _ := filepath.Glob(filepath.Join(ws, ".aeon", "*_digest_*", "handoff.json"))
	if len(handoffFiles) != 1 {
		t.Fatalf("typed handoff file count = %d, want 1", len(handoffFiles))
	}
	hb, _ := os.ReadFile(handoffFiles[0])
	if !strings.Contains(string(hb), `"spec_path": "output/spec/latest.json"`) {
		t.Errorf("handoff file missing payload:\n%s", hb)
	}

	// The parent's trace walks the edge to the child skill.
	tr := cli(t, bin, fakebin, ws, "trace", parentID, "--report")
	if !strings.Contains(tr, "digest") || !strings.Contains(tr, "handoff epoch.spec@v1") {
		t.Errorf("parent trace does not show delegated child:\n%s", tr)
	}
}

// TestChooseBestFlow proves the §10 choose-best feedback path end-to-end: a run
// produces two distinct variants and pauses (no canonical output yet), then
// `aeon choose a` records the pick and publishes the chosen variant.
func TestChooseBestFlow(t *testing.T) {
	root := repoRoot(t)
	tmp := t.TempDir()
	bin := buildBinary(t, root, tmp)
	fakebin := writeFakeOMP(t, tmp)
	ws := filepath.Join(tmp, "ws")

	cli(t, bin, fakebin, tmp, "init", ws, "--no-interactive")
	writeChooseBestSkill(t, ws)

	runOut := cli(t, bin, fakebin, ws, "run", "choosy", "--no-git")
	if !strings.Contains(runOut, `"choice": "pending"`) {
		t.Errorf("choose-best run should pause pending a choice:\n%s", runOut)
	}
	// Canonical output waits for the operator's pick.
	if _, err := os.Stat(filepath.Join(ws, "output", "choosy", "latest.md")); err == nil {
		t.Error("latest.md should not exist until a variant is chosen")
	}

	events, _ := filepath.Glob(filepath.Join(ws, "memory", "events", "*_choosy_*.json"))
	if len(events) == 0 {
		t.Fatal("no choosy run event")
	}
	runID := strings.TrimSuffix(filepath.Base(events[0]), ".json")

	// Both variants were persisted and differ.
	a, _ := os.ReadFile(filepath.Join(ws, "output", "choosy", runID+"-a.md"))
	b, _ := os.ReadFile(filepath.Join(ws, "output", "choosy", runID+"-b.md"))
	if strings.TrimSpace(string(a)) == "" || strings.TrimSpace(string(a)) == strings.TrimSpace(string(b)) {
		t.Fatalf("variants should be present and distinct: a=%q b=%q", a, b)
	}

	// Pick A -> recorded and published as the canonical result.
	chOut := cli(t, bin, fakebin, ws, "choose", runID, "a", "--no-git")
	if !strings.Contains(chOut, `"choice": "a"`) {
		t.Errorf("choice A not recorded:\n%s", chOut)
	}
	latest, err := os.ReadFile(filepath.Join(ws, "output", "choosy", "latest.md"))
	if err != nil || !strings.Contains(string(latest), "VARIANT_ALPHA") {
		t.Errorf("latest.md should hold the chosen variant A: %q err=%v", latest, err)
	}
}

// writeChooseBestSkill scaffolds a minimal choose-best skill into the workspace
// and enables it in aeon.toml.
func writeChooseBestSkill(t *testing.T, ws string) {
	t.Helper()
	dir := filepath.Join(ws, "skills", "choosy")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "name = \"choosy\"\n" +
		"write_scope = \"own-memory\"\n" +
		"role = \"thinker\"\n" +
		"risk = \"low\"\n" +
		"feedback_mode = \"choose-best\"\n" +
		"choose_dimension = \"tone\"\n"
	if err := os.WriteFile(filepath.Join(dir, "skill.toml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# choosy\n\nWrite one short greeting.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	appendFile(t, filepath.Join(ws, "aeon.toml"), `
[skills.choosy]
enabled = true
schedule = "0 9 * * *"
runtime = "any"
model = "small"
role = "thinker"
risk = "low"
write_scope = "own-memory"
`)
}

func appendFile(t *testing.T, path, extra string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(extra); err != nil {
		t.Fatal(err)
	}
}

// enableSkill flips the first `enabled = false` under [skills.<name>] to true.
func enableSkill(t *testing.T, path, name string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	marker := "[skills." + name + "]"
	i := strings.Index(string(b), marker)
	if i < 0 {
		t.Fatalf("skill %s not found in aeon.toml", name)
	}
	rest := string(b)[i:]
	j := strings.Index(rest, "enabled = false")
	if j < 0 {
		return // already enabled
	}
	out := string(b)[:i] + strings.Replace(rest, "enabled = false", "enabled = true", 1)
	if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
}
