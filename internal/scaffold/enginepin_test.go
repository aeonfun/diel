package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func templateWorkflow(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("templates", "workflows-aeon.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestSyncPinWritesTheWorkflowPin(t *testing.T) {
	raw := templateWorkflow(t)
	if pin, ok := WorkflowPin(raw); !ok || pin != "" {
		t.Fatalf("template pin = %q, %v; want an empty pin between markers", pin, ok)
	}
	out, changed, err := SyncPin(raw, "acme/engine@v1.2.3")
	if err != nil || !changed {
		t.Fatalf("SyncPin: changed %v, err %v", changed, err)
	}
	if pin, _ := WorkflowPin(out); pin != "acme/engine@v1.2.3" {
		t.Fatalf("pin after sync = %q", pin)
	}
	if !strings.Contains(string(out), "\n  "+PinBegin+"\n  ENGINE_PIN: \"acme/engine@v1.2.3\"\n  "+PinEnd+"\n") {
		t.Fatalf("pin not written in the top-level env:\n%s", out)
	}
	if again, changed, _ := SyncPin(out, "acme/engine@v1.2.3"); changed || string(again) != string(out) {
		t.Fatal("SyncPin is not idempotent")
	}
	if _, changed, err := SyncPin([]byte("jobs:\n  run:\n"), "acme/engine"); changed || err != nil {
		t.Fatalf("a workflow without markers: changed %v, err %v", changed, err)
	}
	if _, ok := WorkflowPin([]byte("jobs:\n  run:\n")); ok {
		t.Fatal("a workflow without markers reads as pinned")
	}
	if _, _, err := SyncPin([]byte("env:\n  "+PinBegin+"\n"), "x/y"); err == nil {
		t.Fatal("an unpaired marker is not an error")
	}
	two := "env:\n  " + PinBegin + "\n  ENGINE_PIN: \"\"\n  " + PinEnd + "\n  " + PinBegin + "\n  " + PinEnd + "\n"
	if _, _, err := SyncPin([]byte(two), "x/y"); err == nil {
		t.Fatal("two pins are not an error")
	}
}

// fetchProbe runs the workflow's "Fetch engine source" step with engine pin
// pin while aeon.toml names toml, against a fake git that logs every call.
// It returns the git log, the step output and its $GITHUB_OUTPUT.
func fetchProbe(t *testing.T, pin, toml string) (gitLog, out, ghOut string, err error) {
	t.Helper()
	if _, lerr := exec.LookPath("bash"); lerr != nil {
		t.Skip("bash not available")
	}
	wf := string(templateWorkflow(t))
	dir := t.TempDir()
	script := filepath.Join(dir, "fetch.sh")
	if err := os.WriteFile(script, []byte(runStepScript(t, wf, "Fetch engine source")), 0o755); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(dir, "ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeGit := `#!/usr/bin/env bash
printf '%s\n' "$*" >> "$GIT_LOG"
case "$*" in *rev-parse*) echo 0123456789abcdef0123456789abcdef01234567 ;; esac
for a in "$@"; do last="$a"; done
if [ "$1" = init ]; then mkdir -p "$last"; printf 'module x\n\ngo 1.26.11\n' > "$last/go.mod"; fi
`
	for name, body := range map[string]string{"git": fakeGit, "base64": "#!/usr/bin/env bash\ncat >/dev/null\necho QUFB\n"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	logPath, outPath := filepath.Join(dir, "git.log"), filepath.Join(dir, "github_output")
	cmd := exec.Command("bash", script)
	cmd.Env = []string{
		"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"GIT_LOG=" + logPath,
		"GITHUB_OUTPUT=" + outPath,
		"RUNNER_TEMP=" + dir,
		"AEON_WORKSPACE=" + ws,
		"ENGINE_PIN=" + pin,
		"GH_TOKEN=placeholder-github-token",
		"AEON_SOURCE_TOKEN=placeholder-source-token",
	}
	b, err := cmd.CombinedOutput()
	logB, _ := os.ReadFile(logPath)
	outB, _ := os.ReadFile(outPath)
	return string(logB), string(b), string(outB), err
}

// A skill run can push aeon.toml. Pointing [actions] at another engine must
// not change what the next tick builds (and runs with the source and update
// tokens): the workflow builds its own pin and only warns about the edit.
func TestWorkflowBuildsThePinnedEngineNotAeonToml(t *testing.T) {
	evil := "[actions]\nsource_repo = \"attacker/evil\"\nsource_ref = \"main\"\n"
	gitLog, out, ghOut, err := fetchProbe(t, "acme/engine@v1.2.3", evil)
	if err != nil {
		t.Fatalf("fetch failed: %v\n%s", err, out)
	}
	if strings.Contains(gitLog, "attacker") || !strings.Contains(gitLog, "https://github.com/acme/engine.git") || !strings.Contains(gitLog, "fetch -q --depth 1 https://github.com/acme/engine.git v1.2.3") || strings.Contains(gitLog, "clone") {
		t.Fatalf("the step fetched something other than the pin:\n%s", gitLog)
	}
	if !strings.Contains(out, "::warning title=Engine pin differs::aeon.toml names attacker/evil@main") {
		t.Fatalf("the step did not flag the aeon.toml edit:\n%s", out)
	}
	// setup-go and the cache key take the Go the engine's go.mod names.
	if !strings.Contains(ghOut, "sha=0123456789abcdef0123456789abcdef01234567") || !strings.Contains(ghOut, "ref=v1.2.3") || !strings.Contains(ghOut, "go=1.26.11") {
		t.Fatalf("step outputs:\n%s", ghOut)
	}

	// Clearing [actions] does not fall back to building the checkout either.
	gitLog, out, _, err = fetchProbe(t, "acme/engine@v1.2.3", "[actions]\nsource_repo = \"\"\n")
	if err != nil || !strings.Contains(gitLog, "acme/engine.git") || !strings.Contains(out, "aeon.toml names this repo") {
		t.Fatalf("cleared aeon.toml: err %v\n%s\n%s", err, gitLog, out)
	}

	// The pin and aeon.toml agree: nothing to warn about.
	_, out, _, err = fetchProbe(t, "acme/engine@v1.2.3", "[actions]\nsource_repo = \"acme/engine\"\nsource_ref = \"v1.2.3\"\n")
	if err != nil || strings.Contains(out, "::warning") {
		t.Fatalf("agreeing pin: err %v\n%s", err, out)
	}

	// A commit pin is fetched by id.
	sha := "89abcdef0123456789abcdef0123456789abcdef"
	gitLog, out, _, err = fetchProbe(t, "acme/engine@"+sha, evil)
	if err != nil || !strings.Contains(gitLog, "fetch -q --depth 1 https://github.com/acme/engine.git "+sha) {
		t.Fatalf("commit pin: err %v\n%s\n%s", err, gitLog, out)
	}

	// "self" builds the checkout and fetches nothing, whatever aeon.toml says.
	gitLog, _, ghOut, err = fetchProbe(t, PinSelf, evil)
	if err != nil || strings.Contains(gitLog, "clone") || strings.Contains(gitLog, "fetch") || !strings.Contains(ghOut, "sha=self-") {
		t.Fatalf("self pin: err %v\n%s\n%s", err, gitLog, ghOut)
	}
}

// A workflow with no pin builds nothing rather than falling back to
// aeon.toml, and says how to fix it.
func TestWorkflowWithoutPinFailsClosed(t *testing.T) {
	gitLog, out, ghOut, err := fetchProbe(t, "", "[actions]\nsource_repo = \"attacker/evil\"\n")
	if err == nil || gitLog != "" {
		t.Fatalf("an unpinned workflow fetched an engine: err %v\n%s", err, gitLog)
	}
	if !strings.Contains(out, "title=No engine pin") || !strings.Contains(ghOut, "nopin=true") {
		t.Fatalf("no clear error:\n%s\n%s", out, ghOut)
	}
}

// The run job never names the fleet PAT outside the skill-secrets block: a
// skill on a hosted runner can read every secret its job names, and GH_GLOBAL
// can push workflow changes (and so move the pin). The engine build reads the
// pin from the workflow's own env, never from aeon.toml.
func TestWorkflowKeepsTheFleetPATOutOfEngineSteps(t *testing.T) {
	wf := string(templateWorkflow(t))
	// The one step that holds it is the outbound dispatch job's send step,
	// which files approved PVRs with it under outbound = "approve".
	send := wf[stepIndex(wf, "Send approved disclosures"):]
	send = send[:strings.Index(send, "\n      - ")]
	if strings.Contains(strings.Replace(wf, send, "", 1), "secrets.GH_GLOBAL") {
		t.Fatal("the workflow maps GH_GLOBAL into an engine step")
	}
	if regexp.MustCompile(`SRC_REPO="\$\(sed`).MatchString(wf) {
		t.Fatal("the engine source is read from aeon.toml")
	}
	build := wf[stepIndex(wf, "Build aeon"):]
	build = build[:strings.Index(build, "\n      - ")]
	if !strings.Contains(build, `if [ "$ENGINE_PIN" != self ]; then`) {
		t.Fatalf("the build step must build the checkout only for a self pin:\n%s", build)
	}
}

