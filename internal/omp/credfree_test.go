package omp

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeGHRun runs a fake omp that calls a fake gh on PATH, as a skill's shell
// does, and returns the env gh was started with. The operator's HOME has no
// ~/.omp, so the isolated-home redirect does not apply and the run keeps the
// operator's real HOME, the case where a stored gh login stays reachable.
func fakeGHRun(t *testing.T, spec EnvSpec, extra ...string) map[string]string {
	t.Helper()
	dir := t.TempDir()
	isolateOMPResolution(t)
	opHome := t.TempDir()
	opCfg := filepath.Join(opHome, ".config")
	if err := os.MkdirAll(filepath.Join(opCfg, "gh"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", opHome)
	t.Setenv("XDG_CONFIG_HOME", opCfg)
	t.Setenv("SSH_AUTH_SOCK", "/tmp/operator-agent.sock")
	t.Setenv("GH_CONFIG_DIR", filepath.Join(opCfg, "gh"))

	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	seen := filepath.Join(dir, "gh.env")
	gh := "#!/bin/sh\nenv > \"$SEEN_FILE\"\nif [ -d \"$GH_CONFIG_DIR\" ]; then ls -A \"$GH_CONFIG_DIR\" > \"$SEEN_FILE.cfg\"; fi\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	omp := filepath.Join(dir, "omp")
	script := `#!/bin/sh
[ "$1" = "--version" ] && { echo fake-omp; exit 0; }
gh auth status
echo '{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"ok"}]}]}'
`
	if err := os.WriteFile(omp, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := (Exec{}).Run(context.Background(), Request{
		Binary: omp, Workspace: dir, Prompt: "x", EnvSpec: spec,
		ExtraEnv: append([]string{"SEEN_FILE=" + seen}, extra...),
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(seen)
	if err != nil {
		t.Fatalf("fake gh did not run: %v", err)
	}
	m := map[string]string{"opHome": opHome, "opCfg": opCfg}
	for k, v := range envMap(strings.Split(string(raw), "\n")) {
		m[k] = v
	}
	// What gh found in its config dir, when that dir existed as it ran.
	if listing, err := os.ReadFile(seen + ".cfg"); err == nil {
		m["cfgSeen"], m["cfgListing"] = "1", string(listing)
	}
	return m
}

func TestLocalOutboundOffGivesGhAndGitAnEmptyConfigHome(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "") // a CI runner sets it; this test is about a local run
	t.Setenv(ReadTokenEnv, "test-read-token")
	m := fakeGHRun(t, EnvSpec{Providers: []string{"anthropic"}, GitHub: true, NoOutbound: true})
	if m["GH_TOKEN"] != "test-read-token" {
		t.Errorf("GH_TOKEN = %q, want the read token from %s", m["GH_TOKEN"], ReadTokenEnv)
	}
	cfg := m["GH_CONFIG_DIR"]
	if cfg == "" || strings.HasPrefix(cfg, m["opHome"]) || strings.HasPrefix(cfg, m["opCfg"]) {
		t.Fatalf("GH_CONFIG_DIR = %q, want a dir outside the operator's home", cfg)
	}
	if x := m["XDG_CONFIG_HOME"]; x == "" || x == m["opCfg"] {
		t.Fatalf("XDG_CONFIG_HOME = %q, still the operator's %q", x, m["opCfg"])
	}
	for k, want := range map[string]string{
		"GIT_CONFIG_GLOBAL":   os.DevNull,
		"GIT_CONFIG_NOSYSTEM": "1",
		"GH_PROMPT_DISABLED":  "1",
		"GIT_TERMINAL_PROMPT": "0",
	} {
		if m[k] != want {
			t.Errorf("%s = %q, want %q", k, m[k], want)
		}
	}
	if m["SSH_AUTH_SOCK"] != "" {
		t.Errorf("SSH_AUTH_SOCK reached the child: %q", m["SSH_AUTH_SOCK"])
	}
	if !strings.Contains(m["GIT_SSH_COMMAND"], "-F "+os.DevNull) || !strings.Contains(m["GIT_SSH_COMMAND"], "IdentityAgent=none") ||
		!strings.Contains(m["GIT_SSH_COMMAND"], "IdentityFile=none") {
		t.Errorf("GIT_SSH_COMMAND = %q, want ssh without the operator's config, keys or agent", m["GIT_SSH_COMMAND"])
	}
	if m["cfgSeen"] != "1" || strings.TrimSpace(m["cfgListing"]) != "" {
		t.Errorf("gh's config dir should exist and start empty: seen %q, holds %q", m["cfgSeen"], m["cfgListing"])
	}
	if _, err := os.Stat(cfg); !os.IsNotExist(err) {
		t.Errorf("per-run config dir %q outlived the run (stat err %v)", cfg, err)
	}
}

// ChildEnvWithCleanup keeps the empty config home until its cleanup runs, for a
// caller that starts processes with the env (the runner's MCP probe); ChildEnv
// only reads it, so its dir is already gone.
func TestChildEnvWithCleanupKeepsTheConfigHomeUntilCleanup(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	isolateOMPResolution(t)
	req := Request{EnvSpec: EnvSpec{Providers: []string{"anthropic"}, GitHub: true, NoOutbound: true}}
	env, cleanup, err := ChildEnvWithCleanup(req)
	if err != nil {
		t.Fatal(err)
	}
	dir := envMap(env)["GH_CONFIG_DIR"]
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		t.Fatalf("GH_CONFIG_DIR %q should exist before cleanup (stat err %v)", dir, err)
	}
	cleanup()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("GH_CONFIG_DIR %q outlived cleanup (stat err %v)", dir, err)
	}
	read := envMap(ChildEnv(req))["GH_CONFIG_DIR"]
	if read == "" {
		t.Fatal("ChildEnv should still report the config home it would use")
	}
	if _, err := os.Stat(read); !os.IsNotExist(err) {
		t.Errorf("ChildEnv left its config home %q behind (stat err %v)", read, err)
	}
}

func TestLocalOutboundOnKeepsTheOperatorsConfig(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "") // a CI runner sets it; this test is about a local run
	m := fakeGHRun(t, EnvSpec{Providers: []string{"anthropic"}, GitHub: true})
	if m["XDG_CONFIG_HOME"] != m["opCfg"] {
		t.Errorf("XDG_CONFIG_HOME = %q, want the operator's %q", m["XDG_CONFIG_HOME"], m["opCfg"])
	}
	for _, k := range []string{"GIT_CONFIG_GLOBAL", "GH_PROMPT_DISABLED", "GIT_SSH_COMMAND"} {
		if m[k] != "" {
			t.Errorf("%s = %q with outbound on", k, m[k])
		}
	}
}

func TestOutboundOffOnActionsKeepsTheJobConfig(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	m := fakeGHRun(t, EnvSpec{Providers: []string{"anthropic"}, GitHub: true, NoOutbound: true})
	if m["XDG_CONFIG_HOME"] != m["opCfg"] || m["GIT_CONFIG_GLOBAL"] != "" {
		t.Errorf("Actions run got a scrubbed config: XDG_CONFIG_HOME=%q GIT_CONFIG_GLOBAL=%q", m["XDG_CONFIG_HOME"], m["GIT_CONFIG_GLOBAL"])
	}
}

// The runner pins GH_CONFIG_DIR through ExtraEnv for a sandboxed run; that pin
// outranks the per-run empty dir.
func TestRunnerPinnedGhConfigDirWins(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "") // a CI runner sets it; this test is about a local run
	pin := t.TempDir()
	m := fakeGHRun(t, EnvSpec{Providers: []string{"anthropic"}, GitHub: true, NoOutbound: true}, "GH_CONFIG_DIR="+pin)
	if m["GH_CONFIG_DIR"] != pin {
		t.Errorf("GH_CONFIG_DIR = %q, want the pinned %q", m["GH_CONFIG_DIR"], pin)
	}
}

// With the real gh and an empty config home, the operator's stored login is
// not found. Skipped without gh; it needs no login to run, it asserts the
// scrubbed env never authenticates.
func TestRealGhIsLoggedOutWithTheEmptyConfigHome(t *testing.T) {
	t.Parallel()
	ghPath, err := exec.LookPath("gh")
	if err != nil {
		t.Skip("gh not installed")
	}
	dir := t.TempDir()
	env := []string{"PATH=" + filepath.Dir(ghPath) + ":/usr/bin:/bin", "HOME=" + os.Getenv("HOME")}
	env = append(env, emptyConfigEnv(dir)...)
	cmd := exec.Command(ghPath, "auth", "status")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("gh auth status succeeded with an empty config home:\n%s", out)
	}
	if !strings.Contains(string(out), "not logged in") && !strings.Contains(string(out), "gh auth login") {
		t.Fatalf("unexpected gh failure: %s", out)
	}
}
