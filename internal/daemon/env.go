package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/aeonfun/aeon-next/internal/gitsafe"
)

// EnvKeys are the operator credentials daemon.env carries for a local daemon:
// channel tokens and ids, and the model-provider API keys a cascade can fall
// back on.
var EnvKeys = []string{
	"TELEGRAM_BOT_TOKEN", "TELEGRAM_CHAT_ID", "TELEGRAM_APPROVER_IDS", "SLACK_WEBHOOK_URL",
	"OPENROUTER_API_KEY", "ANTHROPIC_API_KEY", "OPENAI_API_KEY",
	"XAI_API_KEY", "GEMINI_API_KEY", "BANKR_API_KEY",
}

// EnvRoot is the per-user directory that holds every workspace's daemon.env:
// <os.UserConfigDir()>/aeon. It sits outside any workspace on purpose. A
// skill runs as the operator, so a file under the workspace (even 0600) is one
// `cat` away from any skill with read or bash; out here the macOS sandbox can
// deny it as a whole (see SecretPaths).
func EnvRoot() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "aeon"), nil
}

// EnvDir is one workspace's directory under EnvRoot, named by the first 12 hex
// characters of the sha256 of the workspace's absolute, symlink-free path. A
// daemon checkout (<ws>/.aeon/checkout) maps to its operator workspace, so
// the daemon and the operator's own commands share one file.
func EnvDir(workspace string) (string, error) {
	root, err := EnvRoot()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(canonicalDir(OwnerWorkspace(workspace))))
	return filepath.Join(root, hex.EncodeToString(sum[:])[:12]), nil
}

// EnvPath is the workspace's daemon.env under EnvDir. When the user config
// directory cannot be found (no HOME) it falls back to the legacy in-workspace
// path, the only place left to put it.
func EnvPath(workspace string) string {
	dir, err := EnvDir(workspace)
	if err != nil {
		return LegacyEnvPath(workspace)
	}
	return filepath.Join(dir, "daemon.env")
}

// RunHolderPath is where the engine records which process holds the
// workspace's run lock (.aeon/run.lock). The lock itself sits in the
// workspace, where a run can write, so the watchdog takes the pid it may kill
// only from this file: it is under EnvRoot, which a sandboxed run can neither
// read nor write (SecretPaths). The name comes from the workspace's own path,
// not OwnerWorkspace: a daemon checkout shares its operator workspace's
// daemon.env but has a run lock of its own. There is no in-workspace fallback;
// without a user config directory there is no record, and the watchdog then
// never kills.
func RunHolderPath(workspace string) (string, error) {
	root, err := EnvRoot()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(canonicalDir(workspace)))
	return filepath.Join(root, "run-holders", hex.EncodeToString(sum[:])[:16]), nil
}

// SnapshotDir is where the engine keeps a workspace's scope snapshot state:
// the content vault a run's backup is read from, the last snapshot index and
// each live run's manifest. Like the holder record it sits under EnvRoot,
// outside the workspace and denied to a sandboxed run, and survives the engine
// process, so the next run can revert what a killed run wrote out of scope.
func SnapshotDir(workspace string) (string, error) {
	root, err := EnvRoot()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(canonicalDir(workspace)))
	return filepath.Join(root, "snapshots", hex.EncodeToString(sum[:])[:16]), nil
}

// LegacyEnvPath is where daemon.env lived before it moved out of the
// workspace: <ws>/.aeon/daemon.env, readable by any skill run there. It
// is never read any more: anything in the checkout can come from the repo (a
// skill run can commit .aeon/, or a symlink for it), so doctor only says
// to move a file still there.
func LegacyEnvPath(workspace string) string {
	return filepath.Join(OwnerWorkspace(workspace), ".aeon", "daemon.env")
}

// OwnerWorkspace maps a daemon checkout (<ws>/.aeon/checkout, where the
// LaunchAgent runs) to the operator workspace it was cloned for, and returns
// any other directory as is.
func OwnerWorkspace(dir string) string {
	clean := filepath.Clean(dir)
	parent := filepath.Dir(clean)
	if filepath.Base(clean) == "checkout" && filepath.Base(parent) == ".aeon" {
		return filepath.Dir(parent)
	}
	return clean
}

// SecretPaths are the daemon.env locations a sandboxed run must not read: the
// whole EnvRoot (every workspace's file) and the legacy in-workspace file, in
// case a binary from before the move wrote it again.
func SecretPaths(workspace string) []string {
	var out []string
	if root, err := EnvRoot(); err == nil {
		out = append(out, root)
	}
	out = append(out, LegacyEnvPath(workspace))
	return out
}

// WriteEnv stores the EnvKeys set in the environment in the workspace's
// daemon.env (dir 0700, file 0600) and returns how many it wrote. It merges:
// every other key already in the file (added by hand or by `aeon secrets
// set`) is kept.
func WriteEnv(workspace string) (int, error) {
	set := map[string]string{}
	for _, k := range EnvKeys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			set[k] = v
		}
	}
	if len(set) == 0 {
		return 0, nil
	}
	if err := MergeEnv(workspace, set); err != nil {
		return 0, err
	}
	return len(set), nil
}

