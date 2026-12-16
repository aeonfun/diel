package scaffold

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// jobBody is the text of the named job in the template, up to the next job.
func jobBody(t *testing.T, wf, name string) string {
	t.Helper()
	i := strings.Index(wf, "\n  "+name+":\n")
	if i < 0 {
		t.Fatalf("no %s job", name)
	}
	b := wf[i+1:]
	if j := regexp.MustCompile(`\n  [a-z][a-z0-9_-]*:\n`).FindStringIndex(b[1:]); j != nil {
		b = b[:j[0]+2]
	}
	return b
}

func shippedWorkflow(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("templates", "workflows-diel.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A skill in the run job can read every secret that job names (it has sudo
// on a hosted runner, so the runner's memory is open to it), skipped steps
// included. So the run job names no token that reads the engine source,
// pushes workflow changes or acts as the operator; those live in the engine
// and update jobs, which run no skill. The fleet PAT reaches the run job only
// through the skill-secrets block, for skills granted it under outbound "on".
func TestWorkflowKeepsEngineTokensOutOfTheSkillJob(t *testing.T) {
	wf := shippedWorkflow(t)
	run := jobBody(t, wf, "run")
	for _, name := range []string{"DIEL_SOURCE_TOKEN", "GH_OPERATOR_TOKEN", "DIEL_UPDATE_TOKEN", "GH_GLOBAL", "DIEL_OUTBOUND_KEY"} {
		if strings.Contains(run, "secrets."+name) {
			t.Errorf("the run job names secrets.%s", name)
		}
	}
	for _, step := range []string{"Fetch engine source", "Build diel", "Check for updates", "Open update PR"} {
		if strings.Contains(run, "- name: "+step+"\n") {
			t.Errorf("the run job has the %q step", step)
		}
	}
	if !strings.Contains(run, "    needs: [engine, cross-repo-check]\n    if: ${{ !inputs.update }}\n") {
		t.Fatal("the run job must wait for the engine job and skip an update dispatch")
	}
	engine, update := jobBody(t, wf, "engine"), jobBody(t, wf, "update")
	if !strings.Contains(engine, "- name: Check for updates\n") || !strings.Contains(update, "- name: Open update PR\n") {
		t.Fatal("the update check and the update PR moved out of the engine and update jobs")
	}
	if !strings.Contains(update, "secrets.DIEL_UPDATE_TOKEN") || strings.Contains(engine, "DIEL_UPDATE_TOKEN") {
		t.Fatal("only the update job holds the update token")
	}
	// The engine job restores nothing a skill could have written: no Go
	// cache, no restore-keys prefix, only the binary under its HMAC key.
	if strings.Contains(engine, "restore-keys") || strings.Contains(engine, "go-build") || strings.Contains(engine, "download-artifact") {
		t.Fatal("the engine job restores a cache or artifact a skill could have written")
	}
	restores := regexp.MustCompile(`uses: actions/cache/restore@`).FindAllStringIndex(engine, -1)
	if len(restores) != 1 || !strings.Contains(engine, "key: ${{ steps.key.outputs.key }}") {
		t.Fatalf("the engine job restores %d caches; want only the HMAC-keyed binary", len(restores))
	}
	// The run and update jobs take the engine job's binary only after its
	// bytes match the sha256 that job output.
	for name, job := range map[string]string{"run": run, "update": update} {
		install := strings.Index(job, "- name: Install engine\n")
		if install < 0 || !strings.Contains(job, "ENGINE_SHA256: ${{ needs.engine.outputs.sha256 }}") || !strings.Contains(job, `echo "$ENGINE_SHA256  $IN/diel" | sha256sum -c -`) {
			t.Fatalf("%s job does not check the engine artifact", name)
		}
		if first := strings.Index(job, "diel-bin\""); first >= 0 && first < install {
			t.Fatalf("%s job runs the engine before checking it", name)
		}
	}
	// A "self" engine is this repo's code, which a skill run can change: the
	// engine job builds it with cgo off and never runs it next to its tokens.
	check := engine[strings.Index(engine, "- name: Check for updates\n"):]
	if !strings.Contains(check, "env.ENGINE_PIN != 'self'") || !strings.Contains(engine, `CGO_ENABLED: "0"`) {
		t.Fatal("the engine job may run a self-built engine with the source token")
	}
}

// The binary cache key carries an HMAC of the engine commit under the source
// token: a skill in the run job, which never holds the token, cannot write a
// poisoned binary under the key the next engine job restores.
func TestEngineCacheKeyNeedsTheSourceToken(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl not available")
	}
	script := runStepScript(t, jobBody(t, shippedWorkflow(t), "engine"), "Engine cache key")
	sha := "0123456789abcdef0123456789abcdef01234567"
	key := func(token, sha string) string {
		t.Helper()
		dir := t.TempDir()
		out := filepath.Join(dir, "out")
		cmd := exec.Command("bash", "-c", script)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GITHUB_OUTPUT=" + out, "RUNNER_OS=Linux", "GO_VERSION=1.26.11", "SHA=" + sha, "DIEL_SOURCE_TOKEN=" + token}
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, b)
		}
		b, _ := os.ReadFile(out)
		return strings.TrimPrefix(strings.TrimSpace(string(b)), "key=")
	}
	a, b := key("placeholder-token-a", sha), key("placeholder-token-b", sha)
	if !strings.HasPrefix(a, "diel-bin-Linux-go1.26.11-"+sha+"-") || len(a) != len("diel-bin-Linux-go1.26.11-"+sha+"-")+32 {
		t.Fatalf("key = %q", a)
	}
	if a == b || strings.Contains(a, "placeholder") {
		t.Fatalf("the key does not depend on the token, or shows it: %q %q", a, b)
	}
	if k := key("", sha); k != "" {
		t.Fatalf("no token must mean no cache, got %q", k)
	}
	if k := key("placeholder-token-a", "self-"+sha); k != "" {
		t.Fatalf("a self build must not be cached, got %q", k)
	}
}

