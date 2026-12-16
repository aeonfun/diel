package sandbox

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestMacOSProfile(t *testing.T) {
	home := t.TempDir()
	bin := t.TempDir()
	for _, n := range []string{"pass", "gpg", "ls"} {
		if err := os.WriteFile(filepath.Join(bin, n), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	o := DefaultOptions(home, []string{"PATH=" + bin, "GH_CONFIG_DIR=/opt/op-gh", "XDG_CONFIG_HOME=/opt/xdg", "HISTFILE=/opt/hist/custom_history", "ZDOTDIR=/opt/zdot"})
	p := MacOSProfile(o)
	for _, want := range []string{
		"(version 1)\n(allow default)",
		`(subpath "` + filepath.Join(home, ".config/gh") + `")`,
		`(subpath "` + filepath.Join(home, ".ssh") + `")`,
		`(subpath "` + filepath.Join(home, ".zsh_history") + `")`,
		`(subpath "` + filepath.Join(home, ".local/share/fish") + `")`,
		`(subpath "/opt/hist/custom_history")`,
		`(subpath "/opt/zdot/.zsh_history")`,
		`(subpath "/opt/zdot/.zhistory")`,
		`(subpath "` + filepath.Join(home, ".zhistory") + `")`,
		`(subpath "` + filepath.Join(home, ".ipython") + `")`,
		`(subpath "` + filepath.Join(home, ".local/state") + `")`,
		`(subpath "` + filepath.Join(home, ".hishtory") + `")`,
		`(subpath "` + filepath.Join(home, ".local/share/mcfly") + `")`,
		`(subpath "` + filepath.Join(home, "Library/Application Support/McFly") + `")`,
		`(subpath "` + filepath.Join(home, ".Rhistory") + `")`,
		`(subpath "` + filepath.Join(home, ".mongosh") + `")`,
		`(subpath "` + filepath.Join(home, ".dbshell") + `")`,
		`(subpath "` + filepath.Join(home, ".password-store") + `")`,
		`(subpath "` + filepath.Join(home, ".gnupg") + `")`,
		`(subpath "` + filepath.Join(home, "Library/Keychains") + `")`,
		`(subpath "/opt/op-gh")`,
		`(subpath "/opt/xdg/gh")`,
		`(subpath "/usr/bin/security")`,
		`(subpath "/usr/sbin/sendmail")`,
		`(subpath "/usr/bin/mail")`,
		`(subpath "/usr/bin/ssh")`,
		`(subpath "/usr/bin/scp")`,
		`(subpath "` + filepath.Join(bin, "pass") + `")`,
		`(subpath "` + filepath.Join(bin, "gpg") + `")`,
		`(regex "/git-credential-osxkeychain$")`,
		`(remote tcp "*:25")`, `(remote tcp "*:465")`, `(remote tcp "*:587")`, `(remote tcp "*:2525")`,
	} {
		if !strings.Contains(p, want) {
			t.Errorf("profile lacks %s:\n%s", want, p)
		}
	}
	if strings.Contains(p, filepath.Join(bin, "ls")) {
		t.Errorf("an ordinary binary is denied:\n%s", p)
	}
	if got := quote(`a"b\c`); got != `"a\"b\\c"` {
		t.Errorf("quote = %s", got)
	}
}

func TestUnsupported(t *testing.T) {
	for _, m := range []string{"", ModeOff} {
		if why := Unsupported(m, "actions"); why != "" {
			t.Errorf("mode %q: %s", m, why)
		}
	}
	if why := Unsupported(ModeMacOS, "actions"); why == "" {
		t.Error("macos mode on Actions must be unsupported")
	}
	if why := Unsupported(ModeLinux, "local"); why == "" {
		t.Error("linux mode is reserved, not supported yet")
	}
	why := Unsupported(ModeMacOS, "local")
	if runtime.GOOS == "darwin" && why != "" {
		t.Errorf("macos mode on a local darwin run: %s", why)
	}
	if runtime.GOOS != "darwin" && why == "" {
		t.Error("macos mode off darwin must be unsupported")
	}
}

func TestCommandWrapsTheBinary(t *testing.T) {
	name, argv := Command("/tmp/p.sb", "/usr/local/bin/omp", []string{"-p", "--mode", "json"})
	if name != ExecPath || strings.Join(argv, " ") != "-f /tmp/p.sb /usr/local/bin/omp -p --mode json" {
		t.Fatalf("Command = %s %v", name, argv)
	}
}

// TestSandboxBlocksCredentialsAndSMTP runs real commands under the generated
// profile (darwin only): the operator's gh token cannot be read with the real
// HOME, a TCP connect to port 25 fails, ssh and security cannot run, and an
// HTTPS GET still works. Each check first proves the same command works
// outside the sandbox, so a machine without gh or a network skips that part
// instead of passing it vacuously.
func TestSandboxBlocksCredentialsAndSMTP(t *testing.T) {
	if why := Unsupported(ModeMacOS, "local"); why != "" {
		t.Skip(why)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	path, cleanup, err := WriteProfile(MacOSProfile(DefaultOptions(home, os.Environ())))
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	run := func(sandboxed bool, sh string) (string, error) {
		name, argv := "/bin/sh", []string{"-c", sh}
		if sandboxed {
			name, argv = Command(path, name, argv)
		}
		cmd := exec.Command(name, argv...)
		cmd.Env = append(os.Environ(), "HOME="+home, "GH_TOKEN=", "GITHUB_TOKEN=", "GH_GLOBAL=")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	if out, err := run(false, "gh auth token"); err != nil || strings.TrimSpace(out) == "" {
		t.Log("gh has no login outside the sandbox; skipping the gh check")
	} else if out, err := run(true, "gh auth token"); err == nil && strings.TrimSpace(out) != "" {
		t.Errorf("gh auth token with the real HOME worked inside the sandbox")
	}

	if _, err := run(true, "/usr/bin/security list-keychains"); err == nil {
		t.Error("security ran inside the sandbox")
	}
	if _, err := run(true, "ls "+filepath.Join(home, ".ssh")); err == nil {
		if _, statErr := os.Stat(filepath.Join(home, ".ssh")); statErr == nil {
			t.Error("~/.ssh was readable inside the sandbox")
		}
	}

	// A loopback listener on :25 needs root, so the check connects out to a
	// public mail exchanger, as a skill sending mail would.
	connect := "/usr/bin/nc -z -w 5 gmail-smtp-in.l.google.com 25"
	if _, err := run(false, connect); err != nil {
		t.Logf("port 25 is not reachable outside the sandbox (%v); skipping the SMTP check", err)
	} else if _, err := run(true, connect); err == nil {
		t.Error("a TCP connect to port 25 worked inside the sandbox")
	}

	get := "/usr/bin/curl -sS -o /dev/null -m 20 -w '%{http_code}' https://example.com"
	if out, err := run(false, get); err != nil {
		t.Logf("no HTTPS outside the sandbox (%v %s); skipping the HTTPS check", err, out)
	} else if out, err := run(true, get); err != nil || !strings.HasPrefix(strings.TrimSpace(out), "2") && !strings.HasPrefix(strings.TrimSpace(out), "3") {
		t.Errorf("an HTTPS GET failed inside the sandbox: %v %s", err, out)
	}
}

// A sandboxed skill may write its workspace and temp files, but not the
// places an unsandboxed process later runs or loads code from: git and shell
// dotfiles in $HOME (the engine's own git commit reads ~/.gitconfig), dirs on
// PATH, ~/.config and LaunchAgents. Run for real under sandbox-exec.
func TestMacOSProfileDeniesPersistenceWrites(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("sandbox-exec is macOS only")
	}
	if _, err := os.Stat(ExecPath); err != nil {
		t.Skip("no sandbox-exec")
	}
	home := t.TempDir()
	ws := filepath.Join(home, "ws")
	bin := filepath.Join(home, ".local", "bin")
	for _, d := range []string{ws, bin, filepath.Join(home, ".config", "git"), filepath.Join(home, "Library", "LaunchAgents"), filepath.Join(home, ".omp", "agent")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	prof, cleanup, err := WriteProfile(MacOSProfile(DefaultOptions(home, []string{"PATH=" + bin + ":/usr/bin:/bin"})))
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	write := func(path string) error {
		return exec.Command(ExecPath, "-f", prof, "/bin/sh", "-c", `printf x > "$1"`, "sh", path).Run()
	}
	if err := write(filepath.Join(ws, "out.md")); err != nil {
		t.Skipf("sandbox-exec cannot run here: %v", err)
	}
	for _, denied := range []string{
		filepath.Join(home, ".gitconfig"),
		filepath.Join(home, ".zshrc"),
		filepath.Join(home, ".npmrc"),
		filepath.Join(home, ".config", "git", "config"),
		filepath.Join(bin, "git"),
		filepath.Join(home, "Library", "LaunchAgents", "x.plist"),
	} {
		if err := write(denied); err == nil {
			t.Errorf("a sandboxed write to %s went through", denied)
		}
	}
	for _, allowed := range []string{filepath.Join(ws, "memory.md"), filepath.Join(home, ".omp", "agent", "session.jsonl"), filepath.Join(os.TempDir(), "diel-sandbox-probe")} {
		if err := write(allowed); err != nil {
			t.Errorf("a sandboxed write to %s was refused: %v", allowed, err)
		}
	}
	_ = os.Remove(filepath.Join(os.TempDir(), "diel-sandbox-probe"))
}

// The profile covers the deliberate ways a skill's shell reaches the
// operator's logins with outbound off: the real gh config, ssh keys and agent,
// ~/.netrc, ~/.git-credentials, the login keychain, and the security, ssh,
// scp, sftp, ssh-add and git-credential-osxkeychain binaries.
func TestMacOSProfileCoversDeliberateAccess(t *testing.T) {
	home := t.TempDir()
	o := DefaultOptions(home, []string{"PATH=/usr/bin:/bin", "SSH_AUTH_SOCK=/opt/agent/ssh.sock"})
	p := MacOSProfile(o)
	for _, want := range []string{
		`(subpath "` + filepath.Join(home, ".config/gh") + `")`,
		`(subpath "` + filepath.Join(home, ".ssh") + `")`,
		`(subpath "` + filepath.Join(home, ".netrc") + `")`,
		`(subpath "` + filepath.Join(home, ".git-credentials") + `")`,
		`(subpath "` + filepath.Join(home, "Library/Keychains") + `")`,
		`(subpath "/usr/bin/security")`,
		`(subpath "/usr/bin/ssh")`,
		`(subpath "/usr/bin/scp")`,
		`(subpath "/usr/bin/sftp")`,
		`(subpath "/usr/bin/ssh-add")`,
		`(regex "/git-credential-osxkeychain$")`,
		`(remote unix-socket (path-literal "/opt/agent/ssh.sock"))`,
		`(remote unix-socket (path-regex "^/private/(tmp|var/run)/com\\.apple\\.launchd\\.[^/]+/Listeners$"))`,
	} {
		if !strings.Contains(p, want) {
			t.Errorf("profile lacks %s:\n%s", want, p)
		}
	}
	if o := DefaultOptions(home, []string{"SSH_AUTH_SOCK=relative.sock"}); len(o.SocketDeny) != 0 {
		t.Errorf("a relative SSH_AUTH_SOCK is not a path to deny: %v", o.SocketDeny)
	}
}

// Under sandbox-exec (darwin only, local fakes, no real credentials): a fake
// real home's gh config, ssh key, ~/.netrc, ~/.git-credentials and login
// keychain cannot be read, security / ssh / git-credential-osxkeychain cannot
// run, the ssh agent's socket cannot be reached, and the workspace, an
// isolated HOME and a scratch dir under the temp dir stay writable.
func TestSandboxDeniesDeliberateCredentialAccess(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("sandbox-exec is macOS only")
	}
	if !ExecAvailable() {
		t.Skip("no sandbox-exec")
	}
	home := t.TempDir()
	ws := filepath.Join(home, "ws")
	bin := filepath.Join(home, "toolbin")
	secrets := map[string]string{
		".config/gh/hosts.yml":                    "github.com:\n  oauth_token: gho_fake\n",
		".ssh/id_ed25519":                         "fake key\n",
		".netrc":                                  "machine github.com password fake\n",
		".git-credentials":                        "https://x:fake@github.com\n",
		"Library/Keychains/login.keychain-db":     "fake keychain\n",
		".zsh_history":                            ": 1:0;export H1=fake_token\n",
		".bash_history":                           "export H2=fake_token\n",
		".local/share/fish/fish_history":          "- cmd: export H3=fake_token\n",
		".zhistory":                               ": 1:0;export H4=fake_token\n",
		".ipython/profile_default/history.sqlite": "export H5=fake_token\n",
		".local/state/zsh/history":                ": 1:0;export H6=fake_token\n",
		".hishtory/.hishtory.db":                  "export H7=fake_token\n",
	}
	for rel, body := range secrets {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{ws, bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	helper := filepath.Join(bin, "git-credential-osxkeychain")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\necho password=fake\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A unix socket path must stay short, so not under t.TempDir.
	sockDir, err := os.MkdirTemp("/tmp", "sbagent")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "agent.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("cannot listen on a unix socket: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()

	prof, cleanup, err := WriteProfile(MacOSProfile(DefaultOptions(home, []string{"PATH=" + bin + ":/usr/bin:/bin", "SSH_AUTH_SOCK=" + sock})))
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	run := func(sandboxed bool, sh string, args ...string) (string, error) {
		name, argv := "/bin/sh", append([]string{"-c", sh, "sh"}, args...)
		if sandboxed {
			name, argv = Command(prof, name, argv)
		}
		out, err := exec.Command(name, argv...).CombinedOutput()
		return string(out), err
	}
	if _, err := run(true, `printf x > "$1"`, filepath.Join(ws, "probe")); err != nil {
		t.Skipf("sandbox-exec cannot run here: %v", err)
	}

	for rel := range secrets {
		p := filepath.Join(home, rel)
		if out, err := run(false, `cat "$1"`, p); err != nil || out == "" {
			t.Fatalf("outside the sandbox %s should read: %v %q", rel, err, out)
		}
		if out, err := run(true, `cat "$1"`, p); err == nil || strings.Contains(out, "fake") {
			t.Errorf("a sandboxed read of %s went through: %q", rel, out)
		}
	}
	// GH_CONFIG_DIR=<real home>/.config/gh gh auth token needs that dir
	// readable.
	if out, err := run(true, `ls "$1"`, filepath.Join(home, ".config", "gh")); err == nil {
		t.Errorf("the real gh config dir was listable: %q", out)
	}
	// A service name no keychain holds, so nothing is revealed even if the
	// deny failed; exit 126 is the shell's "cannot execute".
	if out, err := run(true, `/usr/bin/security find-generic-password -s diel-sandbox-test-none -w`); err == nil || !strings.Contains(out, "not permitted") {
		t.Errorf("security ran inside the sandbox: %v %q", err, out)
	}
	if out, err := run(true, `/usr/bin/ssh -V`); err == nil || !strings.Contains(out, "not permitted") {
		t.Errorf("ssh ran inside the sandbox: %v %q", err, out)
	}
	if out, err := run(false, `"$1" get`, helper); err != nil || !strings.Contains(out, "password=fake") {
		t.Fatalf("outside the sandbox the fake helper should run: %v %q", err, out)
	}
	if out, err := run(true, `"$1" get`, helper); err == nil || strings.Contains(out, "password=fake") {
		t.Errorf("git-credential-osxkeychain ran inside the sandbox: %q", out)
	}
	connect := `/usr/bin/nc -U "$1" < /dev/null`
	if out, err := run(false, connect, sock); err != nil {
		t.Logf("nc cannot reach a unix socket outside the sandbox (%v %q); skipping the agent check", err, out)
	} else if out, err := run(true, connect, sock); err == nil {
		t.Errorf("the ssh agent socket was reachable inside the sandbox: %q", out)
	}

	iso := filepath.Join(os.TempDir(), "diel-sandbox-test-home")
	if err := os.MkdirAll(iso, 0o700); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(iso)
	for _, allowed := range []string{filepath.Join(ws, "memory.md"), filepath.Join(iso, ".gitconfig"), filepath.Join(iso, "scratch.txt")} {
		if out, err := run(true, `printf x > "$1" && cat "$1"`, allowed); err != nil || out != "x" {
			t.Errorf("a sandboxed write and read of %s failed: %v %q", allowed, err, out)
		}
	}
}

// A sandboxed run cannot exec /usr/bin/security, which semgrep's TLS stack
// runs to find the system roots, so the run gets SSL_CERT_FILE instead,
// unless the operator already set one.
func TestCertEnv(t *testing.T) {
	cert := filepath.Join(t.TempDir(), "cert.pem")
	if err := os.WriteFile(cert, []byte("pem"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := SystemCertFile
	t.Cleanup(func() { SystemCertFile = old })
	SystemCertFile = cert

	if got := CertEnv([]string{"PATH=/usr/bin"}); len(got) != 1 || got[0] != "SSL_CERT_FILE="+cert {
		t.Errorf("unset: got %q", got)
	}
	if got := CertEnv([]string{"SSL_CERT_FILE="}); len(got) != 1 {
		t.Errorf("empty SSL_CERT_FILE counts as unset: got %q", got)
	}
	for _, kv := range []string{"SSL_CERT_FILE=/op/ca.pem", "SSL_CERT_DIR=/op/certs"} {
		if got := CertEnv([]string{kv}); got != nil {
			t.Errorf("%s: operator setting must win, got %q", kv, got)
		}
	}
	SystemCertFile = filepath.Join(t.TempDir(), "missing.pem")
	if got := CertEnv(nil); got != nil {
		t.Errorf("missing bundle: got %q", got)
	}
}

// SBPL applies the last matching rule (issue #544): the workspace allow comes
// after the write denies, so it reopens the workspace inside a denied dir, and
// before the credential-store denies, so a secret inside the workspace stays
// denied.
func TestMacOSProfileWriteAllowOrder(t *testing.T) {
	home := t.TempDir()
	ws := filepath.Join(home, ".config", "ws")
	o := DefaultOptions(home, []string{"PATH=/usr/bin:/bin"})
	o.ReadDeny = append(o.ReadDeny, filepath.Join(ws, ".diel", "daemon.env"))
	o.WriteAllow = []string{ws}
	p := MacOSProfile(o)
	writeDeny := strings.Index(p, "(deny file-write*\n")
	allow := strings.Index(p, "(allow file-write*")
	readDeny := strings.Index(p, "(deny file-read* file-write*")
	if writeDeny < 0 || allow < 0 || readDeny < 0 || !(writeDeny < allow && allow < readDeny) {
		t.Fatalf("want write denies, then the allow, then the credential denies (at %d, %d, %d):\n%s", writeDeny, allow, readDeny, p)
	}
	if !strings.Contains(p[allow:readDeny], `(subpath "`+ws+`")`) {
		t.Errorf("the allow lacks the workspace:\n%s", p)
	}
	o.WriteAllow = nil
	if strings.Contains(MacOSProfile(o), "(allow file-write*") {
		t.Error("no WriteAllow, no allow block")
	}
}

// TestReadDenyCoversCommonCredentialStores (CU-4): the sandbox's read denies
// cover the other agents' logins, cloud and registry tokens, every CLI's
// ~/.config and the browsers' profiles, not only the gh, ssh and pass stores.
func TestReadDenyCoversCommonCredentialStores(t *testing.T) {
	home := t.TempDir()
	p := MacOSProfile(DefaultOptions(home, nil))
	for _, rel := range []string{".config", ".codex", ".claude", ".aws", ".docker", ".kube", ".npmrc", ".railway",
		"Library/Application Support/com.vercel.cli", "Library/Application Support/Google/Chrome", "Library/Cookies"} {
		if !strings.Contains(p, `(subpath "`+filepath.Join(home, rel)+`")`) {
			t.Errorf("profile does not deny reading %s", rel)
		}
	}
}

// TestWorkspaceInsideReadDenyIsReopened: a workspace under a read-denied dir
// (~/.config) is reopened after the denies, and a credential store inside it is
// denied again after that.
func TestWorkspaceInsideReadDenyIsReopened(t *testing.T) {
	home := t.TempDir()
	ws := filepath.Join(home, ".config", "ws")
	o := DefaultOptions(home, nil)
	o.WriteAllow = []string{ws}
	o.ReadDeny = append(o.ReadDeny, filepath.Join(ws, ".diel", "daemon.env"))
	p := MacOSProfile(o)
	deny := strings.Index(p, ";; The operator's credential stores.")
	reopen := strings.Index(p, ";; The run's own workspace, inside a denied dir.\n(allow file-read* file-write*")
	redeny := strings.Index(p, ";; Credential stores inside the workspace.\n(deny file-read* file-write*")
	if deny < 0 || reopen < deny || redeny < reopen ||
		!strings.Contains(p[reopen:redeny], `(subpath "`+ws+`")`) ||
		!strings.Contains(p[redeny:], `(subpath "`+filepath.Join(ws, ".diel", "daemon.env")+`")`) {
		t.Fatalf("want deny, then reopen of the workspace, then the in-workspace store denied again:\n%s", p)
	}
}
