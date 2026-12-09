package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/configtrust"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/sandbox"
)

// realSandboxExec undoes TestMain's pin for one test: sandbox-exec counts as
// present where it really is.
func realSandboxExec(t *testing.T) {
	t.Helper()
	pinned := sandbox.ExecAvailable
	t.Cleanup(func() { sandbox.ExecAvailable = pinned })
	sandbox.ExecAvailable = func() bool {
		_, err := os.Stat(sandbox.ExecPath)
		return err == nil
	}
}

// sandboxedHome is a fake operator home for a real sandbox-exec test: darwin
// only, and outside os.TempDir(), whose denies sandboxOptions drops (a home
// under it would pass every write check for nothing).
func sandboxedHome(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("sandbox-exec is macOS only")
	}
	if _, err := os.Stat(sandbox.ExecPath); err != nil {
		t.Skip("no sandbox-exec")
	}
	home, err := os.MkdirTemp("/private/tmp", "aeon-sandbox-home-")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	if within(home, os.TempDir()) {
		t.Skipf("the fake home %s is under the temp dir %s", home, os.TempDir())
	}
	return home
}

// Issue #544: a workspace inside a write-denied dir (~/.config here) keeps
// the rest of that dir denied, the workspace writable and the daemon.env in
// it unreadable and unwritable. Run for real under sandbox-exec.
func TestSandboxWorkspaceInsideDeniedDir(t *testing.T) {
	t.Parallel()
	home := sandboxedHome(t)
	bin := filepath.Join(home, "bin")
	for _, ws := range []string{filepath.Join(home, ".config", "aeon-ws"), filepath.Join(home, "ws"), filepath.Join(bin, "ws")} {
		t.Run(strings.TrimPrefix(ws, home+"/"), func(t *testing.T) {
			if err := os.MkdirAll(filepath.Join(ws, ".aeon"), 0o755); err != nil {
				t.Fatal(err)
			}
			prof, cleanup, err := sandbox.WriteProfile(sandbox.MacOSProfile(sandboxOptions(home, ws, []string{"PATH=" + bin + ":/usr/bin:/bin"})))
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			write := func(path string) error {
				return exec.Command(sandbox.ExecPath, "-f", prof, "/bin/sh", "-c", `printf x > "$1"`, "sh", path).Run()
			}
			if err := write(filepath.Join(ws, "out.md")); err != nil {
				t.Fatalf("a sandboxed write inside the workspace was refused: %v", err)
			}
			for _, denied := range []string{
				filepath.Join(home, ".config", "launch-evil"),
				filepath.Join(bin, "git"),
				filepath.Join(home, ".zshrc"),
				filepath.Join(ws, ".aeon", "daemon.env"),
			} {
				if err := write(denied); err == nil {
					t.Errorf("a sandboxed write to %s went through", denied)
				}
			}
		})
	}
}

// A workspace that is the operator's home, or holds a persistence path,
// cannot be allowed without reopening what it holds, so the run is refused
// (whether or not the sandbox is required) rather than run unsandboxed.
func TestSandboxWorkspaceHoldingDeniedDirRefused(t *testing.T) {
	home := sandboxedHome(t)
	realSandboxExec(t)
	writeInstance(t, home)
	t.Setenv("HOME", home)
	t.Setenv("OPENROUTER_API_KEY", "or-key")
	t.Setenv("GITHUB_ACTIONS", "")
	cfg, err := config.Load(filepath.Join(home, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Sandbox.Mode = sandbox.ModeMacOS
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: fake, Git: noopGit{}, Notify: skipNotify{},
		Now: func() time.Time { return time.Date(2026, 10, 13, 6, 0, 0, 0, time.UTC) },
	})
	if err == nil || fake.calls != 0 {
		t.Fatalf("a run whose workspace is the home must not start: err=%v calls=%d", err, fake.calls)
	}
	if rec == nil || rec.Status != ledger.StatusCompleted || !strings.Contains(rec.Error, "sandbox cannot apply") || !strings.Contains(rec.Error, "is or holds "+home) || !strings.HasPrefix(rec.Sandbox, "unsupported: ") {
		t.Fatalf("record: %+v", rec)
	}

	for _, ws := range []string{home, filepath.Dir(home), filepath.Join(home, "Library"), "/opt", "/usr"} {
		if why := sandboxWorkspaceConflict(home, ws); why == "" {
			t.Errorf("workspace %s holds a denied place but has no conflict", ws)
		}
	}
	for _, ws := range []string{filepath.Join(home, ".config", "ws"), filepath.Join(home, "ws"), filepath.Join(home, "Library", "LaunchAgents", "ws"), filepath.Join(os.TempDir(), "ws")} {
		if why := sandboxWorkspaceConflict(home, ws); why != "" {
			t.Errorf("workspace %s: %s", ws, why)
		}
	}
}

