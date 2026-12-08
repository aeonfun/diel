package pack

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// gitFixture commits the hello pack into a fresh local repo and returns its
// file:// URL and the commit SHA. A file:// URL (not the bare path) makes fetch
// take the git clone path, so the tests exercise the real clone with no network.
func gitFixture(t *testing.T) (url, sha string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	repo := filepath.Join(t.TempDir(), "hello-pack")
	if err := os.CopyFS(repo, os.DirFS(filepath.Join("testdata", "hello"))); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-q", "-m", "pack")
	return "file://" + filepath.ToSlash(repo), git("rev-parse", "HEAD")
}

// TestInstallPinsGitCommit: installing from a git URL records the commit, and a
// full commit SHA passed as the ref checks out exactly that commit. git clone
// --branch rejects a SHA, so before the fix a SHA ref could never be fetched.
func TestInstallPinsGitCommit(t *testing.T) {
	t.Parallel()
	url, sha := gitFixture(t)
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ent, err := InstallWith(ws, url, "", InstallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if ent.Commit != sha {
		t.Fatalf("commit = %q, want %q", ent.Commit, sha)
	}
	ent, err = InstallWith(ws, url, sha, InstallOptions{})
	if err != nil {
		t.Fatalf("install at a commit SHA: %v", err)
	}
	if ent.Commit != sha {
		t.Fatalf("commit at SHA ref = %q, want %q", ent.Commit, sha)
	}
}

// TestVerifyInstalledGitPack: a pack installed from git verifies against the
// pinned commit its lock entry records.
func TestVerifyInstalledGitPack(t *testing.T) {
	t.Parallel()
	url, _ := gitFixture(t)
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallWith(ws, url, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	rep, err := VerifyInstalled(ws, "hello", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Passed {
		t.Fatalf("git-installed pack failed verify at %q: %+v", rep.Failed, rep.Steps)
	}
	lock, _ := LoadLock(ws)
	if !lock.Packs[0].Verified {
		t.Fatal("lock entry not marked verified")
	}
}

// isolateGit keeps the operator's git config (credential helpers, url rewrites)
// out of a fetch test, and arms an inherited GIT_ASKPASS that leaves a marker
// file when git calls it. It returns the marker path.
func isolateGit(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	dir := t.TempDir()
	global := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(global, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "asked")
	askpass := filepath.Join(dir, "askpass.sh")
	if err := os.WriteFile(askpass, []byte("#!/bin/sh\ntouch '"+marker+"'\necho x\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_ASKPASS", askpass)
	return marker
}

// TestFetchNeverPrompts: with NonInteractive (the TUI) a remote that asks for
// credentials fails the install instead of prompting. Under the TUI a terminal
// or askpass prompt would block forever, so an inherited GIT_ASKPASS must not
// be called either.
func TestFetchNeverPrompts(t *testing.T) {
	marker := isolateGit(t)
	url := authServer(t)
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallWith(ws, url, "", InstallOptions{NonInteractive: true}); err == nil {
		t.Fatal("an unauthenticated fetch should fail")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("fetch called the inherited GIT_ASKPASS; it must never prompt")
	}
}

// TestFetchCLIMayPrompt: without NonInteractive (the CLI) git keeps its usual
// credential flow, so an operator at a terminal can still answer it. The
// inherited GIT_ASKPASS stands in for that answer here.
func TestFetchCLIMayPrompt(t *testing.T) {
	marker := isolateGit(t)
	url := authServer(t)
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallWith(ws, url, "", InstallOptions{}); err == nil {
		t.Fatal("the askpass answer is wrong; the fetch should still fail")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("a CLI fetch should reach the credential prompt (GIT_ASKPASS), as it did before")
	}
}

// authServer is a git remote that always asks for credentials.
func authServer(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="pack"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/pack.git"
}

// fakeGit puts a "git" shell script ahead of the real one on PATH, for tests
// that check how runGit starts git rather than what git does.
func fakeGit(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// TestFetchRefusesGitOptionSource: a pack source or ref that begins with "-" is
// an argument injection, since git would read it as an option (--upload-pack=...
// runs a command). Sources live in packs/lock.json and VerifyInstalled re-fetches
// them unattended, so fetch must refuse such a value before it reaches git. The
// fake git records every invocation; the injected option must never show up.
func TestFetchRefusesGitOptionSource(t *testing.T) {
	log := filepath.Join(t.TempDir(), "gitlog")
	fakeGit(t, "printf '%s\\n' \"$*\" >> '"+log+"'\nexit 0\n")

	const injected = "--upload-pack=touch /tmp/pwned"
	cases := []struct {
		name, src, ref string
	}{
		{"source", injected, ""},
		{"ref", "file:///nonexistent/pack.git", injected},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, cleanup, err := fetch(tc.src, tc.ref, false)
			if cleanup != nil {
				cleanup()
			}
			if err == nil {
				t.Fatal("fetch accepted a dash-leading source/ref; it must refuse the argument injection")
			}
		})
	}
	if raw, _ := os.ReadFile(log); strings.Contains(string(raw), injected) {
		t.Fatalf("git was invoked with the injected option:\n%s", raw)
	}
}

// TestRemoteHeadRefusesGitOptionSource: RemoteHead runs git ls-remote on the
// lock source on every update check (UpdateTick, `aeon update`), before any
// fetch. A dash-leading source still passes RemoteSource when it holds "://", so
// RemoteHead must refuse it too rather than hand git an --upload-pack option.
func TestRemoteHeadRefusesGitOptionSource(t *testing.T) {
	log := filepath.Join(t.TempDir(), "gitlog")
	fakeGit(t, "printf '%s\\n' \"$*\" >> '"+log+"'\nexit 0\n")

	const injected = "--upload-pack=touch /tmp/pwned;://x"
	if !RemoteSource(injected) {
		t.Fatal("the injected source should look remote, as it does to update.packStatus")
	}
	cases := []struct {
		name, src, ref string
	}{
		{"source", injected, ""},
		{"ref", "file:///nonexistent/pack.git", injected},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := RemoteHead(context.Background(), tc.src, tc.ref); err == nil {
				t.Fatal("RemoteHead accepted a dash-leading source/ref; it must refuse the argument injection")
			}
		})
	}
	if raw, _ := os.ReadFile(log); strings.Contains(string(raw), injected) {
		t.Fatalf("git was invoked with the injected option:\n%s", raw)
	}
}

// TestRunGitBatchEnv: only NonInteractive turns off git's prompts, and ssh gets
// batch mode unless the operator already set an ssh command.
func TestRunGitBatchEnv(t *testing.T) {
	out := filepath.Join(t.TempDir(), "env")
	fakeGit(t, "env > '"+out+"'\n")
	for _, k := range []string{"GIT_TERMINAL_PROMPT", "GIT_ASKPASS", "GCM_INTERACTIVE", "GIT_SSH_COMMAND", "GIT_SSH", "SSH_ASKPASS_REQUIRE"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	env := func(batch bool) string {
		t.Helper()
		if _, err := runGit(context.Background(), batch, "", "version"); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	got := env(true)
	for _, want := range []string{"GIT_TERMINAL_PROMPT=0\n", "GIT_ASKPASS=\n", "GCM_INTERACTIVE=never\n", "GIT_SSH_COMMAND=ssh -o BatchMode=yes\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("batch env lacks %q:\n%s", want, got)
		}
	}
	got = env(false)
	for _, bad := range []string{"GIT_TERMINAL_PROMPT=", "GIT_ASKPASS=", "GCM_INTERACTIVE=", "GIT_SSH_COMMAND="} {
		if strings.Contains(got, bad) {
			t.Fatalf("a CLI fetch must keep git's prompts, but env has %q", bad)
		}
	}
	t.Setenv("GIT_SSH_COMMAND", "ssh -i /k")
	if got := env(true); !strings.Contains(got, "GIT_SSH_COMMAND=ssh -i /k\n") || strings.Contains(got, "BatchMode") {
		t.Fatalf("an operator GIT_SSH_COMMAND must win:\n%s", got)
	}
}

// TestRunGitTimeoutKillsHelpers: a timeout kills git's whole process group, so
// a helper it started (git-remote-https, ssh) does not outlive it. A batch git
// also has no controlling terminal to prompt on.
func TestRunGitTimeoutKillsHelpers(t *testing.T) {
	old := fetchTimeout
	// The deadline has to outlast process start, not just the fixture's own
	// work. The fixture reaches its first line in ~30ms from a shell, but
	// starting it through runGit from the test binary costs ~550ms idle and
	// several seconds while the rest of the suite runs - so a fixed 500ms (or
	// any constant) killed the process group before the fixture recorded its
	// child's pid, and the test failed reading that file instead of on the
	// behaviour it asserts. Measure this machine's exec cost and clear it.
	// What is asserted is that a timeout kills git's whole process group; the
	// deadline's value is incidental.
	fakeGit(t, "exit 0\n")
	startCost := time.Now()
	if _, err := runGit(context.Background(), false, "", "version"); err != nil {
		t.Fatalf("calibration run: %v", err)
	}
	fetchTimeout = 4*time.Since(startCost) + time.Second
	t.Cleanup(func() { fetchTimeout = old })
	oldTTY := hasTTY
	hasTTY = func() bool { return false }
	t.Cleanup(func() { hasTTY = oldTTY })
	for _, batch := range []bool{true, false} {
		dir := t.TempDir()
		pidFile := filepath.Join(dir, "pid")
		ttyFile := filepath.Join(dir, "tty")
		fakeGit(t, "if (: </dev/tty) 2>/dev/null; then echo yes > '"+ttyFile+"'; else echo no > '"+ttyFile+"'; fi\n"+
			"sleep 60 &\necho $! > '"+pidFile+"'\nwait\n")
		ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
		_, err := runGit(ctx, batch, "", "fetch")
		cancel()
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("batch=%v: err = %v, want a timeout", batch, err)
		}
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			t.Fatal(err)
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
		deadline := time.Now().Add(5 * time.Second)
		for syscall.Kill(pid, 0) == nil {
			if time.Now().After(deadline) {
				_ = syscall.Kill(pid, syscall.SIGKILL)
				t.Fatalf("batch=%v: git's child %d outlived the timeout", batch, pid)
			}
			time.Sleep(50 * time.Millisecond)
		}
		if tty, _ := os.ReadFile(ttyFile); batch && strings.TrimSpace(string(tty)) != "no" {
			t.Fatalf("a batch git could open /dev/tty (%q); it must have no controlling terminal", tty)
		}
	}
}

// TestInstallFromGitCopiesNoDotGit: a pack cloned by git installs as plain
// files. Its .git dir would make packs/<name> a nested repo, which the
// workspace commits as a gitlink. A local source that is itself a checkout is
// copied without its .git too.
func TestInstallFromGitCopiesNoDotGit(t *testing.T) {
	t.Parallel()
	url, _ := gitFixture(t)
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallWith(ws, url, "", InstallOptions{NonInteractive: true}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"packs/hello/.git", "skills/hello-pack/.git"} {
		if _, err := os.Stat(filepath.Join(ws, p)); !os.IsNotExist(err) {
			t.Fatalf("%s was copied (err=%v)", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(ws, "packs", "hello", "pack.toml")); err != nil {
		t.Fatal("the pack files should be copied")
	}

	local := strings.TrimPrefix(url, "file://")
	mustWriteFile(t, filepath.Join(local, "skills", "hello-pack", ".git"), "gitdir: /elsewhere\n")
	ws2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws2, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallWith(ws2, local, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"packs/hello/.git", "packs/hello/skills/hello-pack/.git", "skills/hello-pack/.git"} {
		if _, err := os.Stat(filepath.Join(ws2, p)); !os.IsNotExist(err) {
			t.Fatalf("%s was copied from a local checkout (err=%v)", p, err)
		}
	}
}

// TestFetchTimesOut: a remote that never answers fails the install once
// fetchTimeout passes, rather than hanging the caller.
func TestFetchTimesOut(t *testing.T) {
	isolateGit(t)
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-done:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(done) })
	old := fetchTimeout
	fetchTimeout = 500 * time.Millisecond
	t.Cleanup(func() { fetchTimeout = old })
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err := InstallWith(ws, srv.URL+"/pack.git", "", InstallOptions{})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v, want a timeout", err)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Fatalf("fetch took %s; the timeout did not bound it", d)
	}
}

