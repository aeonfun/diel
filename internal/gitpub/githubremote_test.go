package gitpub

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeSSH puts an ssh on PATH that runs script, and empties the per-process
// alias cache so each test resolves afresh. The bound on one `ssh -G` is
// raised well past the default, so a /bin/sh fake on a loaded machine is not
// killed and read as unknown.
func fakeSSH(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	if script != "" {
		if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Cleanup(SetSSHResolveTimeout(time.Minute))
}

// An ssh that resolves gh-alias and github.com-work to github.com, as a Host
// block in ~/.ssh/config does, and leaves every other host as it is.
const aliasSSH = `for a; do h=$a; done
case $h in gh-alias|github.com-work) echo "user git"; echo "hostname github.com";; *) echo "hostname $h";; esac
`

func TestIsGitHubRemoteForms(t *testing.T) {
	fakeSSH(t, aliasSSH)
	for u, want := range map[string]bool{
		"https://github.com/o/r.git":             true,
		"git@github.com:o/r.git":                 true,
		"https://www.github.com/o/r":             true,
		"ssh://git@ssh.github.com:443/o/r":       true,
		"ssh://git@ssh.github.com/o/r.git":       true,
		"https://acme.ghe.com/o/r":               true,
		"git@acme.ghe.com:o/r.git":               true,
		"git@gh-alias:o/r.git":                   true,
		"ssh://git@gh-alias/o/r.git":             true,
		"git+ssh://git@gh-alias:22/o/r.git":      true,
		"git@github.com-work:o/r.git":            true,
		"https://gh-alias/o/r":                   false,
		"https://ghe.corp.example/o/r":           false,
		"https://ghe.com/o/r":                    false,
		"https://evilghe.com/o/r":                false,
		"git@gitlab.com:o/r.git":                 false,
		"git@-oProxyCommand=x:o/r.git":           false,
		"./dir:with/colon":                       false,
		"file:///srv/github.com/instance":        false,
		"https://gitlab.com/github.com/instance": false,
	} {
		if got := IsGitHubRemote(u); got != want {
			t.Errorf("IsGitHubRemote(%q) = %v, want %v", u, got, want)
		}
	}
}

// With no ssh on PATH an alias is simply not GitHub, and a known host still is.
func TestIsGitHubRemoteWithoutSSH(t *testing.T) {
	fakeSSH(t, "")
	if IsGitHubRemote("git@gh-alias:o/r.git") {
		t.Fatal("an unresolvable alias read as GitHub")
	}
	if github, known := GitHubRemoteKnown("git@gh-alias:o/r.git"); github || !known {
		t.Fatalf("no ssh: GitHubRemoteKnown = %v, %v, want a known not-GitHub", github, known)
	}
	if !IsGitHubRemote("git@github.com:o/r.git") {
		t.Fatal("github.com needs no ssh")
	}
}

// An ssh that exits non-zero (a bad alias, a broken config) is a known "not
// GitHub", not an unknown.
func TestGitHubRemoteKnownSSHFails(t *testing.T) {
	fakeSSH(t, "exit 255\n")
	if github, known := GitHubRemoteKnown("git@bad-alias:o/r.git"); github || !known {
		t.Fatalf("GitHubRemoteKnown = %v, %v, want a known not-GitHub", github, known)
	}
}

// An ssh that never answers is killed at sshResolveTimeout and the alias reads
// as unknown, so IsGitHubRemote says not GitHub but GitHubRemoteKnown says it
// does not know (#555). The answer is cached so the next call does not wait
// again, and it stays unknown.
func TestIsGitHubRemoteSSHHangTimesOut(t *testing.T) {
	oldTTY := stdinIsTerminal
	stdinIsTerminal = func() bool { return false }
	t.Cleanup(func() { stdinIsTerminal = oldTTY })
	// PATH holds only the fake ssh, so sleep must be found by absolute path.
	sleep := "/bin/sleep"
	if _, err := os.Stat(sleep); err != nil {
		t.Skip("no /bin/sleep")
	}
	fakeSSH(t, "exec "+sleep+" 30\n")
	bound := 300 * time.Millisecond
	t.Cleanup(SetSSHResolveTimeout(bound))

	start := time.Now()
	if github, known := GitHubRemoteKnown("git@hang-alias:o/r.git"); github || known {
		t.Fatalf("a hung ssh: GitHubRemoteKnown = %v, %v, want unknown", github, known)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("resolution took %s, want about %s", d, bound)
	}
	start = time.Now()
	if IsGitHubRemote("git@hang-alias:o/r.git") {
		t.Fatal("an unknown alias read as GitHub")
	}
	if _, known := GitHubRemoteKnown("ssh://git@hang-alias/o/r.git"); known {
		t.Fatal("the cached answer turned known")
	}
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Fatalf("later resolutions took %s, want the cached answer", d)
	}
}