// MergeEnv writes set into the workspace's daemon.env: a key already in the
// file takes the new value in place, a new key is appended, and every other
// line (other keys, comments) is kept as it was. Values are shell-quoted, since
// the daemon sources the file. A value that spans lines is refused.
func MergeEnv(workspace string, set map[string]string) error {
	for k, v := range set {
		if !validEnvKey(k) {
			return fmt.Errorf("daemon.env: invalid key %q", k)
		}
		if strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("daemon.env: the value of %s spans lines", k)
		}
	}
	cur, err := os.ReadFile(EnvPath(workspace))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	done := map[string]bool{}
	var b strings.Builder
	if body := strings.TrimRight(string(cur), "\n"); body != "" {
		for _, line := range strings.Split(body, "\n") {
			if k, _, ok := envLine(line); ok {
				if v, want := set[k]; want {
					if done[k] {
						continue
					}
					done[k] = true
					line = k + "=" + shQuote(v)
				}
			}
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		if !done[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		b.WriteString(k + "=" + shQuote(set[k]) + "\n")
	}
	return WriteEnvFile(workspace, []byte(b.String()))
}

// EnvFileValue is key's value in the workspace's daemon.env, or "" when the
// file does not set it.
func EnvFileValue(workspace, key string) string {
	raw, err := os.ReadFile(EnvPath(workspace))
	if err != nil {
		return ""
	}
	v := ""
	for _, kv := range parseEnv(raw) {
		if kv[0] == key {
			v = kv[1]
		}
	}
	return v
}

// EnvFileKeys lists the keys set in the workspace's daemon.env, in file order.
func EnvFileKeys(workspace string) []string {
	raw, err := os.ReadFile(EnvPath(workspace))
	if err != nil {
		return nil
	}
	var out []string
	for _, kv := range parseEnv(raw) {
		if kv[1] != "" && !slices.Contains(out, kv[0]) {
			out = append(out, kv[0])
		}
	}
	return out
}

func validEnvKey(k string) bool {
	if k == "" {
		return false
	}
	for i, c := range k {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c == '_':
		case i > 0 && c >= '0' && c <= '9':
		default:
			return false
		}
	}
	return true
}