// TestInstallRejectsUnknownSourceBeforeGit: a source that is no catalog name,
// path or git remote fails with what was expected, not with git's clone error.
func TestInstallRejectsUnknownSourceBeforeGit(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(ws, "nope")
	cases := []struct {
		name, src string
		want      []string
	}{
		{"case miss of a catalog name", "Research", []string{`"Research" is not a catalog pack`, "research, integrations", "did you mean research?", "aeon pack catalog"}},
		{"unknown word", "nosuch", []string{`"nosuch" is not a catalog pack`, "aeon pack catalog"}},
		{"relative path that does not exist", "./nonexistent", []string{`path "./nonexistent" does not exist`}},
		{"absolute path that does not exist", missing, []string{"does not exist"}},
		{"home path that does not exist", "~/nonexistent-pack", []string{"does not exist"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := InstallWith(ws, c.src, "", InstallOptions{})
			if err == nil {
				t.Fatal("install succeeded")
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("err = %q, want it to contain %q", err, w)
				}
			}
			if strings.Contains(err.Error(), "git clone") {
				t.Errorf("err = %q, git was run", err)
			}
			if c.name != "case miss of a catalog name" && strings.Contains(err.Error(), "did you mean") {
				t.Errorf("err = %q, unexpected hint", err)
			}
		})
	}
}

