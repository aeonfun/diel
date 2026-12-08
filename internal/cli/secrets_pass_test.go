package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/daemon"
	"github.com/aeonfun/aeon-next/internal/secrets"
)

// passStore makes a git-backed pass store with a fake pass (show and insert
// over <entry>.plain files beside each <entry>.gpg) and a fake gpg, and points
// PASSWORD_STORE_DIR at it.
func passStore(t *testing.T) string {
	t.Helper()
	store := filepath.Join(t.TempDir(), "store")
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PASSWORD_STORE_DIR", store)
	if err := os.WriteFile(filepath.Join(store, ".gpg-id"), []byte("KEY\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	pass := `#!/bin/sh
d="$PASSWORD_STORE_DIR"
case "$1" in
  show) if [ -f "$d/$2.plain" ]; then head -n1 "$d/$2.plain"; else echo "Error: $2 is not in the password store." >&2; exit 1; fi ;;
  insert) p="$4"; mkdir -p "$(dirname "$d/$p")"; cat > "$d/$p.plain"; : > "$d/$p.gpg"; echo "$AEON_PASS_HOOK" > "$d/hookenv" ;;
  *) exit 1 ;;
esac
`
	for name, body := range map[string]string{"pass": pass, "gpg": "#!/bin/sh\nexit 0\n"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	gitIn(t, store, "init", "-q")
	return store
}

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.email=t@t", "-c", "user.name=t"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), secrets.HookEnv+"=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func putEntry(t *testing.T, store, path, value string) {
	t.Helper()
	p := filepath.Join(store, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p+".plain", []byte(value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p+".gpg", []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A pass commit that adds or changes an entry under a registered
// workspace's prefix reaches its repo (gh secret set, value on stdin) and its
// daemon.env; entries of no workspace are left alone.
func TestPassHookPushesChangedEntries(t *testing.T) {
	cfg := secretsWorkspace(t, "\n[secrets]\npass_prefix = \"aeon/inst\"\n")
	gitIn(t, cfg.WorkspaceDir, "init", "-q")
	gitIn(t, cfg.WorkspaceDir, "remote", "add", "origin", "https://github.com/acme/inst.git")
	store := passStore(t)
	gh := fakeGH(t)
	if err := secrets.Register(cfg.WorkspaceDir); err != nil {
		t.Fatal(err)
	}
	putEntry(t, store, "aeon/inst/POSTHOG_KEY", "placeholder-hook-posthog")
	putEntry(t, store, "api/unrelated", "placeholder-unrelated")
	gitIn(t, store, "add", "-A")
	gitIn(t, store, "commit", "-qm", "Add given password")
	code, stderr := captureStderr(t, func() int { return secretsPassHook([]string{"--store", store}) })
	if code != 0 || strings.Contains(stderr, "placeholder") || !strings.Contains(stderr, "aeon: POSTHOG_KEY -> daemon.env and acme/inst") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if got := readFile(t, filepath.Join(gh, "stdin.POSTHOG_KEY")); strings.TrimSpace(got) != "placeholder-hook-posthog" {
		t.Fatalf("pushed %q", got)
	}
	argv := readFile(t, filepath.Join(gh, "argv"))
	if strings.Contains(argv, "placeholder") || strings.Contains(argv, "unrelated") {
		t.Fatalf("gh argv: %s", argv)
	}
	if got := daemon.EnvFileValue(cfg.WorkspaceDir, "POSTHOG_KEY"); got != "placeholder-hook-posthog" {
		t.Fatalf("daemon.env %q", got)
	}

	// A removal is reported, never deleted from the repo.
	_ = os.Remove(filepath.Join(gh, "argv"))
	gitIn(t, store, "rm", "-q", "aeon/inst/POSTHOG_KEY.gpg")
	gitIn(t, store, "commit", "-qm", "Remove")
	_, stderr = captureStderr(t, func() int { return secretsPassHook([]string{"--store", store}) })
	if !strings.Contains(stderr, "POSTHOG_KEY left pass") {
		t.Fatalf("removal: %q", stderr)
	}
	if _, err := os.Stat(filepath.Join(gh, "argv")); err == nil && strings.Contains(readFile(t, filepath.Join(gh, "argv")), "delete") {
		t.Fatal("the hook deleted a repo secret")
	}
}

// With no git pass store there is nothing to apply: a one-line skip, exit 0.
// A git error on a real store fails the hook instead of passing silently.
func TestPassHookNoStoreAndGitError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-store")
	code, stderr := captureStderr(t, func() int { return secretsPassHook([]string{"--store", missing}) })
	if code != 0 || strings.Contains(stderr, "fatal") || !strings.Contains(stderr, "nothing to apply") {
		t.Fatalf("no store: exit %d, stderr %q", code, stderr)
	}
	empty := t.TempDir()
	gitIn(t, empty, "init", "-q")
	code, stderr = captureStderr(t, func() int { return secretsPassHook([]string{"--store", empty}) })
	if code == 0 || !strings.Contains(stderr, "git diff-tree") {
		t.Fatalf("git error: exit %d, stderr %q", code, stderr)
	}
}

// set NAME stores the value in pass (with the store's hook off, since set
// pushes it itself), then daemon.env and the repo.
func TestSecretsSetStoresInPassAndPushes(t *testing.T) {
	cfg := secretsWorkspace(t, "\n[secrets]\npass_prefix = \"aeon/inst\"\n")
	store := passStore(t)
	gh := fakeGH(t)
	in := filepath.Join(t.TempDir(), "stdin")
	if err := os.WriteFile(in, []byte("placeholder-set-pass\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(in)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	code, stderr := captureStderr(t, func() int { return secretsSet(cfg, []string{"POSTHOG_KEY", "--repo", "acme/inst"}, f) })
	if code != 0 || strings.Contains(stderr, "placeholder") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if got := readFile(t, filepath.Join(store, "aeon", "inst", "POSTHOG_KEY.plain")); strings.TrimSpace(got) != "placeholder-set-pass" {
		t.Fatalf("pass got %q", got)
	}
	if got := strings.TrimSpace(readFile(t, filepath.Join(store, "hookenv"))); got != "off" {
		t.Fatalf("pass insert ran with the hook on (%q)", got)
	}
	if got := readFile(t, filepath.Join(gh, "stdin.POSTHOG_KEY")); strings.TrimSpace(got) != "placeholder-set-pass" {
		t.Fatalf("pushed %q", got)
	}
	if got := daemon.EnvFileValue(cfg.WorkspaceDir, "POSTHOG_KEY"); got != "placeholder-set-pass" {
		t.Fatalf("daemon.env %q", got)
	}

	// Without a pass folder, set says how to get one.
	cfg.Secrets.PassPrefix = ""
	code, stderr = captureStderr(t, func() int { return secretsSet(cfg, []string{"POSTHOG_KEY", "--no-push"}, f) })
	if code != 1 || !strings.Contains(stderr, "aeon secrets init") {
		t.Fatalf("no prefix: exit %d, stderr %q", code, stderr)
	}
}
