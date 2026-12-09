// Package sandbox builds the OS sandbox a local omp run is launched in
// ([sandbox] mode in aeon.toml; unset, it is on for a local macOS run while
// [security] outbound is not on). omp's isolated $HOME hides the operator's
// home-level configs from omp itself, but a skill's shell can still name the
// real home: `HOME=/Users/op gh auth token`, `security find-generic-password`,
// `ssh -i ~/.ssh/<key>`, the ssh agent's socket, `pass show`, or mail sent
// through /usr/sbin/sendmail. The macOS mode closes
// those by launching omp, and so every tool and MCP server it starts, under
// sandbox-exec with a generated profile. It denies only what a skill has no
// business touching (credential stores, the binaries that read them or send
// mail, the ssh agent, SMTP ports) and allows everything else, so omp, the toolchain, git and
// MCP servers run as before. A repository grant still works: the engine hands
// the run its token through the environment, not through ~/.config/gh.
//
// It is a guard against a skill reaching the operator's credentials, not a
// container: the workspace, the network (other than SMTP) and the rest of the
// filesystem stay reachable, as they are without it.
package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
)

// Modes.
const (
	ModeOff   = "off"
	ModeMacOS = "macos"
	// ModeLinux is reserved for a future Linux mode (bubblewrap or landlock);
	// config rejects it today.
	ModeLinux = "linux"
)

// Modes are the values [sandbox] mode and [skills.<name>] sandbox accept.
var Modes = map[string]bool{"": true, ModeOff: true, ModeMacOS: true}

// ExecPath is macOS's sandbox launcher.
const ExecPath = "/usr/bin/sandbox-exec"

// ExecAvailable reports whether ExecPath exists on this machine. A variable so
// tests elsewhere can pin it.
var ExecAvailable = func() bool {
	_, err := os.Stat(ExecPath)
	return err == nil
}

// Unsupported reports why mode cannot be applied on this machine for a run on
// executor ("local" or "actions"), or "" when it can (or mode is off).
func Unsupported(mode, executor string) string {
	switch mode {
	case "", ModeOff:
		return ""
	case ModeMacOS:
		if runtime.GOOS != "darwin" {
			return "sandbox mode macos needs macOS, this is " + runtime.GOOS
		}
		if executor != "local" {
			return "sandbox mode macos applies to local runs only, this run is on " + executor
		}
		if !ExecAvailable() {
			return ExecPath + " is missing"
		}
		return ""
	}
	return fmt.Sprintf("sandbox mode %q is not supported", mode)
}

// Nested reports whether this process already runs inside a sandbox-exec
// profile: macOS refuses to apply a second one ("sandbox_apply: Operation not
// permitted"), so even an allow-everything profile fails to start. A variable
// so tests can pin it.
var Nested = func() bool {
	if runtime.GOOS != "darwin" || !ExecAvailable() {
		return false
	}
	out, err := exec.Command(ExecPath, "-p", "(version 1)(allow default)", "/usr/bin/true").CombinedOutput()
	return err != nil && strings.Contains(string(out), "sandbox_apply")
}

// LocalBrowserConflict is why a local computer-use run cannot be sandboxed:
// Chrome starts its own seatbelt sandbox for every helper process, and that
// fails ("sandbox initialization failed: Operation not permitted") inside any
// sandbox-exec profile, even an allow-everything one. Aeon Next keeps Chrome's
// sandbox (it never passes --no-sandbox), so such a run goes unsandboxed here.
const LocalBrowserConflict = "local computer use runs Chrome, whose own sandbox cannot start inside sandbox-exec"

// NestedConflict: aeon was started inside another sandbox (an agent shell,
// a locked-down terminal). macOS allows one sandbox-exec layer, so the run goes
// ahead unsandboxed and its record says why, instead of failing with a
// sandbox_apply error.
const NestedConflict = "aeon is already running inside a sandbox-exec profile"