// The run job installs the handed-over engine only when it is byte for byte
// what the engine job built, and the update check with it.
func TestRunJobRefusesASwappedEngine(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("sha256sum not available")
	}
	script := runStepScript(t, jobBody(t, shippedWorkflow(t), "run"), "Install engine")
	built := []byte("#!/bin/sh\necho built\n")
	check := []byte(`{"latest":"v9.9.9"}` + "\n")
	sum := func(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
	install := func(engine, upd []byte) (string, error) {
		t.Helper()
		tmp := t.TempDir()
		in := filepath.Join(tmp, "engine-handoff")
		ws := filepath.Join(tmp, "ws")
		for _, d := range []string{in, ws} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(in, "diel"), engine, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(in, "update-check.json"), upd, 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "-c", script)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "RUNNER_TEMP=" + tmp, "DIEL_WORKSPACE=" + ws, "ENGINE_SHA256=" + sum(built), "CHECK_SHA256=" + sum(check)}
		out, err := cmd.CombinedOutput()
		if err == nil {
			if _, serr := os.Stat(filepath.Join(ws, ".diel", "update-check.json")); serr != nil {
				t.Fatalf("update check not handed over: %v", serr)
			}
		} else if _, serr := os.Stat(filepath.Join(tmp, "diel-bin")); serr == nil {
			t.Fatal("a refused engine was installed")
		}
		return string(out), err
	}
	if out, err := install(built, check); err != nil || !strings.Contains(out, "built") {
		t.Fatalf("the built engine was refused: %v\n%s", err, out)
	}
	if _, err := install([]byte("#!/bin/sh\necho swapped\n"), check); err == nil {
		t.Fatal("a swapped engine was installed")
	}
	if _, err := install(built, []byte(`{"latest":"v99"}`)); err == nil {
		t.Fatal("a swapped update check was installed")
	}
}

