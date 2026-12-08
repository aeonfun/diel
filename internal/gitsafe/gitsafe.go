// Package gitsafe holds the settings every git command the engine runs
// forces on the command line, where they outrank every config file. A skill
// can write the checkout's .git/config (the run guard restores it), and an
// unsandboxed one, or a sandbox that only denied reads, could write
// ~/.gitconfig; either way a commit, pull or push the engine runs next, with
// its tokens and daemon.env in the environment, must not run a program the
// skill named there: a hook, an fsmonitor, a signing program, an ssh
// command, a pager or editor, an askpass helper, a global attributes file
// that applies a filter, or an external diff.
//
// A filter, merge or diff driver is a command any config layer can define
// under any name, so no -c can switch them all off. What runs one is an
// attribute naming it, so the attributes are taken away instead: the in-tree
// .gitattributes are read from the empty tree (--attr-source), the global
// attributes file is /dev/null, the system one is off (GIT_ATTR_NOSYSTEM) and
// the runner pins .git/info. With no attribute naming a driver, none runs.
package gitsafe

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/aeonfun/aeon-next/internal/procgroup"
)

// emptyTree is git's empty tree, which every repository resolves.
const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// Args are the -c settings, to go before the git subcommand. The credential
// helper is left alone: pushes use the operator's (gh) or the engine's own.
var Args = []string{
	"-c", "core.hooksPath=" + os.DevNull,
	"-c", "core.fsmonitor=false",
	"-c", "maintenance.auto=false",
	"-c", "commit.gpgSign=false",
	"-c", "tag.gpgSign=false",
	"-c", "push.gpgSign=false",
	"-c", "gpg.program=false",
	"-c", "gpg.ssh.program=false",
	"-c", "gpg.x509.program=false",
	"-c", "core.sshCommand=ssh",
	"-c", "core.pager=cat",
	"-c", "core.editor=true",
	"-c", "sequence.editor=true",
	"-c", "core.askPass=",
	"-c", "core.attributesFile=" + os.DevNull,
	"-c", "diff.external=",
	"-c", "protocol.ext.allow=never",
}

// probeTimeout bounds the --attr-source probe. `git version` answers at once;
// a git that hangs on it (a wedged wrapper, a stuck NFS PATH entry) would
// otherwise block the first engine git command, and every one waiting on the
// probe, past its own bound and hold the run lock. A var so a test can shorten
// it.
var probeTimeout = 5 * time.Second

// probe caches the answer of the --attr-source probe. done is set only once git
// answered (yes or no): a probe that timed out is not cached, so the next
// engine git command asks again and a passing stall does not turn the flag off
// for the whole process.
var probe struct {
	mu   sync.Mutex
	done bool
	flag []string
}

// attrSource is --attr-source=<empty tree> when git has the option (2.40 and
// later); an older git exits on it, so there it is left out and the in-tree
// .gitattributes still apply. A probe that runs past probeTimeout is killed
// with its whole process group and counts as unsupported for this call only.
func attrSource() []string {
	probe.mu.Lock()
	defer probe.mu.Unlock()
	if probe.done {
		return probe.flag
	}
	flag := "--attr-source=" + emptyTree
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", flag, "version")
	procgroup.Bound(cmd)
	err := cmd.Run()
	procgroup.Reap(cmd)
	if ctx.Err() != nil {
		return nil
	}
	probe.done = true
	if err != nil {
		probe.flag = nil
	} else {
		probe.flag = []string{flag}
	}
	return probe.flag
}

// AttrSourceSupported reports whether the git on PATH takes --attr-source,
// so the in-tree .gitattributes are switched off for every engine git
// command. On an older git they still apply; doctor warns about it.
func AttrSourceSupported() bool { return attrSource() != nil }

// versionTimeout bounds Version. `git version` answers at once; a git that
// hangs on it (a wedged wrapper, a stuck NFS PATH entry) would otherwise hang
// doctor. A var so a test can shorten it.
var versionTimeout = 5 * time.Second

// Version is the `git version` line of the git on PATH. A git that runs past
// versionTimeout is killed with its whole process group and Version returns
// "git version: timed out after 5s"; a git that does not run returns its error.
func Version() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), versionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "version")
	procgroup.Bound(cmd)
	out, err := cmd.Output()
	procgroup.Reap(cmd)
	if ctx.Err() != nil {
		return "", fmt.Errorf("git version: timed out after %s", versionTimeout)
	}
	if err != nil {
		return "", fmt.Errorf("git version: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// Command is exec.CommandContext for git with Args in front of args and Env
// as its environment.
func Command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", With(args...)...)
	cmd.Env = Env(os.Environ())
	return cmd
}

// With returns Args (and the attribute source) followed by args.
func With(args ...string) []string {
	return append(append(append([]string{}, Args...), attrSource()...), args...)
}

// Env returns env with the system attributes file off, which no -c can set.
// The global and system config files stay on: the operator's identity and
// credential helper live there (and the job's on Actions), and with no
// attribute naming a driver they cannot run one.
func Env(env []string) []string {
	return append(env, "GIT_ATTR_NOSYSTEM=1")
}
