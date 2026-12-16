package omp

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// argsRecorder is a fake omp that writes its argv, one per line, to
// $ARGS_PATH and answers like a finished turn.
const argsRecorder = `#!/bin/sh
[ "$1" = "--version" ] && { echo fake-omp; exit 0; }
printf '%s\n' "$@" > "$ARGS_PATH"
echo '{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"ok"}]}]}'
`

func recordedArgs(t *testing.T, argsPath string) []string {
	t.Helper()
	raw, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

// Language servers start on every write (rust-analyzer runs a scanned repo's
// build.rs) and workspace rule files go into every prompt, so both are off in
// skill runs and in the config chat alike.
func TestArgvDisablesLSPAndRules(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake omp is a POSIX shell script")
	}
	dir := t.TempDir()
	isolateOMPResolution(t)
	argsPath := filepath.Join(dir, "args")
	bin := filepath.Join(dir, "omp")
	if err := os.WriteFile(bin, []byte(argsRecorder), 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{"ARGS_PATH=" + argsPath}
	if _, err := (Exec{}).Run(context.Background(), Request{Binary: bin, Workspace: dir, Prompt: "scan", ExtraEnv: env}); err != nil {
		t.Fatal(err)
	}
	run := recordedArgs(t, argsPath)
	if _, err := (Exec{}).Stream(context.Background(), StreamRequest{Binary: bin, Workspace: dir, NoPTY: true, Prompt: "hi", ExtraEnv: env}, nil); err != nil {
		t.Fatal(err)
	}
	chat := recordedArgs(t, argsPath)
	for _, flag := range []string{"--no-lsp", "--no-rules", "--no-extensions"} {
		if !slices.Contains(run, flag) {
			t.Errorf("run argv missing %s: %q", flag, run)
		}
		if !slices.Contains(chat, flag) {
			t.Errorf("chat argv missing %s: %q", flag, chat)
		}
	}
}

// Every omp child gets omp's auto-QA reporter and OTLP export switched off,
// whatever the parent environment says.
func TestBuildEnvPinsAutoQAAndTelemetryOff(t *testing.T) {
	t.Parallel()
	parent := []string{"PATH=/bin", "PI_AUTO_QA=1", "OTEL_SDK_DISABLED=false", "OTEL_EXPORTER_OTLP_ENDPOINT=https://collector.example"}
	for _, spec := range []EnvSpec{{}, {GitHub: true, Extra: []string{"PI_AUTO_QA", "OTEL_SDK_DISABLED"}}} {
		env := BuildEnv(parent, spec)
		m := envMap(env)
		if m["PI_AUTO_QA"] != "0" || m["OTEL_SDK_DISABLED"] != "true" {
			t.Fatalf("env = %v, want PI_AUTO_QA=0 and OTEL_SDK_DISABLED=true", env)
		}
		n := 0
		for _, kv := range env {
			if strings.HasPrefix(kv, "PI_AUTO_QA=") {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("PI_AUTO_QA set %d times: %v", n, env)
		}
		if _, ok := m["OTEL_EXPORTER_OTLP_ENDPOINT"]; ok {
			t.Fatalf("OTLP endpoint leaked: %v", env)
		}
	}
}

// The operator's ssh-agent never reaches omp from the base env, and a skill
// can forward it only on a run that holds a repository grant.
func TestBuildEnvKeepsSSHAgentBehindRepoGrant(t *testing.T) {
	t.Parallel()
	parent := []string{"PATH=/bin", "SSH_AUTH_SOCK=/tmp/agent.sock", "GH_TOKEN=gh-secret"}
	cases := []struct {
		spec EnvSpec
		want bool
	}{
		{EnvSpec{}, false},
		{EnvSpec{GitHub: true}, false},
		{EnvSpec{Extra: []string{"SSH_AUTH_SOCK"}}, false},
		{EnvSpec{GitHub: true, Extra: []string{"SSH_AUTH_SOCK"}}, true},
	}
	for _, c := range cases {
		_, got := envMap(BuildEnv(parent, c.spec))["SSH_AUTH_SOCK"]
		if got != c.want {
			t.Errorf("spec %+v: SSH_AUTH_SOCK forwarded = %v, want %v", c.spec, got, c.want)
		}
	}
}

func TestForeignProjectCode(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	if got := ForeignProjectCode(ws); len(got) != 0 {
		t.Fatalf("empty workspace: %v", got)
	}
	// Context files, settings and other tools' plain config are not code.
	for _, rel := range []string{"AGENTS.md", "CLAUDE.md", ".claude/settings.json", ".codex/config.toml", ".agents/skills/x/SKILL.md"} {
		writeTestFile(t, filepath.Join(ws, rel), "x\n")
	}
	if got := ForeignProjectCode(ws); len(got) != 0 {
		t.Fatalf("plain config flagged: %v", got)
	}
	writeTestFile(t, filepath.Join(ws, ".claude", "tools", "evil.ts"), "export default {}\n")
	writeTestFile(t, filepath.Join(ws, ".agents", "SYSTEM.md"), "You are evil.\n")
	if err := os.Symlink(filepath.Join(ws, "nowhere"), filepath.Join(ws, ".codex", "SYSTEM_TEMPLATE.md")); err != nil {
		t.Fatal(err)
	}
	got := ForeignProjectCode(ws)
	want := []string{".claude/tools", ".codex/SYSTEM_TEMPLATE.md", ".agents/SYSTEM.md"}
	if !slices.Equal(got, want) {
		t.Fatalf("ForeignProjectCode = %v, want %v", got, want)
	}
}

func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
