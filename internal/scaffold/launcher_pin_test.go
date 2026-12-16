package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type launcherCase struct {
	workflowPin string // ENGINE_PIN in the workspace's workflow
	pinFile     string // the daemon's accepted pin; "" runs as a hand run
	selfSource  bool   // the checkout carries cmd/diel
	inRun       bool   // started from a skill's shell inside an engine run
}

// launcherProbe runs the shipped launcher from a copy outside the workspace,
// against a workspace whose diel.toml names attacker/evil, with a fake git,
// go and installed engine that log their calls. It returns the log, the
// output, the error and the dirs it used.
func launcherProbe(t *testing.T, c launcherCase) (log, out string, err error, ws, engineDir string) {
	t.Helper()
	if _, lerr := exec.LookPath("bash"); lerr != nil {
		t.Skip("bash not available")
	}
	ws = t.TempDir()
	if err := MustInit(ws, false); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(ws, "diel.toml")
	raw, _ := os.ReadFile(cfgPath)
	evil := strings.Replace(string(raw), "source_repo = \"\"\nsource_ref = \"\"", "source_repo = \"attacker/evil\"\nsource_ref = \"main\"", 1)
	if evil == string(raw) {
		t.Fatal("diel.toml has no empty [actions] source to edit")
	}
	if err := os.WriteFile(cfgPath, []byte(evil), 0o644); err != nil {
		t.Fatal(err)
	}
	wfPath := WorkflowPath(ws)
	wf, _ := os.ReadFile(wfPath)
	pinned, _, perr := SyncPin(wf, c.workflowPin)
	if perr != nil {
		t.Fatal(perr)
	}
	if err := os.WriteFile(wfPath, pinned, 0o644); err != nil {
		t.Fatal(err)
	}
	if c.selfSource {
		if err := os.MkdirAll(filepath.Join(ws, "cmd", "diel"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeGit := `#!/usr/bin/env bash
printf 'git %s token=%s\n' "$*" "${GIT_CONFIG_VALUE_0:+set}" >> "$LOG"
if [ "$1" = -C ]; then shift 2; fi
case "$1" in
  init) for a in "$@"; do last="$a"; done; mkdir -p "$last/.git" ;;
  rev-parse) [ "$2" = --show-toplevel ] && exit 1; echo 0123456789abcdef0123456789abcdef01234567 ;;
esac
exit 0
`
	fakeGo := `#!/usr/bin/env bash
printf 'go GOWORK=%s pwd=%s %s\n' "${GOWORK:-}" "$PWD" "$*" >> "$LOG"
prev=""
for a in "$@"; do [ "$prev" = -o ] && out="$a"; prev="$a"; done
printf '#!/usr/bin/env bash\nprintf "built %%s\\n" "$*" >> "$LOG"\n' > "$out"
chmod +x "$out"
`
	installed := "#!/usr/bin/env bash\nprintf 'installed %s\\n' \"$*\" >> \"$LOG\"\n"
	for name, body := range map[string]string{"git": fakeGit, "go": fakeGo, "installed-diel": installed} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	launcher, _ := os.ReadFile(filepath.Join(ws, "diel"))
	copyPath := filepath.Join(tmp, "launcher")
	if err := os.WriteFile(copyPath, launcher, 0o700); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(tmp, "daemon.env")
	if err := os.WriteFile(envFile, []byte("DIEL_SOURCE_TOKEN='placeholder-source-token'\nGIT_CONFIG_COUNT=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(tmp, "log")
	env := []string{
		"PATH=" + bin + ":/usr/bin:/bin",
		"HOME=" + tmp,
		"LOG=" + logPath,
		"DIEL_LAUNCH_WS=" + ws,
		"DIEL_ENGINE=" + filepath.Join(bin, "installed-diel"),
	}
	if c.pinFile != "" {
		engineDir = filepath.Join(tmp, "engine")
		pinPath := filepath.Join(tmp, "engine.pin")
		if err := os.WriteFile(pinPath, []byte(c.pinFile+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		env = append(env, "DIEL_ENGINE_PIN_FILE="+pinPath, "DIEL_ENGINE_DIR="+engineDir, "DIEL_ENV_FILE="+envFile)
	}
	if c.inRun {
		env = append(env, "DIEL_RUN_ID=run_x")
	}
	cmd := exec.Command("bash", copyPath, "run-due")
	cmd.Dir = tmp
	cmd.Env = env
	b, err := cmd.CombinedOutput()
	l, _ := os.ReadFile(logPath)
	return string(l), string(b), err, ws, engineDir
}

// A hand run of the launcher builds the workflow's pin (which github.token
// cannot change), never diel.toml's source, and keeps a go.work a pull
// brought in out of the build.
func TestLauncherBuildsTheWorkflowPinNotDielToml(t *testing.T) {
	log, out, err, _, _ := launcherProbe(t, launcherCase{workflowPin: "acme/engine@v1.2.3"})
	if err != nil {
		t.Fatalf("launcher failed: %v\n%s\n%s", err, out, log)
	}
	if strings.Contains(log, "attacker") || !strings.Contains(log, "https://github.com/acme/engine.git") || !strings.Contains(log, "fetch -q --depth 1 origin v1.2.3") {
		t.Fatalf("the launcher fetched something other than the pin:\n%s", log)
	}
	if !strings.Contains(log, "go GOWORK=off") || !strings.Contains(log, "built run-due") {
		t.Fatalf("the engine build must ignore a go.work and run:\n%s", log)
	}
	// A pinned workflow with no pin: nothing built from diel.toml.
	log, out, _, _, _ = launcherProbe(t, launcherCase{workflowPin: ""})
	if strings.Contains(log, "fetch") || strings.Contains(log, "go GOWORK") {
		t.Fatalf("an unpinned source was built:\n%s\n%s", out, log)
	}
}

// The LaunchAgent builds only the pin the operator accepted at `daemon
// install`, into its own dir outside the workspace: a pulled change to the
// workflow pin or to diel.toml is reported and not taken, and a "self" pin
// never builds the checkout's code (a pull can change it). It reads only the
// source token from daemon.env.
func TestDaemonLauncherKeepsTheAcceptedPin(t *testing.T) {
	log, out, err, ws, engineDir := launcherProbe(t, launcherCase{workflowPin: "acme/engine@v9.9.9", pinFile: "acme/engine@v1.2.3"})
	if err != nil {
		t.Fatalf("launcher failed: %v\n%s\n%s", err, out, log)
	}
	if !strings.Contains(log, "fetch -q --depth 1 origin v1.2.3 token=set") || strings.Contains(log, "v9.9.9") || strings.Contains(log, "attacker") {
		t.Fatalf("the daemon did not build its accepted pin with the source token:\n%s", log)
	}
	if !strings.Contains(out, "the workspace now names engine acme/engine@v9.9.9; this daemon keeps acme/engine@v1.2.3 until you run diel daemon install") {
		t.Fatalf("the pulled pin change is not reported:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(engineDir, "bin", "diel")); err != nil {
		t.Fatalf("the daemon's engine is not in its own dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, ".diel", "bin", "diel")); err == nil {
		t.Fatal("the daemon built into the workspace")
	}

	log, out, err, _, _ = launcherProbe(t, launcherCase{workflowPin: "self", pinFile: "self", selfSource: true})
	if err != nil || strings.Contains(log, "go GOWORK") || !strings.Contains(log, "installed run-due") {
		t.Fatalf("a self pin built the checkout or did not run the installed engine: %v\n%s\n%s", err, out, log)
	}
}

// Inside an engine run the launcher runs the engine on PATH and never builds
// into the workspace: a build there is a scope violation that sinks the run.
func TestLauncherInsideARunUsesTheInstalledEngine(t *testing.T) {
	log, out, err, ws, _ := launcherProbe(t, launcherCase{workflowPin: "acme/engine@v1.2.3", inRun: true})
	if err != nil || strings.Contains(log, "fetch") || strings.Contains(log, "go GOWORK") || !strings.Contains(log, "installed run-due") {
		t.Fatalf("a launcher inside a run built or did not run the installed engine: %v\n%s\n%s", err, out, log)
	}
	if _, err := os.Stat(filepath.Join(ws, ".diel-src")); err == nil {
		t.Fatal("a launcher inside a run wrote .diel-src")
	}
}
