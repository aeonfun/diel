package gitpub

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A git command against a stalled remote used to block forever, and the run
// lock's renewal kept the workspace held the whole time (the watchdog only
// sees an unrenewed lock). Every engine git call is now bounded, and the whole
// process group goes with it, so a helper git spawned cannot linger.
func TestGitCommandTimesOutAndKillsItsHelpers(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	childPID := filepath.Join(dir, "child.pid")
	// A git that hangs like a push to a dead remote, with a child like git-remote-https.
	script := "#!/bin/sh\ncase \" $* \" in *\" --version \"*) exit 0;; esac\nsleep 60 &\necho $! > " + childPID + "\nwait\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	old, oldTTY := gitTimeout, stdinIsTerminal
	gitTimeout, stdinIsTerminal = 5*time.Second, func() bool { return false }
	t.Cleanup(func() { gitTimeout, stdinIsTerminal = old, oldTTY })

	// The first exec of a new binary can be slow on macOS; keep it out of the bound.
	if err := run(dir, "--version"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err := run(dir, "push", "origin", "main")
	if elapsed := time.Since(start); elapsed > 30*time.Second {
		t.Fatalf("git call took %s; it must be bounded", elapsed)
	}
	if err == nil || !strings.Contains(err.Error(), "git push origin main: timed out after") {
		t.Fatalf("err = %v", err)
	}
	raw, rerr := os.ReadFile(childPID)
	if rerr != nil {
		t.Fatal(rerr)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("git's child %d outlived the timeout", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestGhPRCreateTimesOut(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nsleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	old := ghTimeout
	ghTimeout = 500 * time.Millisecond
	t.Cleanup(func() { ghTimeout = old })
	start := time.Now()
	_, err := createPRViaGh(dir, Proposal{Title: "t", Body: "b", Branch: "x"})
	if time.Since(start) > 15*time.Second || err == nil || !strings.Contains(err.Error(), "timed out after") {
		t.Fatalf("err=%v after %s", err, time.Since(start))
	}
}

// When the pull before a push fails, the push is then rejected and only the
// push error used to come back ("non-fast-forward"), hiding the cause: a lab
// run lost its record that way with five identical push errors and no pull
// error in sight. Both now come back.
func TestPushResolvingKeepsThePullError(t *testing.T) {
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	local := filepath.Join(root, "local")
	git := func(dir string, args ...string) {
		t.Helper()
		if err := run(dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	git(root, "init", "-q", "--bare", remote)
	git(local, "init", "-q", "-b", "main")
	git(local, "config", "user.email", "t@t")
	git(local, "config", "user.name", "t")
	git(local, "remote", "add", "origin", remote)
	if err := os.WriteFile(filepath.Join(local, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(local, "add", "a.txt")
	git(local, "commit", "-q", "-m", "base")
	git(local, "push", "-q", "-u", "origin", "main")
	// The remote goes away: pull fails first, then push.
	if err := os.RemoveAll(remote); err != nil {
		t.Fatal(err)
	}
	old := pushRetryDelay
	pushRetryDelay = 0
	t.Cleanup(func() { pushRetryDelay = old })
	err := (Git{}).PushResolving(local, nil)
	if err == nil || !strings.Contains(err.Error(), "git pull --rebase") || !strings.Contains(err.Error(), "git push origin main") {
		t.Fatalf("want both the pull and the push failure, got %v", err)
	}
}

// A remote that times out once will time out again: the retry loop used to
// make five rounds of pull and push, ten bounded waits, while the run and
// publish locks stayed held. It now stops at the first timeout.
func TestPushResolvingStopsAfterATimeout(t *testing.T) {
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	local := filepath.Join(root, "local")
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][]string{{root, "init", "-q", "--bare", remote}, {local, "init", "-q", "-b", "main"}, {local, "config", "user.email", "t@t"}, {local, "config", "user.name", "t"}, {local, "remote", "add", "origin", remote}} {
		if err := run(c[0], c[1:]...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(local, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(local, "add", "a.txt"); err != nil {
		t.Fatal(err)
	}
	if err := run(local, "commit", "-q", "-m", "base"); err != nil {
		t.Fatal(err)
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not available")
	}
	bin := filepath.Join(root, "bin")
	calls := filepath.Join(root, "network-calls")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	// Network commands hang like a dead remote; everything else is real git.
	script := "#!/bin/sh\ncase \" $* \" in *\" pull \"*|*\" push \"*) echo x >> " + calls + "; exec sleep 60;; esac\nexec " + realGit + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// The first run of a new executable on macOS can take over a second while
	// it is assessed; run it once before shrinking the bound.
	if err := run(local, "--version"); err != nil {
		t.Fatal(err)
	}
	oldT, oldD := gitTimeout, pushRetryDelay
	gitTimeout, pushRetryDelay = 3*time.Second, 0
	t.Cleanup(func() { gitTimeout, pushRetryDelay = oldT, oldD })

	err = (Git{}).PushResolving(local, nil)
	if !errors.Is(err, errTimedOut) {
		raw, _ := os.ReadFile(calls)
		t.Fatalf("want a timeout, got %v (network calls: %q)", err, raw)
	}
	raw, _ := os.ReadFile(calls)
	if n := strings.Count(string(raw), "x"); n != 1 {
		t.Fatalf("%d network calls after a timeout, want 1", n)
	}
}

// Unattended, git starts in its own session: a process group that can be
// killed whole, with no controlling terminal for ssh to prompt on. The
// operator's ssh setup is not touched. At a terminal git stays in the
// operator's group, so Ctrl-C reaches it and ssh can still prompt.
func TestGitIsolationOnlyWhenUnattended(t *testing.T) {
	old := stdinIsTerminal
	t.Cleanup(func() { stdinIsTerminal = old })
	t.Setenv("GIT_SSH_COMMAND", "ssh -i /k")
	ctx := context.Background()
	for _, tty := range []bool{true, false} {
		stdinIsTerminal = func() bool { return tty }
		cmd := gitCommand(ctx, t.TempDir(), "status")
		isolated := cmd.SysProcAttr != nil && cmd.SysProcAttr.Setsid
		if isolated == tty {
			t.Fatalf("tty=%v: new session = %v", tty, isolated)
		}
		var ssh []string
		for _, kv := range cmd.Env {
			if strings.HasPrefix(kv, "GIT_SSH_COMMAND=") {
				ssh = append(ssh, kv)
			}
		}
		if len(ssh) != 1 || ssh[0] != "GIT_SSH_COMMAND=ssh -i /k" {
			t.Fatalf("tty=%v: the operator's ssh command was changed: %v", tty, ssh)
		}
	}
}

// A repository check that times out must fail the publish, not read as "not a
// repository" and report success with nothing pushed.
func TestTimedOutRepoCheckIsAnError(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\ncase \" $* \" in *\" --version \"*) exit 0;; esac\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	_ = run(dir, "--version")
	old := gitTimeout
	gitTimeout = time.Second
	t.Cleanup(func() { gitTimeout = old })
	if err := (Git{}).PushResolving(dir, nil); !errors.Is(err, errTimedOut) {
		t.Fatalf("PushResolving: want a timeout, got %v", err)
	}
	if _, err := (Git{}).CommitPaths(dir, []string{"a"}, "m"); !errors.Is(err, errTimedOut) {
		t.Fatalf("CommitPaths: want a timeout, got %v", err)
	}
	if err := (Git{}).Pull(dir); !errors.Is(err, errTimedOut) {
		t.Fatalf("Pull: want a timeout, got %v", err)
	}
	if _, err := (Git{}).Propose(dir, Proposal{Branch: "b"}); !errors.Is(err, errTimedOut) {
		t.Fatalf("Propose: want a timeout, got %v", err)
	}
	if _, err := (Git{}).HeadSHA(dir); !errors.Is(err, errTimedOut) {
		t.Fatalf("HeadSHA: want a timeout, got %v", err)
	}
}