// The engine and publish-cleanup jobs are the only jobs whose token may
// delete artifacts, and neither runs a skill or reads the bundle (the cleanup
// job deletes only its own run's bundle once the publish job pushed it). Its sweep deletes earlier runs' spent handoffs (engine-<run id>
// and the instance's EXTRA_HANDOFFS) once those runs finished: at once after a
// success, after KEEP_FAILED_MINUTES otherwise, so "Re-run failed jobs" still
// finds the engine. Unpublished and run-dir artifacts, other workflows'
// artifacts and running runs are left alone, and a failing API never fails
// the tick.
func TestEngineJobSweepsSpentHandoffs(t *testing.T) {
	wf := shippedWorkflow(t)
	engine := jobBody(t, wf, "engine")
	if len(regexp.MustCompile(`(?m)^\s+actions: write\s*$`).FindAllString(wf, -1)) != 2 || !strings.Contains(engine, "    permissions:\n      contents: read\n      actions: write\n") ||
		!strings.Contains(jobBody(t, wf, "publish-cleanup"), "    permissions:\n      actions: write\n    steps:\n      - name: Delete published bundle\n") ||
		!strings.Contains(jobBody(t, wf, "publish"), "    permissions:\n      contents: write\n      actions: read\n") {
		t.Fatal("only the engine and publish-cleanup jobs may hold actions: write")
	}
	upload, sweepAt := strings.Index(engine, "name: engine-${{ github.run_id }}"), stepIndex(engine, "Delete spent handoffs")
	if upload < 0 || sweepAt < upload {
		t.Fatal("the handoff sweep must follow the engine upload in the engine job")
	}
	for _, name := range []string{"run", "update", "dispatch"} {
		if strings.Contains(jobBody(t, wf, name), "Delete spent handoffs") {
			t.Fatalf("the %s job sweeps artifacts", name)
		}
	}
	for _, bin := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not available", bin)
		}
	}
	script := runStepScript(t, engine, "Delete spent handoffs")

	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	// A fake gh: artifact pages and runs from files, deletes logged.
	fake := `#!/usr/bin/env bash
[ "$1" = api ] || exit 2
shift
method=GET
if [ "$1" = -X ]; then method="$2"; shift 2; fi
path="$1"
jqexpr=""
if [ "${2:-}" = --jq ]; then jqexpr="$3"; fi
[ -f "$FAKE_GH/fail" ] && exit 1
case "$method $path" in
"DELETE repos/o/r/actions/artifacts/"*) echo "${path##*/}" >>"$FAKE_GH/deleted" ;;
"GET repos/o/r/actions/artifacts?per_page=100&page="*)
  echo "${path##*page=}" >>"$FAKE_GH/pages"
  f="$FAKE_GH/page-${path##*page=}.json"
  if [ -f "$f" ]; then cat "$f"; else echo '{"artifacts":[]}'; fi ;;
"GET repos/o/r/actions/runs/"*)
  f="$FAKE_GH/run-${path##*/}.json"
  [ -f "$f" ] || { echo "HTTP 404" >&2; exit 1; }
  jq -r "$jqexpr" "$f" ;;
*) echo "unexpected $method $path" >&2; exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	ago := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	type art struct {
		id      int
		name    string
		run     int
		expired bool
	}
	page := func(arts []art) string {
		var b strings.Builder
		b.WriteString(`{"artifacts":[`)
		for i, a := range arts {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"id":%d,"name":%q,"expired":%t,"created_at":%q,"workflow_run":{"id":%d}}`, a.id, a.name, a.expired, ago(time.Hour), a.run)
		}
		b.WriteString("]}")
		return b.String()
	}
	// Page 1 is full of run dirs, so the sweep must read page 2.
	var first []art
	for i := 0; i < 100; i++ {
		first = append(first, art{9000 + i, fmt.Sprintf("runs-%d-1", 800+i), 800 + i, false})
	}
	second := []art{
		{1, "engine-500", 500, false},        // this run
		{2, "engine-101", 101, false},        // succeeded: deleted
		{3, "runs-101-1", 101, false},        // run dirs stay
		{4, "unpublished-101-1", 101, false}, // the next tick needs it
		{5, "audit-tree", 101, false},        // EXTRA_HANDOFFS: deleted
		{6, "engine-102", 102, false},        // failed 10 minutes ago: kept
		{7, "engine-103", 103, false},        // failed 2 hours ago: deleted
		{8, "engine-104", 104, false},        // still running
		{9, "engine-105", 105, false},        // another workflow's run
		{10, "engine-106", 106, true},        // expired already
		{11, "engine-999", 107, false},       // name does not match its run
		{12, "engine-108", 108, false},       // run lookup fails
		{13, "audit-tree", 103, false},       // failed 2 hours ago: deleted
		{14, "other-tree", 101, false},       // not a listed handoff
	}
	runs := map[int]string{
		101: `{"status":"completed","conclusion":"success","path":".github/workflows/diel.yml","updated_at":"` + ago(5*time.Minute) + `"}`,
		102: `{"status":"completed","conclusion":"failure","path":".github/workflows/diel.yml","updated_at":"` + ago(10*time.Minute) + `"}`,
		103: `{"status":"completed","conclusion":"failure","path":".github/workflows/diel.yml","updated_at":"` + ago(2*time.Hour) + `"}`,
		104: `{"status":"in_progress","conclusion":null,"path":".github/workflows/diel.yml","updated_at":"` + ago(3*time.Hour) + `"}`,
		105: `{"status":"completed","conclusion":"success","path":".github/workflows/other.yml","updated_at":"` + ago(time.Hour) + `"}`,
		107: `{"status":"completed","conclusion":"success","path":".github/workflows/diel.yml","updated_at":"` + ago(time.Hour) + `"}`,
	}
	files := map[string]string{"page-1.json": page(first), "page-2.json": page(second)}
	for id, body := range runs {
		files[fmt.Sprintf("run-%d.json", id)] = body
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sweep := func() string {
		t.Helper()
		cmd := exec.Command("bash", "-c", script)
		cmd.Env = []string{
			"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
			"FAKE_GH=" + dir, "RUNNER_TEMP=" + dir, "GH_TOKEN=placeholder",
			"GITHUB_REPOSITORY=o/r", "GITHUB_RUN_ID=500",
			"GITHUB_WORKFLOW_REF=o/r/.github/workflows/diel.yml@refs/heads/main",
			"KEEP_FAILED_MINUTES=60", "EXTRA_HANDOFFS=audit-tree",
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("the sweep failed the tick: %v\n%s", err, out)
		}
		return string(out)
	}
	out := sweep()
	got, _ := os.ReadFile(filepath.Join(dir, "deleted"))
	deleted := strings.Fields(string(got))
	sort.Strings(deleted)
	if want := []string{"13", "2", "5", "7"}; strings.Join(deleted, " ") != strings.Join(want, " ") {
		t.Fatalf("deleted %v, want %v\n%s", deleted, want, out)
	}
	if pages, _ := os.ReadFile(filepath.Join(dir, "pages")); strings.Join(strings.Fields(string(pages)), " ") != "1 2" {
		t.Fatalf("read pages %q, want 1 and 2", pages)
	}
	if !strings.Contains(out, "deleted 4 spent handoff artifact(s)") {
		t.Fatalf("no summary line:\n%s", out)
	}
	// A broken API (or a token without actions: write) only warns.
	if err := os.WriteFile(filepath.Join(dir, "fail"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if out := sweep(); !strings.Contains(out, "::warning title=Handoff sweep::") {
		t.Fatalf("a failing sweep must warn:\n%s", out)
	}
}

// SG-3: the run job's token only reads, so a skill there pushes nothing. The
// publish job, which runs no skill and names no skill or model secret, takes
// the run job's commits as a bundle, runs only the engine the engine job
// built, and `diel publish` vets the bundle before it pushes. The dispatch
// job runs after it, on the branch as published.
func TestPublishJobHoldsTheWriteToken(t *testing.T) {
	wf := shippedWorkflow(t)
	run := jobBody(t, wf, "run")
	if !strings.Contains(run, "    # diel:run-token begin\n    permissions:\n      contents: read\n") ||
		!strings.Contains(run, "      DIEL_PUBLISH: defer\n") || !strings.Contains(run, "      bundle: ${{ steps.bundle.outputs.unpublished }}\n") {
		t.Fatal("the run job must read only, defer its pushes and hand its bundle on")
	}
	if !strings.Contains(wf, "\npermissions:\n  contents: read\n") {
		t.Fatal("the workflow default token must only read")
	}
	pub := jobBody(t, wf, "publish")
	for _, want := range []string{
		"    needs: [engine, run]\n",
		"needs.run.outputs.bundle == 'true'",
		"persist-credentials: false",
		`echo "$ENGINE_SHA256  $IN/diel" | sha256sum -c -`,
		"name: ${{ needs.run.outputs.artifact }}",
		`git ls-files -z -- .diel | xargs -0 -r git update-index --skip-worktree --`,
		`"$RUNNER_TEMP/diel-bin" publish "$RUNNER_TEMP/run-commits/unpublished.bundle"`,
	} {
		if !strings.Contains(pub, want) {
			t.Fatalf("publish job lacks %q", want)
		}
	}
	if !strings.Contains(run, "      artifact: unpublished-${{ github.run_id }}-${{ github.run_attempt }}\n") {
		t.Fatal("the run job must name its bundle artifact as an output")
	}
	// A re-run of the failed publish job has a new run_attempt: it must take
	// the artifact name from the run job, never build it from its own attempt.
	if strings.Contains(pub, "github.run_attempt") || strings.Contains(pub, "GITHUB_RUN_ATTEMPT") || strings.Contains(jobBody(t, wf, "publish-cleanup"), "run_attempt") {
		t.Fatal("the publish jobs build the artifact name from their own attempt")
	}
	for _, banned := range []string{"actions/cache", "setup-go", "omp", "ANTHROPIC", "OPENAI", "DIEL_SOURCE_TOKEN", "DIEL_UPDATE_TOKEN", "GH_GLOBAL", "GH_OPERATOR_TOKEN", "DIEL_OUTBOUND_KEY", "diel:skill-secrets", "run-due", "go build"} {
		if strings.Contains(pub, banned) {
			t.Fatalf("the publish job must not hold or run %q", banned)
		}
	}
	if !strings.Contains(jobBody(t, wf, "dispatch"), "    needs: [run, publish, prs]\n") {
		t.Fatal("the dispatch job must run after the publish and prs jobs")
	}
	if strings.Contains(wf, "VISIBILITY NOTE") || strings.Contains(wf, "private for now") {
		t.Fatal("the workflow still says the engine repo is private")
	}
}

// The prs job opens and merges pull requests with a write token, on its own
// runner: it runs no skill, holds no model, source, update or outbound key,
// and runs only the engine the engine job built, checked by its sha256. The
// run job's token writes nothing.
func TestPRsJobHoldsThePullRequestToken(t *testing.T) {
	wf := shippedWorkflow(t)
	prs := jobBody(t, wf, "prs")
	for _, want := range []string{"    needs: [engine, run, publish]\n", "      contents: write\n      pull-requests: write\n", "persist-credentials: false", "sha256sum -c -", "diel-bin\" publish --prs", "TELEGRAM_APPROVER_IDS"} {
		if !strings.Contains(prs, want) {
			t.Fatalf("the prs job is missing %q", want)
		}
	}
	for _, banned := range []string{"actions/cache", "setup-go", "omp", "ANTHROPIC", "OPENAI", "DIEL_SOURCE_TOKEN", "DIEL_UPDATE_TOKEN", "GH_GLOBAL", "GH_OPERATOR_TOKEN", "DIEL_OUTBOUND_KEY", "diel:skill-secrets", "run-due", "go build", "actions: write", "workflows:"} {
		if strings.Contains(prs, banned) {
			t.Fatalf("the prs job must not hold or run %q", banned)
		}
	}
	run := jobBody(t, wf, "run")
	for _, w := range []string{"contents: write", "pull-requests: write"} {
		if strings.Contains(run, w) {
			t.Fatalf("the run job holds %s", w)
		}
	}
}