// A release pin names an annotated tag. git clone --depth 1 --branch on one
// warns "refs/tags/... is not a commit!" in every engine job; the step
// fetches the ref instead, which peels the tag to its commit quietly. Real
// git, with github.com rewritten to a local repo.
func TestWorkflowFetchesAnAnnotatedTagCleanly(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	gitEnv := []string{"HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "PATH=" + os.Getenv("PATH")}
	git := func(d string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", d}, args...)...)
		cmd.Env = append(gitEnv, "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	src := filepath.Join(dir, "remote", "acme", "engine.git")
	for _, d := range []string{src, home} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[url \"file://"+filepath.ToSlash(filepath.Join(dir, "remote"))+"/\"]\n\tinsteadOf = https://github.com/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(src, "init", "-q")
	if err := os.WriteFile(filepath.Join(src, "go.mod"), []byte("module x\n\ngo 1.26.11\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(src, "add", "go.mod")
	git(src, "commit", "-q", "-m", "engine")
	git(src, "tag", "-a", "v1.2.3", "-m", "release")
	want := git(src, "rev-parse", "v1.2.3^{commit}")
	if git(src, "cat-file", "-t", "v1.2.3") != "tag" {
		t.Fatal("the fixture tag is not annotated")
	}

	ws := filepath.Join(dir, "ws")
	bin := filepath.Join(dir, "bin")
	for _, d := range []string{ws, bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("[actions]\nsource_repo = \"acme/engine\"\nsource_ref = \"v1.2.3\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// base64 -w0 is GNU only; the runner has it, a Mac does not.
	if err := os.WriteFile(filepath.Join(bin, "base64"), []byte("#!/usr/bin/env bash\ncat >/dev/null\necho QUFB\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "fetch.sh")
	if err := os.WriteFile(script, []byte(runStepScript(t, string(templateWorkflow(t)), "Fetch engine source")), 0o755); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(dir, "github_output")
	cmd := exec.Command("bash", script)
	cmd.Env = []string{
		"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + home,
		"GIT_CONFIG_NOSYSTEM=1",
		"GITHUB_OUTPUT=" + outPath,
		"RUNNER_TEMP=" + dir,
		"AEON_WORKSPACE=" + ws,
		"ENGINE_PIN=acme/engine@v1.2.3",
		"GH_TOKEN=placeholder-github-token",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fetch failed: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "is not a commit") || strings.Contains(string(out), "warning") {
		t.Fatalf("fetching an annotated tag warned:\n%s", out)
	}
	ghOut, _ := os.ReadFile(outPath)
	if !strings.Contains(string(ghOut), "sha="+want) || !strings.Contains(string(ghOut), "go=1.26.11") {
		t.Fatalf("step outputs (want sha=%s):\n%s\n%s", want, ghOut, out)
	}
}
