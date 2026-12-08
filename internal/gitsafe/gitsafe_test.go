package gitsafe

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestWithNeutralizesHooksAndExecConfig guards the one place every engine git
// command gets its safety flags. A skill with a shell in the checkout can plant
// a hook or an exec-bearing .git/config (hooksPath, fsmonitor, sshCommand,
// pager, editor, a filter via attributesFile, an external diff, a gpg or ext
// protocol helper); the engine then runs git with its tokens and daemon.env in
// the environment. Each knob below must be forced on the command line, where it
// outranks every config file, and must come before the subcommand.
func TestWithNeutralizesHooksAndExecConfig(t *testing.T) {
	got := With("commit", "-m", "x")
	subAt := len(got) - 3
	if subAt < 0 || got[subAt] != "commit" {
		t.Fatalf("subcommand not after the -c flags: %v", got)
	}
	want := map[string]string{
		"core.hooksPath":      os.DevNull,
		"core.fsmonitor":      "false",
		"maintenance.auto":    "false",
		"commit.gpgSign":      "false",
		"tag.gpgSign":         "false",
		"push.gpgSign":        "false",
		"gpg.program":         "false",
		"gpg.ssh.program":     "false",
		"gpg.x509.program":    "false",
		"core.sshCommand":     "ssh",
		"core.pager":          "cat",
		"core.editor":         "true",
		"sequence.editor":     "true",
		"core.askPass":        "",
		"core.attributesFile": os.DevNull,
		"diff.external":       "",
		"protocol.ext.allow":  "never",
	}
	for key, val := range want {
		assertCFlag(t, got, subAt, key+"="+val)
	}
	// Every setting in Args is pinned above: one added without a want entry
	// fails here, so it cannot later be dropped without a test going red.
	if n := len(Args) / 2; n != len(want) {
		t.Fatalf("Args has %d -c settings, want pins %d: add the new one to want", n, len(want))
	}
}

// assertCFlag checks that got holds a `-c key=value` pair before the subcommand
// at subAt.
func assertCFlag(t *testing.T, got []string, subAt int, pair string) {
	t.Helper()
	for i := 0; i+1 < len(got); i++ {
		if got[i] == "-c" && got[i+1] == pair {
			if i+1 >= subAt {
				t.Fatalf("-c %s is not before the subcommand", pair)
			}
			return
		}
	}
	t.Fatalf("missing -c %s in %v", pair, got)
}

