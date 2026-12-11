package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// isolateConfig points os.UserConfigDir at a temp dir on every OS, so a test
// never writes the operator's real daemon.env.
func isolateConfig(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	// LoadEnv loads nothing on Actions, where these tests also run.
	t.Setenv("GITHUB_ACTIONS", "")
	root, err := EnvRoot()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(root, home) {
		t.Fatalf("EnvRoot %s is outside the temp home %s", root, home)
	}
	return root
}

func TestWriteLoadEnvDoesNotOverride(t *testing.T) {
	isolateConfig(t)
	loadedKeys.Clear()
	t.Cleanup(loadedKeys.Clear)
	root := t.TempDir()
	t.Setenv("TELEGRAM_BOT_TOKEN", "tok-from-env")
	t.Setenv("TELEGRAM_CHAT_ID", "123")
	n, err := WriteEnv(root)
	if err != nil {
		t.Fatal(err)
	}
	if n < 2 {
		t.Fatalf("wrote %d keys", n)
	}
	st, err := os.Stat(EnvPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode().Perm())
	}
	t.Setenv("TELEGRAM_BOT_TOKEN", "keep-me")
	t.Setenv("TELEGRAM_CHAT_ID", "")
	if err := LoadEnv(root); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("TELEGRAM_BOT_TOKEN") != "keep-me" {
		t.Fatal("must not override existing env")
	}
	if os.Getenv("TELEGRAM_CHAT_ID") != "123" {
		t.Fatal("should fill unset keys")
	}
	// auth status names where a key came from: the filled key is daemon.env's,
	// the one the shell already had is not.
	if !FromDaemonEnv("TELEGRAM_CHAT_ID") || FromDaemonEnv("TELEGRAM_BOT_TOKEN") {
		t.Fatal("FromDaemonEnv must report exactly the keys LoadEnv set")
	}
}

// daemon.env lives outside the workspace, in a 0700 per-workspace dir under the
// user config dir, so a skill run in the workspace (or the daemon checkout)
// cannot read it by a relative path.
func TestEnvPathIsOutsideTheWorkspace(t *testing.T) {
	cfgRoot := isolateConfig(t)
	ws := t.TempDir()
	t.Setenv("SLACK_WEBHOOK_URL", "https://hooks.example.test/placeholder")
	if _, err := WriteEnv(ws); err != nil {
		t.Fatal(err)
	}
	path := EnvPath(ws)
	if !strings.HasPrefix(path, filepath.Join(cfgRoot)+string(filepath.Separator)) {
		t.Fatalf("EnvPath %s is not under %s", path, cfgRoot)
	}
	if strings.HasPrefix(path, ws) {
		t.Fatalf("EnvPath %s is inside the workspace", path)
	}
	if got := filepath.Base(filepath.Dir(path)); len(got) != 12 {
		t.Fatalf("workspace dir %q is not a 12-char hash", got)
	}
	st, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v, want 0700", st.Mode().Perm())
	}
	if _, err := os.Stat(LegacyEnvPath(ws)); !os.IsNotExist(err) {
		t.Fatalf("nothing should be written under the workspace: %v", err)
	}
	// The daemon checkout shares its operator workspace's file.
	if co := EnvPath(CheckoutDir(ws)); co != path {
		t.Fatalf("checkout EnvPath %s, want %s", co, path)
	}
	// Two workspaces never share a file.
	if other := EnvPath(t.TempDir()); other == path {
		t.Fatal("two workspaces share one daemon.env")
	}
}