// Options is what a macOS profile denies.
type Options struct {
	// ReadDeny are directories (subpath) and files (literal) no process in the
	// sandbox may read or write.
	ReadDeny []string
	// ExecDeny are binaries no process in the sandbox may execute.
	ExecDeny []string
	// ExecDenyNames are binary base names denied wherever they live (a
	// Homebrew git ships its own git-credential-osxkeychain).
	ExecDenyNames []string
	// SMTPPorts are the outbound TCP ports denied on every host.
	SMTPPorts []int
	// SocketDeny are unix sockets (literal) no process in the sandbox may
	// connect to, and SocketDenyRegex patterns the same: the ssh agent, which
	// signs with the operator's keys for any client that reaches it.
	SocketDeny      []string
	SocketDenyRegex []string
	// WriteDeny are directories (subpath) and files (literal) no process in
	// the sandbox may write, and WriteDenyRegex patterns the same: places a
	// later unsandboxed process runs or loads code from.
	WriteDeny      []string
	WriteDenyRegex []string
	// WriteAllow are directories (subpath) a process in the sandbox may write
	// even inside a WriteDeny entry: the run's workspace, when it sits in a
	// denied dir. One that sits inside a ReadDeny entry (a workspace under
	// ~/.config) is reopened for reading and writing after the ReadDeny rules,
	// and every ReadDeny entry inside it is denied again after that, so a
	// credential store in the workspace still wins.
	WriteAllow []string
}

// credentialPaths are the operator's credential stores under $HOME: the gh
// CLI's login, ssh keys, pass and its gpg keys, the login keychains, git's
// plain-text credential files, every CLI's config under ~/.config (a run sees
// an empty XDG_CONFIG_HOME of its own), the other coding agents' logins, cloud
// and registry tokens, and the operator's browser profiles and cookies. omp's
// own ~/.omp is not here: the run's isolated home links its profile from it.
var credentialPaths = []string{
	".config",
	".config/gh",
	".ssh",
	".password-store",
	".gnupg",
	"Library/Keychains",
	"Library/Cookies",
	".netrc",
	".git-credentials",
	".claude",
	".claude.json",
	".codex",
	".cursor",
	".gemini",
	".aws",
	".azure",
	".docker",
	".kube",
	".railway",
	".vercel",
	".fly",
	".terraform.d",
	".npmrc",
	".yarnrc",
	".yarnrc.yml",
	".pypirc",
	".gem/credentials",
	".cargo/credentials",
	".cargo/credentials.toml",
	".m2/settings.xml",
	".gradle/gradle.properties",
	".pgpass",
	".my.cnf",
	".boto",
	".s3cfg",
	".wrangler",
	".supabase",
	".foundry/keystores",
	".ethereum/keystore",
	"Library/Application Support/com.vercel.cli",
	"Library/Application Support/Google/Chrome",
	"Library/Application Support/BraveSoftware",
	"Library/Application Support/Firefox",
	"Library/Application Support/Microsoft Edge",
	"Library/Application Support/Arc",
	"Library/Application Support/Code/User/globalStorage",
	"Library/Group Containers/2BUA8C4S2C.com.1password",
	"Library/Containers/com.maxgoedjen.Secretive.SecretAgent",
	// Shell and REPL histories: an operator's `export TOKEN=...` or a pasted
	// key lands there, and a skill reading it would carry the value into its
	// result, trace and scorer prompt (none of which mask an undeclared value).
	".zsh_history",
	".zsh_sessions",
	".bash_history",
	".bash_sessions",
	".sh_history",
	".history",
	".histfile",
	".local/share/fish",
	".config/fish/fish_history",
	".python_history",
	".node_repl_history",
	".psql_history",
	".mysql_history",
	".sqlite_history",
	".rediscli_history",
	".irb_history",
	".pry_history",
	".lesshst",
	".zhistory",
	".Rhistory",
	".dbshell",
	".mongosh",
	".ipython",
	".hishtory",
	".mcfly",
	".local/state",
	".local/share/mcfly",
	".local/share/atuin",
	".local/share/nushell",
	"Library/Application Support/McFly",
	"Library/Application Support/nushell",
}