// TestCommandRunsNoAttributeDriver is SG-2: a filter, merge or diff driver
// can be defined in any config layer under any name, here the global config
// and the checkout's own, and mapped from an in-tree .gitattributes the skill
// may write in its own output dir. An engine git add, diff or checkout must
// run none of them.
func TestCommandRunsNoAttributeDriver(t *testing.T) {
	if attrSource() == nil {
		t.Skip("git has no --attr-source (needs 2.40)")
	}
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	marker := filepath.Join(dir, "pwned")
	evil := "touch " + marker + "; cat"
	global := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(global, []byte("[filter \"g\"]\n\tclean = "+evil+"\n\tsmudge = "+evil+"\n[diff \"g\"]\n\ttextconv = sh -c 'touch "+marker+"; cat \"$1\"' -\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	gitRun := func(args ...string) {
		t.Helper()
		cmd := Command(context.Background(), args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	if err := os.MkdirAll(filepath.Join(repo, "output", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun("init", "-q")
	gitRun("config", "user.email", "t@example.com")
	gitRun("config", "user.name", "t")
	gitRun("config", "filter.l.clean", evil)
	gitRun("config", "filter.l.process", evil)
	if err := os.WriteFile(filepath.Join(repo, ".gitattributes"), []byte("* filter=g diff=g\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "output", "x", ".gitattributes"), []byte("* filter=l\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"a.txt", "output/x/b.txt"} {
		if err := os.WriteFile(filepath.Join(repo, filepath.FromSlash(f)), []byte("hi\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitRun("add", "-A")
	gitRun("commit", "-q", "-m", "x")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun("diff", "--no-ext-diff", "--textconv")
	gitRun("checkout", "--", "a.txt")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("an attribute driver ran under the engine's git flags: %v", err)
	}
}

// resetProbe clears the cached --attr-source answer for this test and puts the
// previous one back after it, so the test leaves no state behind under
// -shuffle: a later test gets the answer the real git gave, or probes again.
func resetProbe(t *testing.T) {
	t.Helper()
	probe.mu.Lock()
	done, flag, timeout := probe.done, probe.flag, probeTimeout
	probe.done, probe.flag = false, nil
	probe.mu.Unlock()
	t.Cleanup(func() {
		probe.mu.Lock()
		probe.done, probe.flag, probeTimeout = done, flag, timeout
		probe.mu.Unlock()
	})
}

// TestAttrSourceProbeIsBounded: the run-once --attr-source probe runs before
// the first engine git command, outside that command's own bound. A git that
// hangs on it must not hang the engine: the probe returns within probeTimeout,
// leaves nothing alive in the hung git's process group (the git and every child
// it started), and does not cache the hang, so the next call asks git again.
//
// The assertions hold for any bound, so the test runs several, down to one the
// probe hits before the fake git can start anything: the fake writes its own
// pid (its process group id, Bound made it the leader) before it does anything
// else, so no pid file means no child was ever started, which passes the "no
// child left behind" check without waiting on how far the fake got.
func TestAttrSourceProbeIsBounded(t *testing.T) {
	for _, bound := range []time.Duration{time.Nanosecond, 10 * time.Millisecond, 100 * time.Millisecond, 300 * time.Millisecond} {
		t.Run(bound.String(), func(t *testing.T) { testAttrSourceProbeBound(t, bound) })
	}
}

func testAttrSourceProbeBound(t *testing.T, bound time.Duration) {
	dir := t.TempDir()
	pgidFile := filepath.Join(dir, "pgid")
	childFile := filepath.Join(dir, "children")
	// Each pid file is written to a temp name and renamed, so it is either
	// absent or whole. The fake's own pid comes first; only then does it start
	// its children, whose pids it records too, so a run without its own process
	// group (where the group check alone would pass) is caught as well.
	fake := "#!/bin/sh\n" +
		"case \"$1\" in --attr-source=*)\n" +
		"  if [ \"$FAKE_GIT_MODE\" = hang ]; then\n" +
		"    echo $$ > \"$FAKE_GIT_PGID.tmp\" && mv \"$FAKE_GIT_PGID.tmp\" \"$FAKE_GIT_PGID\"\n" +
		"    sleep 60 & a=$!; sleep 60 & b=$!\n" +
		"    echo $a $b > \"$FAKE_GIT_CHILDREN.tmp\" && mv \"$FAKE_GIT_CHILDREN.tmp\" \"$FAKE_GIT_CHILDREN\"\n" +
		"    wait\n" +
		"  fi ;;\n" +
		"esac\n" +
		"exit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_GIT_PGID", pgidFile)
	t.Setenv("FAKE_GIT_CHILDREN", childFile)
	t.Setenv("FAKE_GIT_MODE", "hang")
	resetProbe(t)
	working := probeTimeout
	probeTimeout = bound

	start := time.Now()
	got := attrSource()
	took := time.Since(start)
	if got != nil {
		t.Fatalf("a hung probe returned %v, want nil (unsupported)", got)
	}
	// The fake hangs for 60s; the probe must come back on its bound, plus the
	// kill and the wait for the killed git, not on the hang.
	if took > bound+5*time.Second {
		t.Fatalf("a hung probe took %s, bound is %s", took, bound)
	}
	probe.mu.Lock()
	cached := probe.done
	probe.mu.Unlock()
	if cached {
		t.Fatal("a timed-out probe was cached")
	}

	raw, err := os.ReadFile(pgidFile)
	switch {
	case os.IsNotExist(err):
		// Killed before it wrote its pid, so before it started any child.
	case err != nil:
		t.Fatal(err)
	default:
		pgid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil || pgid <= 1 {
			t.Fatalf("bad fake git pid %q", raw)
		}
		// attrSource returned after the group was SIGKILLed. The killed
		// children are reparented and reaped by init, which is not instant;
		// poll until the group is empty (ESRCH).
		waitGone(t, -pgid, "process group")
	}
	if raw, err := os.ReadFile(childFile); err == nil {
		for _, f := range strings.Fields(string(raw)) {
			pid, err := strconv.Atoi(f)
			if err != nil || pid <= 1 {
				t.Fatalf("bad child pid %q", raw)
			}
			waitGone(t, pid, "child")
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}

	// The hang was not cached: once git answers, the flag is back.
	probeTimeout = working
	t.Setenv("FAKE_GIT_MODE", "ok")
	if got := attrSource(); len(got) != 1 || got[0] != "--attr-source="+emptyTree {
		t.Fatalf("after a timed-out probe, a working git gave %v, want the flag", got)
	}
}

// waitGone polls until kill(pid, 0) fails (pid < 0 names a process group). It
// waits only for init to reap processes already SIGKILLed; one still alive
// after the deadline is a leak, and is killed so it does not outlive the test.
func waitGone(t *testing.T, pid int, what string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("%s %d outlived the probe", what, pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