func TestCheckSourceShapeLeavesRemotesToGit(t *testing.T) {
	t.Parallel()
	for _, src := range []string{
		"https://example.invalid/o/r.git", "http://example.invalid/o/r.git",
		"ssh://git@example.invalid/o/r.git", "git@example.invalid:o/r.git",
		"file:///nonexistent/repo#sub",
		// scp form without a user: a host name or an ssh host alias.
		"github.com:aeonfun/aeon-next.git", "gh-work:org/repo", "myhost:/srv/git/pack.git",
	} {
		if err := CheckSourceShape(src); err != nil {
			t.Errorf("%s: %v", src, err)
		}
	}
	if err := CheckSourceShape(t.TempDir()); err != nil {
		t.Errorf("existing dir: %v", err)
	}
}

// TestCheckSourceShapeRefusesPathsWithColons: a colon alone does not make a
// remote. A slash before it, a leading ./ or a Windows drive keeps the source a
// path, so a missing one is refused before git, with no doubled prefix.
func TestCheckSourceShapeRefusesPathsWithColons(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ src, want string }{
		{"Research", `"Research" is not a catalog pack`},
		{"nosuch", `"nosuch" is not a catalog pack`},
		{"packs/my:pack", `"packs/my:pack" is not a catalog pack`},
		{"./no:such", `path "./no:such" does not exist`},
		{`C:\nonexistent\pack`, "does not exist"},
		{"C:/nonexistent/pack", `path "C:/nonexistent/pack" does not exist`},
		{"~/nonexistent-pack", "does not exist"},
	} {
		err := CheckSourceShape(c.src)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to contain %q", c.src, err, c.want)
			continue
		}
		if strings.HasPrefix(err.Error(), "pack install:") {
			t.Errorf("%s: err = %q, the caller adds the pack install prefix", c.src, err)
		}
	}
}

// TestInstallFailedCloneKeepsGitError: a remote that cannot be cloned still
// reports git's own error.
func TestInstallFailedCloneKeepsGitError(t *testing.T) {
	t.Parallel()
	url, _ := gitFixture(t)
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := InstallWith(ws, url+"-missing", "", InstallOptions{})
	if err == nil || !strings.Contains(err.Error(), "git clone") || strings.Contains(err.Error(), "catalog") {
		t.Fatalf("err = %v, want git's clone error", err)
	}
}