// persistencePaths are the places under $HOME where a write runs code later,
// outside the sandbox: git and shell config (the engine's own git commit, the
// operator's next terminal), dirs on PATH, LaunchAgents, and the config of the
// operator's other agents and CLIs. The top-level dotfiles (~/.gitconfig,
// ~/.zshrc, ~/.npmrc...) are denied by a pattern. A run's tools see an
// isolated $HOME under the temp dir, so none of this is where they keep their
// own state.
var persistencePaths = []string{
	".config",
	".local/bin",
	"bin",
	"go/bin",
	".cargo/bin",
	".cargo/config",
	".cargo/config.toml",
	".bun/bin",
	".deno/bin",
	".oh-my-zsh",
	".zsh",
	".claude",
	".codex",
	".cursor",
	".gemini",
	".docker",
	".kube",
	".aws",
	"Library/LaunchAgents",
}

// systemBinRoots are the package-manager prefixes on PATH an operator can
// write without sudo (Homebrew on Apple silicon and on Intel).
var systemBinRoots = []string{"/opt/homebrew", "/usr/local"}

// PersistenceRoots are the write-denied places under home (persistencePaths)
// and the system bin roots. A workspace that is or holds one of them cannot be
// given a WriteAllow without reopening it.
func PersistenceRoots(home string) []string {
	var out []string
	if home != "" && filepath.IsAbs(home) {
		for _, rel := range persistencePaths {
			out = append(out, filepath.Join(home, rel))
		}
	}
	return append(out, systemBinRoots...)
}

// deniedBinaries read keychain or pass secrets, use ssh keys, or send mail.
var deniedBinaries = []string{"security", "sendmail", "mail", "mailx", "postfix", "ssh", "scp", "sftp", "ssh-add", "pass", "gpg", "gpg2"}

// fixedExecDeny are the system paths of deniedBinaries, denied even when PATH
// does not lead to them.
var fixedExecDeny = []string{
	"/usr/bin/security",
	"/usr/sbin/sendmail",
	"/usr/bin/mail",
	"/usr/bin/mailx",
	"/usr/sbin/postfix",
	"/usr/libexec/postfix",
	"/usr/bin/ssh",
	"/usr/bin/scp",
	"/usr/bin/sftp",
	"/usr/bin/ssh-add",
}

// launchdSSHAgent matches the socket of macOS's own ssh-agent, which launchd
// creates per login (/private/tmp or /private/var/run, by macOS version)
// whether or not SSH_AUTH_SOCK is still set.
const launchdSSHAgent = `^/private/(tmp|var/run)/com\.apple\.launchd\.[^/]+/Listeners$`

// DefaultOptions resolves the profile for this operator: credential paths under
// the real home (and gh's config under XDG_CONFIG_HOME or GH_CONFIG_DIR when
// set), and every denied binary found on PATH or in the usual Homebrew
// prefixes. MacOSProfile adds their symlink targets.
func DefaultOptions(home string, env []string) Options {
	m := map[string]string{}
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	var o Options
	add := func(list *[]string, p string) {
		if p != "" && filepath.IsAbs(p) {
			*list = append(*list, filepath.Clean(p))
		}
	}
	for _, rel := range credentialPaths {
		add(&o.ReadDeny, filepath.Join(home, rel))
	}
	if x := m["XDG_CONFIG_HOME"]; x != "" {
		add(&o.ReadDeny, filepath.Join(x, "gh"))
	}
	add(&o.ReadDeny, m["GH_CONFIG_DIR"])
	// A history kept off the default path (HISTFILE in the engine's env, or
	// zsh's under ZDOTDIR).
	add(&o.ReadDeny, m["HISTFILE"])
	if z := m["ZDOTDIR"]; z != "" {
		add(&o.ReadDeny, filepath.Join(z, ".zsh_history"))
		add(&o.ReadDeny, filepath.Join(z, ".zhistory"))
		add(&o.ReadDeny, filepath.Join(z, ".zsh_sessions"))
	}
	for _, p := range fixedExecDeny {
		add(&o.ExecDeny, p)
	}
	dirs := filepath.SplitList(m["PATH"])
	dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin")
	for _, name := range deniedBinaries {
		for _, d := range dirs {
			if d == "" || !filepath.IsAbs(d) {
				continue
			}
			p := filepath.Join(d, name)
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				add(&o.ExecDeny, p)
			}
		}
	}
	o.ExecDenyNames = []string{"git-credential-osxkeychain"}
	o.SMTPPorts = []int{25, 465, 587, 2525}
	add(&o.SocketDeny, m["SSH_AUTH_SOCK"])
	o.SocketDenyRegex = []string{launchdSSHAgent}
	for _, rel := range persistencePaths {
		add(&o.WriteDeny, filepath.Join(home, rel))
	}
	if x := m["XDG_CONFIG_HOME"]; x != "" {
		add(&o.WriteDeny, x)
	}
	for _, p := range systemBinRoots {
		add(&o.WriteDeny, p)
	}
	// Every dir on the engine's PATH: the LaunchAgent and the operator's
	// shell look up git, gh, go and aeon there.
	for _, d := range filepath.SplitList(m["PATH"]) {
		add(&o.WriteDeny, d)
	}
	if home != "" && filepath.IsAbs(home) {
		for _, h := range withReal([]string{home}) {
			o.WriteDenyRegex = append(o.WriteDenyRegex, "^"+regexpQuote(h)+`/\.[^/]+$`)
		}
	}
	o.ReadDeny = uniq(o.ReadDeny)
	o.ExecDeny = uniq(o.ExecDeny)
	o.WriteDeny = uniq(o.WriteDeny)
	o.SocketDeny = uniq(o.SocketDeny)
	return o
}