// conflictHome is a fake operator home on the temp volume with os.TempDir()
// moved beside it, so sandboxWorkspaceConflict does not skip its places as
// temp ones. It runs on any OS: only the file identity checks are under test.
func conflictHome(t *testing.T) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), "operator-home")
	if err := os.MkdirAll(filepath.Join(home, ".config"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", t.TempDir())
	if within(home, os.TempDir()) {
		t.Skipf("the fake home %s is under the temp dir %s", home, os.TempDir())
	}
	return home
}

// Issue #588: on a case-insensitive volume a workspace spelled in another
// case is the same dir as a denied place or the home, and is refused like
// the matching spelling. Skipped where the temp volume is case-sensitive.
func TestSandboxWorkspaceCaseAliasRefused(t *testing.T) {
	home := conflictHome(t)
	if _, err := os.Stat(filepath.Join(home, ".CONFIG")); err != nil {
		t.Skip("the temp volume is case-sensitive")
	}
	homeAlias := filepath.Join(filepath.Dir(home), "Operator-Home")
	for _, ws := range []string{filepath.Join(home, ".Config"), filepath.Join(home, ".CONFIG"), homeAlias} {
		if why := sandboxWorkspaceConflict(home, ws); why == "" {
			t.Errorf("workspace %s is a denied place in another case but has no conflict", ws)
		}
	}
	for _, rel := range []string{".Config/ws", "Ws"} {
		ws := filepath.Join(home, rel)
		if err := os.MkdirAll(ws, 0o755); err != nil {
			t.Fatal(err)
		}
		if why := sandboxWorkspaceConflict(home, ws); why != "" {
			t.Errorf("workspace %s: %s", ws, why)
		}
	}
}

// A denied place that is a symlink has its target denied too, so a
// workspace that is or holds the target is refused like the place itself.
func TestSandboxWorkspaceSymlinkTargetRefused(t *testing.T) {
	home := conflictHome(t)
	dotfiles := filepath.Join(filepath.Dir(home), "dotfiles")
	if err := os.MkdirAll(filepath.Join(dotfiles, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dotfiles, "bin"), filepath.Join(home, "bin")); err != nil {
		t.Skip(err)
	}
	for _, ws := range []string{filepath.Join(dotfiles, "bin"), dotfiles} {
		if why := sandboxWorkspaceConflict(home, ws); why == "" || !strings.Contains(why, filepath.Join(home, "bin")) {
			t.Errorf("workspace %s holds the target of %s/bin: %q", ws, home, why)
		}
	}
	ws := filepath.Join(dotfiles, "ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if why := sandboxWorkspaceConflict(home, ws); why != "" {
		t.Errorf("workspace %s: %s", ws, why)
	}
}

// Per-workspace omp homes share one parent; each home's omp daemon database
// holds the env (provider key included) of the runs it served. A sandboxed
// run reads its own home and nothing else under that parent. Run for real
// under sandbox-exec.
func TestSandboxDeniesSiblingOmpHomes(t *testing.T) {
	home := sandboxedHome(t)
	if err := os.MkdirAll(filepath.Join(home, ".omp"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	tmp, err := os.MkdirTemp("", "aeon-iso-tmp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	t.Setenv("TMPDIR", tmp)
	t.Setenv("XDG_RUNTIME_DIR", "")
	wsA, wsB := filepath.Join(home, "wsA"), filepath.Join(home, "wsB")
	secret := func(ws string) string {
		t.Helper()
		_, iso, err := omp.IsolatedHomeFor("aeon", ws)
		if err != nil || iso == "" {
			t.Fatalf("IsolatedHomeFor(%s) = %q, %v", ws, iso, err)
		}
		p := filepath.Join(iso, ".omp", "run", "daemon", "daemon.db-wal")
		mustWrite(t, p, "OPENROUTER_API_KEY=sk-or-"+filepath.Base(ws))
		return p
	}
	own, sibling := secret(wsA), secret(wsB)
	if err := os.MkdirAll(wsA, 0o755); err != nil {
		t.Fatal(err)
	}
	o, err := withOmpHomes(sandboxOptions(home, wsA, []string{"PATH=/usr/bin:/bin"}), "aeon", wsA)
	if err != nil {
		t.Fatal(err)
	}
	prof, cleanup, err := sandbox.WriteProfile(sandbox.MacOSProfile(o))
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	read := func(p string) error { return exec.Command(sandbox.ExecPath, "-f", prof, "/bin/cat", p).Run() }
	if err := read(own); err != nil {
		t.Fatalf("the run's own omp home is not readable: %v", err)
	}
	if err := read(sibling); err == nil {
		t.Fatal("a sandboxed run read another workspace's omp daemon state")
	}
}

// A held aeon.toml edit is stored unredacted (0600, beside daemon.env): a
// sandboxed run may not read it, neither in the user config dir nor in the
// in-workspace fallback used when there is no config dir.
func TestSandboxDeniesHeldConfigEdits(t *testing.T) {
	home := sandboxedHome(t)
	ws := filepath.Join(home, "ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{home, ""} { // "": no user config dir
		t.Setenv("HOME", h)
		held, err := configtrust.HoldEdit(ws, "run-1", "base", []byte("# sk-or-held-secret\n"), false, "test", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		prof, cleanup, err := sandbox.WriteProfile(sandbox.MacOSProfile(sandboxOptions(home, ws, []string{"PATH=/usr/bin:/bin"})))
		if err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command(sandbox.ExecPath, "-f", prof, "/bin/cat", held).CombinedOutput()
		cleanup()
		if err == nil || strings.Contains(string(out), "held-secret") {
			t.Errorf("HOME=%q: a sandboxed run read the held aeon.toml copy %s: %q", h, held, out)
		}
	}
}