// WriteEnvFile replaces the workspace's daemon.env with body, creating its
// directory 0700 and the file 0600, and removes a legacy in-workspace copy.
func WriteEnvFile(workspace string, body []byte) error {
	path := EnvPath(workspace)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if path != LegacyEnvPath(workspace) {
		// MkdirAll leaves an existing directory's mode alone.
		if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".daemon.env-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o600); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// LoadEnv sets every key in the workspace's daemon.env that the environment
// does not already set, except the ones that steer a process rather than carry
// a credential (refusedEnvKey).
//
// It reads only the file outside the workspace (EnvPath). On Actions it loads
// nothing: the workflow maps every credential a step needs, and a daemon.env
// there was written by a skill run, committed to the checkout or left under
// the runner's home, for a later step's engine command to load next to that
// step's tokens (GIT_CONFIG_* naming a core.fsmonitor command runs it on the
// first git call). The in-workspace legacy file is never read, for the same
// reason on any machine: a run can commit it, or commit .aeon as a
// symlink to a directory it controls.
func LoadEnv(workspace string) error {
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		return nil
	}
	path := EnvPath(workspace)
	if path == LegacyEnvPath(workspace) {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, kv := range parseEnv(raw) {
		k, v := kv[0], kv[1]
		if os.Getenv(k) != "" || refusedEnvKey(k) {
			continue
		}
		if err := os.Setenv(k, v); err != nil {
			return fmt.Errorf("daemon.env %s: %w", k, err)
		}
		loadedKeys.Store(k, v)
	}
	return nil
}

// loadedKeys are the names LoadEnv set from daemon.env in this process.
var loadedKeys sync.Map

// FromDaemonEnv reports whether LoadEnv set k from daemon.env (rather than it
// coming from the shell), so status output can name where a key came from.
// A key changed after LoadEnv set it no longer counts as daemon.env's.
func FromDaemonEnv(k string) bool {
	v, ok := loadedKeys.Load(k)
	return ok && os.Getenv(k) == v
}

// CommittedEngineState lists what git tracks under the workspace's .aeon/
// (or .aeon itself, as a file or symlink). .gitignore covers .aeon/,
// but `git add -f` does not care, so only a skill run (or a mistake) puts
// anything there, and every checkout of the repo (the next Actions job, the
// operator's pull, the daemon checkout) would carry it.
func CommittedEngineState(workspace string) []string {
	ws := OwnerWorkspace(workspace)
	cmd := exec.Command("git", gitsafe.With("-C", ws, "ls-files", "-z", "--", ".aeon")...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_COUNT=0")
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var files []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	return files
}

// refusedEnvKeys and refusedEnvPrefixes are names daemon.env may not set:
// they change what a process runs, loads or trusts (git config and hooks,
// the dynamic loader, proxies and CA bundles, shell startup files, toolchain
// and API endpoints) instead of carrying a credential.
var refusedEnvKeys = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "SHELL": true, "ENV": true, "BASH_ENV": true,
	"IFS": true, "CDPATH": true, "PS4": true, "PROMPT_COMMAND": true, "TMPDIR": true,
	"EDITOR": true, "VISUAL": true, "PAGER": true, "BROWSER": true, "CI": true,
	"SSL_CERT_FILE": true, "SSL_CERT_DIR": true, "CURL_CA_BUNDLE": true, "REQUESTS_CA_BUNDLE": true,
	"JAVA_TOOL_OPTIONS": true, "_JAVA_OPTIONS": true, "GCONV_PATH": true, "CC": true, "CXX": true,
	"GOFLAGS": true, "GOTOOLCHAIN": true, "GOPROXY": true, "GOSUMDB": true, "GONOSUMDB": true,
	"GONOSUMCHECK": true, "GOPRIVATE": true, "GONOPROXY": true, "GOINSECURE": true, "GOPATH": true,
	"GOROOT": true, "GOENV": true, "GOBIN": true, "GOCACHE": true, "GOMODCACHE": true, "GOWORK": true,
	"GH_HOST": true, "GH_CONFIG_DIR": true, "GH_REPO": true, "CLAUDE_CONFIG_DIR": true, "CODEX_HOME": true,
	"AEON_API_BASE": true, "AEON_GIT_BASE": true, "AEON_WORKSPACE": true, "AEON_ENGINE": true,
	"SSH_AUTH_SOCK": true, "SSH_ASKPASS": true, "SSH_ASKPASS_REQUIRE": true,
	"NODE_OPTIONS": true, "NODE_PATH": true, "NODE_EXTRA_CA_CERTS": true,
	"PYTHONPATH": true, "PYTHONSTARTUP": true, "PYTHONHOME": true, "PYTHONUSERBASE": true,
	"PERL5LIB": true, "PERL5OPT": true, "RUBYOPT": true, "RUBYLIB": true,
}

var refusedEnvPrefixes = []string{"GIT_", "LD_", "DYLD_", "XDG_", "CGO_", "NPM_CONFIG_", "EMULATE_"}

// refusedEnvSuffixes point a client at another endpoint (ANTHROPIC_BASE_URL,
// OPENROUTER_API_BASE, a proxy) with the key it carries.
var refusedEnvSuffixes = []string{"_PROXY", "_BASE_URL", "_API_BASE", "_API_URL"}

func refusedEnvKey(k string) bool {
	k = strings.ToUpper(k)
	if refusedEnvKeys[k] {
		return true
	}
	for _, x := range refusedEnvSuffixes {
		if strings.HasSuffix(k, x) {
			return true
		}
	}
	if strings.HasPrefix(k, "GITHUB_") {
		return k != "GITHUB_TOKEN"
	}
	for _, p := range refusedEnvPrefixes {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

// SecretValues is every value daemon.env holds for this workspace (the current
// file and a legacy one, if still present) plus the environment's values of
// EnvKeys, whatever provider a run uses. A skill without the sandbox can read
// the file, so the run masks all of them from what it commits or sends.
// Unreadable files contribute nothing. Like the run's other redaction values,
// anything shorter than 8 bytes (a short chat id) is left out so ordinary text
// is not over-masked.
func SecretValues(workspace string, environ []string) []string {
	var out []string
	for _, p := range []string{EnvPath(workspace), LegacyEnvPath(workspace)} {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, kv := range parseEnv(raw) {
			out = append(out, kv[1])
		}
	}
	want := map[string]bool{}
	for _, k := range EnvKeys {
		want[k] = true
	}
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && want[k] {
			out = append(out, v)
		}
	}
	seen := map[string]bool{}
	vals := out[:0]
	for _, v := range out {
		v = strings.TrimSpace(v)
		if len(v) < 8 || seen[v] {
			continue
		}
		seen[v] = true
		vals = append(vals, v)
	}
	return vals
}

// parseEnv reads KEY=value lines, skipping blanks and comments.
func parseEnv(raw []byte) [][2]string {
	var out [][2]string
	for _, line := range strings.Split(string(raw), "\n") {
		if k, v, ok := envLine(line); ok {
			out = append(out, [2]string{k, v})
		}
	}
	return out
}

func envLine(line string) (string, string, bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false
	}
	k, v, ok := strings.Cut(line, "=")
	if !ok {
		return "", "", false
	}
	k = strings.TrimSpace(k)
	if k == "" {
		return "", "", false
	}
	return k, unquote(strings.TrimSpace(v)), true
}

func unquote(s string) string {
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		s = s[1 : len(s)-1]
		return strings.ReplaceAll(s, `'"'"'`, "'")
	}
	return s
}