func uniq(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// realPath resolves the symlinks in p's longest existing prefix (/var is
// /private/var on macOS, a Homebrew bin entry links into its Cellar). The
// sandbox matches the path a process really opens or executes, so a profile
// names both forms.
func realPath(p string) string {
	rest := ""
	for dir := filepath.Clean(p); ; dir = filepath.Dir(dir) {
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(r, rest)
		}
		if dir == filepath.Dir(dir) {
			return filepath.Clean(p)
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}

// withReal adds each path's resolved form.
func withReal(paths []string) []string {
	var out []string
	for _, p := range paths {
		out = append(out, filepath.Clean(p), realPath(p))
	}
	return uniq(out)
}

// under reports whether p is dir or inside it.
func under(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// MacOSProfile renders o as a sandbox-exec (SBPL) profile.
func MacOSProfile(o Options) string {
	o.ReadDeny = withReal(o.ReadDeny)
	o.ExecDeny = withReal(o.ExecDeny)
	var b strings.Builder
	b.WriteString("(version 1)\n(allow default)\n")
	// SBPL applies the last matching rule, so the order is load-bearing: write
	// denies, then the workspace allow, then the credential-store denies.
	if len(o.WriteDeny)+len(o.WriteDenyRegex) > 0 {
		b.WriteString(";; Places an unsandboxed process later runs or loads code from.\n(deny file-write*")
		for _, p := range withReal(o.WriteDeny) {
			fmt.Fprintf(&b, "\n  (subpath %s)", quote(p))
		}
		for _, r := range o.WriteDenyRegex {
			fmt.Fprintf(&b, "\n  (regex %s)", quote(r))
		}
		b.WriteString(")\n")
	}
	if len(o.WriteAllow) > 0 {
		b.WriteString(";; The run's own workspace, writable inside a denied dir. After the write\n;; denies so it wins over them, before the credential stores so they still win.\n(allow file-write*")
		for _, p := range withReal(o.WriteAllow) {
			fmt.Fprintf(&b, "\n  (subpath %s)", quote(p))
		}
		b.WriteString(")\n")
	}
	if len(o.ReadDeny) > 0 {
		b.WriteString(";; The operator's credential stores.\n(deny file-read* file-write*")
		for _, p := range o.ReadDeny {
			fmt.Fprintf(&b, "\n  (subpath %s)", quote(p))
		}
		b.WriteString(")\n")
	}
	var reopen, redeny []string
	for _, w := range withReal(o.WriteAllow) {
		if slices.ContainsFunc(o.ReadDeny, func(d string) bool { return under(w, d) }) {
			reopen = append(reopen, w)
		}
	}
	for _, d := range o.ReadDeny {
		if slices.ContainsFunc(reopen, func(w string) bool { return under(d, w) }) {
			redeny = append(redeny, d)
		}
	}
	if len(reopen) > 0 {
		b.WriteString(";; The run's own workspace, inside a denied dir.\n(allow file-read* file-write*")
		for _, p := range reopen {
			fmt.Fprintf(&b, "\n  (subpath %s)", quote(p))
		}
		b.WriteString(")\n")
	}
	if len(redeny) > 0 {
		b.WriteString(";; Credential stores inside the workspace.\n(deny file-read* file-write*")
		for _, p := range redeny {
			fmt.Fprintf(&b, "\n  (subpath %s)", quote(p))
		}
		b.WriteString(")\n")
	}
	if len(o.ExecDeny)+len(o.ExecDenyNames) > 0 {
		b.WriteString(";; Binaries that read keychain or pass secrets, use ssh keys or the ssh agent, or send mail.\n(deny process-exec")
		for _, p := range o.ExecDeny {
			fmt.Fprintf(&b, "\n  (subpath %s)", quote(p))
		}
		for _, n := range o.ExecDenyNames {
			fmt.Fprintf(&b, "\n  (regex %s)", quote("/"+regexpQuote(n)+"$"))
		}
		b.WriteString(")\n")
	}
	if len(o.SocketDeny)+len(o.SocketDenyRegex) > 0 {
		b.WriteString(";; The ssh agent, which signs with the operator's keys.\n(deny network-outbound")
		for _, p := range withReal(o.SocketDeny) {
			fmt.Fprintf(&b, "\n  (remote unix-socket (path-literal %s))", quote(p))
		}
		for _, r := range o.SocketDenyRegex {
			fmt.Fprintf(&b, "\n  (remote unix-socket (path-regex %s))", quote(r))
		}
		b.WriteString(")\n")
	}
	if len(o.SMTPPorts) > 0 {
		b.WriteString(";; Direct SMTP and mail submission.\n(deny network-outbound")
		for _, p := range o.SMTPPorts {
			fmt.Fprintf(&b, "\n  (remote tcp \"*:%d\")", p)
		}
		b.WriteString(")\n")
	}
	return b.String()
}

// quote renders s as an SBPL string literal.
func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// regexpQuote escapes the regex metacharacters a binary name could carry.
func regexpQuote(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`\.+*?()|[]{}^$`, r) {
			b.WriteRune('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// WriteProfile writes profile to a fresh 0600 file outside any workspace and
// returns its path and a cleanup. sandbox-exec reads it once at launch.
func WriteProfile(profile string) (string, func(), error) {
	dir := filepath.Join(os.TempDir(), "aeon-sandbox")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", func() {}, err
	}
	f, err := os.CreateTemp(dir, "run-*.sb")
	if err != nil {
		return "", func() {}, err
	}
	path := f.Name()
	if _, err := f.WriteString(profile); err != nil {
		f.Close()
		_ = os.Remove(path)
		return "", func() {}, err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", func() {}, err
	}
	return path, func() { _ = os.Remove(path) }, nil
}

// SystemCertFile is macOS's PEM bundle of the system root certificates. A
// variable so tests can point it elsewhere.
var SystemCertFile = "/etc/ssl/cert.pem"

// CertEnv is the TLS env a sandboxed run needs. Some tools find the system
// roots by running /usr/bin/security (semgrep's OCaml TLS stack runs `security
// find-certificate`), which the profile denies, so they fail every HTTPS call
// ("ca-certs: no trust anchor file found"). Pointing SSL_CERT_FILE at the
// system bundle gives them the same roots without the keychain tool. An
// operator's own SSL_CERT_FILE or SSL_CERT_DIR is kept as it is.
func CertEnv(env []string) []string {
	for _, kv := range env {
		if k, v, _ := strings.Cut(kv, "="); (k == "SSL_CERT_FILE" || k == "SSL_CERT_DIR") && v != "" {
			return nil
		}
	}
	if fi, err := os.Stat(SystemCertFile); err != nil || fi.IsDir() {
		return nil
	}
	return []string{"SSL_CERT_FILE=" + SystemCertFile}
}

// Command returns the argv that runs bin with args under the profile at
// profilePath. sandbox-exec execs bin in place, so the pid (and the process
// group the caller sets up) is bin's own.
func Command(profilePath, bin string, args []string) (string, []string) {
	return ExecPath, append([]string{"-f", profilePath, bin}, args...)
}