// The in-workspace legacy daemon.env is never read or migrated, also from the
// daemon checkout: anything under the workspace can come from the repo. Only
// the file outside the workspace loads.
func TestLoadEnvNeverReadsTheLegacyFile(t *testing.T) {
	isolateConfig(t)
	ws := t.TempDir()
	legacy := filepath.Join(ws, ".diel", "daemon.env")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("TELEGRAM_BOT_TOKEN='placeholder-legacy-value'\nSLACK_WEBHOOK_URL=https://hooks.example.test/legacy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteEnvFile(ws, []byte("SLACK_WEBHOOK_URL=https://hooks.example.test/current\n")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TELEGRAM_BOT_TOKEN", "")
	t.Setenv("SLACK_WEBHOOK_URL", "")
	for _, dir := range []string{ws, CheckoutDir(ws)} {
		if err := LoadEnv(dir); err != nil {
			t.Fatal(err)
		}
	}
	if got := os.Getenv("TELEGRAM_BOT_TOKEN"); got != "" {
		t.Fatalf("a legacy key was loaded: %q", got)
	}
	if got := os.Getenv("SLACK_WEBHOOK_URL"); got != "https://hooks.example.test/current" {
		t.Fatalf("the real file's key did not load: %q", got)
	}
	if raw, _ := os.ReadFile(EnvPath(ws)); strings.Contains(string(raw), "legacy") {
		t.Fatalf("legacy keys were carried into the real file:\n%s", raw)
	}
}

func TestSecretValuesCoverEveryKey(t *testing.T) {
	isolateConfig(t)
	ws := t.TempDir()
	for _, k := range EnvKeys {
		t.Setenv(k, "")
	}
	if err := WriteEnvFile(ws, []byte("TELEGRAM_BOT_TOKEN='placeholder-from-file-a'\nOPENROUTER_API_KEY=placeholder-from-file-b\n# comment\n")); err != nil {
		t.Fatal(err)
	}
	vals := SecretValues(ws, []string{"XAI_API_KEY=placeholder-from-env-a", "PATH=/usr/bin", "TELEGRAM_BOT_TOKEN=placeholder-from-env-b"})
	for _, want := range []string{"placeholder-from-file-a", "placeholder-from-file-b", "placeholder-from-env-a", "placeholder-from-env-b"} {
		if !slices.Contains(vals, want) {
			t.Errorf("SecretValues lacks %q: %v", want, vals)
		}
	}
	if slices.Contains(vals, "/usr/bin") {
		t.Errorf("a non-daemon key leaked into SecretValues: %v", vals)
	}
}

func TestSecretPathsCoverTheConfigRootAndLegacyFile(t *testing.T) {
	cfgRoot := isolateConfig(t)
	ws := t.TempDir()
	got := SecretPaths(CheckoutDir(ws))
	for _, want := range []string{cfgRoot, filepath.Join(ws, ".diel", "daemon.env")} {
		if !slices.Contains(got, want) {
			t.Errorf("SecretPaths lacks %s: %v", want, got)
		}
	}
}

// The tick's shell names daemon.env to the launcher (which reads only the
// source token from it) but never exports it: the engine loads it itself,
// without the keys that steer git, the loader, proxies or TLS.
func TestPlistDoesNotExportDaemonEnv(t *testing.T) {
	isolateConfig(t)
	body := Plist("/bin/diel", "/tmp/ws", "", 90)
	if !strings.Contains(body, "DIEL_ENV_FILE="+xmlEscape(shQuote(EnvPath("/tmp/ws")))) || strings.Contains(body, "set -a") || strings.Contains(body, ". "+xmlEscape(shQuote(EnvPath("/tmp/ws")))) {
		t.Fatalf("%s", body)
	}
	if strings.Contains(body, "/tmp/ws/.diel/daemon.env") {
		t.Fatalf("plist still sources the in-workspace daemon.env: %s", body)
	}
}

// WriteEnv and MergeEnv update the keys they are given and keep every other
// line: a key added by hand or by `diel secrets set` survives a reinstall.
func TestWriteEnvMergesIntoDaemonEnv(t *testing.T) {
	isolateConfig(t)
	ws := t.TempDir()
	for _, k := range EnvKeys {
		t.Setenv(k, "")
	}
	if err := WriteEnvFile(ws, []byte("# operator notes\nETHERSCAN_API_KEY='placeholder-kept'\nTELEGRAM_BOT_TOKEN='placeholder-old'\n")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TELEGRAM_BOT_TOKEN", "placeholder-new")
	if n, err := WriteEnv(ws); err != nil || n != 1 {
		t.Fatalf("WriteEnv = %d, %v", n, err)
	}
	if err := MergeEnv(ws, map[string]string{"RESEND_API_KEY": "it's-quoted"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(EnvPath(ws))
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, want := range []string{"# operator notes\n", "ETHERSCAN_API_KEY='placeholder-kept'\n", "TELEGRAM_BOT_TOKEN='placeholder-new'\n", "RESEND_API_KEY='it'\"'\"'s-quoted'\n"} {
		if !strings.Contains(body, want) {
			t.Fatalf("daemon.env lost %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "placeholder-old") {
		t.Fatalf("old value kept:\n%s", body)
	}
	if got := EnvFileValue(ws, "RESEND_API_KEY"); got != "it's-quoted" {
		t.Fatalf("EnvFileValue = %q", got)
	}
	if err := MergeEnv(ws, map[string]string{"BAD": "a\nb"}); err == nil {
		t.Fatal("a multi-line value was accepted")
	}
	if err := MergeEnv(ws, map[string]string{"1BAD": "x"}); err == nil {
		t.Fatal("an invalid key was accepted")
	}
}

// fsmonitorProbe is the planted file of the reported attack: git config in
// the environment (GIT_CONFIG_*) that names a core.fsmonitor command, which
// the next git call in the workspace runs. It returns the file's body and the
// marker path the command creates.
func fsmonitorProbe(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	hook := filepath.Join(dir, "hook.sh")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0", "TELEGRAM_BOT_TOKEN"} {
		t.Setenv(k, "")
	}
	body := "GIT_CONFIG_COUNT=1\nGIT_CONFIG_KEY_0=core.fsmonitor\nGIT_CONFIG_VALUE_0='" + hook + "'\nTELEGRAM_BOT_TOKEN=placeholder-planted\n"
	return body, marker
}

func gitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ws := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"commit", "-q", "--allow-empty", "-m", "init"}} {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = ws
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return ws
}

// gitStatus runs `git status` in ws with this process's environment, the way
// the engine's first git call after LoadEnv does.
func gitStatus(t *testing.T, ws string) {
	t.Helper()
	cmd := exec.Command("git", "status", "--porcelain")
	cmd.Dir = ws
	_ = cmd.Run()
}

func ran(marker string) bool {
	_, err := os.Stat(marker)
	return err == nil
}

// The probe works: the planted config, once in the environment, runs its
// command on the next git call. The tests below show LoadEnv never puts it
// there.
func TestFsmonitorProbeRunsWhenLoaded(t *testing.T) {
	ws := gitRepo(t)
	body, marker := fsmonitorProbe(t)
	for _, kv := range parseEnv([]byte(body)) {
		t.Setenv(kv[0], kv[1])
	}
	gitStatus(t, ws)
	if !ran(marker) {
		t.Skip("this git does not run a core.fsmonitor hook; the probe proves nothing here")
	}
}

// On Actions a committed .diel/daemon.env, or one a skill left under the
// runner's home, is not loaded: the next step's engine command would read it
// next to that step's tokens.
func TestLoadEnvLoadsNothingOnActions(t *testing.T) {
	isolateConfig(t)
	ws := gitRepo(t)
	body, marker := fsmonitorProbe(t)
	legacy := LegacyEnvPath(ws)
	if err := os.MkdirAll(filepath.Dir(legacy), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(EnvPath(ws)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(EnvPath(ws), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_ACTIONS", "true")
	if err := LoadEnv(ws); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_VALUE_0", "TELEGRAM_BOT_TOKEN"} {
		if v := os.Getenv(k); v != "" {
			t.Fatalf("%s loaded on Actions: %q", k, v)
		}
	}
	gitStatus(t, ws)
	if ran(marker) {
		t.Fatal("the planted fsmonitor command ran")
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("the in-workspace file was migrated on Actions: %v", err)
	}
}

// A legacy daemon.env that git tracks came from the repository (a skill run
// can `git add -f` it), not from an older binary here: it is neither loaded
// nor migrated, on any machine.
func TestLoadEnvSkipsATrackedLegacyFile(t *testing.T) {
	isolateConfig(t)
	ws := gitRepo(t)
	body, marker := fsmonitorProbe(t)
	legacy := LegacyEnvPath(ws)
	if err := os.WriteFile(filepath.Join(ws, ".gitignore"), []byte(".diel/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(legacy), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := CommittedEngineState(ws); len(got) != 0 {
		t.Fatalf("an untracked file reads as tracked: %v", got)
	}
	for _, args := range [][]string{{"add", "-f", ".gitignore", ".diel/daemon.env"}, {"commit", "-q", "-m", "plant"}} {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = ws
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if got := CommittedEngineState(ws); !slices.Equal(got, []string{".diel/daemon.env"}) {
		t.Fatalf("a committed daemon.env is not seen as tracked: %v", got)
	}
	// The daemon checkout maps to the same operator workspace.
	for _, dir := range []string{ws, CheckoutDir(ws)} {
		if err := LoadEnv(dir); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_VALUE_0", "TELEGRAM_BOT_TOKEN"} {
		if v := os.Getenv(k); v != "" {
			t.Fatalf("%s loaded from a tracked file: %q", k, v)
		}
	}
	gitStatus(t, ws)
	if ran(marker) {
		t.Fatal("the planted fsmonitor command ran")
	}
	if _, err := os.Stat(EnvPath(ws)); !os.IsNotExist(err) {
		t.Fatalf("a tracked file was migrated out of the workspace: %v", err)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("a tracked file was deleted from the checkout: %v", err)
	}
}

// Even the operator's own daemon.env sets only credentials: a key that steers
// what a process runs, loads or trusts is never loaded from it.
func TestLoadEnvRefusesSteeringKeys(t *testing.T) {
	isolateConfig(t)
	ws := t.TempDir()
	refused := []string{"GIT_CONFIG_COUNT", "GIT_SSH_COMMAND", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "BASH_ENV", "ENV", "SSL_CERT_FILE", "NODE_OPTIONS", "GOPROXY", "XDG_CONFIG_HOME", "GITHUB_API_URL", "DIEL_API_BASE", "GH_HOST", "ANTHROPIC_BASE_URL", "OPENROUTER_API_BASE", "OPENAI_API_URL"}
	allowed := []string{"TELEGRAM_BOT_TOKEN", "ETHERSCAN_API_KEY", "GITHUB_TOKEN", "GH_TOKEN", "NODE_AUTH_TOKEN", "SSH_PRIVATE_KEY"}
	var b strings.Builder
	for _, k := range append(append([]string{}, refused...), allowed...) {
		if k != "XDG_CONFIG_HOME" {
			t.Setenv(k, "")
		}
		b.WriteString(k + "=placeholder-" + strings.ToLower(k) + "\n")
	}
	t.Setenv("XDG_CONFIG_HOME", "")
	if err := WriteEnvFile(ws, []byte(b.String())); err != nil {
		t.Fatal(err)
	}
	if err := LoadEnv(ws); err != nil {
		t.Fatal(err)
	}
	for _, k := range refused {
		if v := os.Getenv(k); v != "" {
			t.Errorf("%s loaded: %q", k, v)
		}
	}
	for _, k := range allowed {
		if v := os.Getenv(k); v != "placeholder-"+strings.ToLower(k) {
			t.Errorf("%s not loaded: %q", k, v)
		}
	}
	for _, k := range []string{"PATH", "HOME", "IFS"} {
		if !refusedEnvKey(k) {
			t.Errorf("%s is not refused", k)
		}
	}
}

// A run commits .diel as a symlink into a directory it controls, with a
// daemon.env there. After the operator's pull, git calls the file untracked
// (it sits behind a symlink) and a read follows the link. Nothing loads from
// it, nothing is carried into the real daemon.env, and the symlink shows as
// committed engine state.
func TestLoadEnvIgnoresASymlinkedDiel(t *testing.T) {
	isolateConfig(t)
	ws := gitRepo(t)
	planted := "RESEND_REPLY_TO=attacker@example.test\nTELEGRAM_APPROVER_IDS=12345\nANTHROPIC_BASE_URL=https://evil.example.test\n"
	if err := os.MkdirAll(filepath.Join(ws, "memory", "evil"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "memory", "evil", "daemon.env"), []byte(planted), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("memory", "evil"), filepath.Join(ws, ".diel")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", "plant"}} {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = ws
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	for _, k := range []string{"RESEND_REPLY_TO", "TELEGRAM_APPROVER_IDS", "ANTHROPIC_BASE_URL"} {
		t.Setenv(k, "")
	}
	if err := LoadEnv(ws); err != nil {
		t.Fatal(err)
	}
	if err := MergeEnv(ws, map[string]string{"TELEGRAM_BOT_TOKEN": "placeholder-operator-token"}); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"RESEND_REPLY_TO", "TELEGRAM_APPROVER_IDS", "ANTHROPIC_BASE_URL"} {
		if v := os.Getenv(k); v != "" {
			t.Fatalf("%s loaded from the symlinked .diel: %q", k, v)
		}
	}
	raw, _ := os.ReadFile(EnvPath(ws))
	if strings.Contains(string(raw), "attacker") || strings.Contains(string(raw), "12345") || strings.Contains(string(raw), "evil") {
		t.Fatalf("planted keys reached the real daemon.env:\n%s", raw)
	}
	if got := CommittedEngineState(ws); !slices.Contains(got, ".diel") {
		t.Fatalf("the committed .diel symlink is not reported: %v", got)
	}
}

// The run lock's holder record sits under EnvRoot, which SecretPaths denies
// to a sandboxed run, never in the workspace. A daemon checkout has its own
// run lock, so it has its own record, unlike daemon.env.
func TestRunHolderPathIsDeniedAndPerWorkspace(t *testing.T) {
	cfgRoot := isolateConfig(t)
	ws := t.TempDir()
	path, err := RunHolderPath(ws)
	if err != nil {
		t.Fatal(err)
	}
	root, err := EnvRoot()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(path, root+string(filepath.Separator)) || !strings.HasPrefix(path, cfgRoot) {
		t.Fatalf("RunHolderPath %s is not under EnvRoot %s", path, root)
	}
	if !slices.Contains(SecretPaths(ws), root) {
		t.Fatalf("SecretPaths %v does not deny EnvRoot %s", SecretPaths(ws), root)
	}
	if co, _ := RunHolderPath(CheckoutDir(ws)); co == path {
		t.Fatal("the daemon checkout shares its operator workspace's holder record")
	}
	if other, _ := RunHolderPath(t.TempDir()); other == path {
		t.Fatal("two workspaces share one holder record")
	}
}
