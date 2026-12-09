package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/daemon"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/sandbox"
)

// isolateDaemonEnv points the user config dir (and so daemon.env) at a temp
// dir on every OS and clears the daemon.env keys from the environment.
func isolateDaemonEnv(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	for _, k := range daemon.EnvKeys {
		t.Setenv(k, "")
	}
}

// Issue #474: without the sandbox a skill can read daemon.env, so every value
// in it (channel tokens and every provider key, not just the run's provider)
// is masked from what the run commits, and none of it is handed to omp.
func TestRunRedactsDaemonEnvValues(t *testing.T) {
	isolateDaemonEnv(t)
	root := t.TempDir()
	writeInstance(t, root)
	const (
		botToken = "placeholder-daemon-env-a"
		orKey    = "placeholder-daemon-env-b"
		hook     = "https://hooks.example.test/placeholder-legacy-only"
	)
	if err := daemon.WriteEnvFile(root, []byte("TELEGRAM_BOT_TOKEN='"+botToken+"'\nOPENROUTER_API_KEY="+orKey+"\n")); err != nil {
		t.Fatal(err)
	}
	// A legacy in-workspace file an older binary left is masked too.
	legacy := filepath.Join(root, ".aeon", "daemon.env")
	mustWrite(t, legacy, "SLACK_WEBHOOK_URL="+hook+"\n")

	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{text: "read ../daemon.env: " + botToken + " " + orKey + " " + hook + " done"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 10, 8, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	out, _ := os.ReadFile(filepath.Join(root, "output", "heartbeat", "latest.md"))
	files := map[string][]byte{"latest.md": out}
	if rec.ResultPath != "" {
		files["result"], _ = os.ReadFile(rec.ResultFile(root))
	}
	for name, body := range files {
		for _, secret := range []string{botToken, orKey, hook} {
			if strings.Contains(string(body), secret) {
				t.Fatalf("daemon.env value %q leaked into %s: %q", secret, name, body)
			}
		}
	}
	if !strings.Contains(string(out), "[REDACTED]") {
		t.Fatalf("output not redacted: %q", out)
	}
	for _, secret := range []string{botToken, orKey, hook} {
		if !slices.Contains(fake.last.EnvSpec.Mask, secret) {
			t.Errorf("EnvSpec.Mask lacks %q: %v", secret, fake.last.EnvSpec.Mask)
		}
	}
	// Mask only redacts: the values never reach the child's environment.
	env := strings.Join(omp.BuildEnv(os.Environ(), fake.last.EnvSpec), "\n")
	for _, secret := range []string{botToken, orKey, hook} {
		if strings.Contains(env, secret) {
			t.Fatalf("daemon.env value %q injected into the omp env", secret)
		}
	}
}

// The macOS profile denies every daemon.env location: the per-user config dir
// that holds each workspace's file and the legacy in-workspace path, also when
// the run is in the daemon's checkout.
func TestSandboxOptionsDenyDaemonEnv(t *testing.T) {
	isolateDaemonEnv(t)
	ws := t.TempDir()
	root, err := daemon.EnvRoot()
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{ws, daemon.CheckoutDir(ws)} {
		o := sandboxOptions(t.TempDir(), dir, []string{"PATH=/usr/bin"})
		for _, want := range []string{root, filepath.Join(ws, ".aeon", "daemon.env")} {
			if !slices.Contains(o.ReadDeny, want) {
				t.Errorf("run in %s: ReadDeny lacks %s: %v", dir, want, o.ReadDeny)
			}
		}
		p := sandbox.MacOSProfile(o)
		if !strings.Contains(p, `(subpath "`+root+`")`) {
			t.Errorf("profile does not deny %s:\n%s", root, p)
		}
		if !strings.Contains(p, filepath.Join(".ssh")) {
			t.Errorf("the credential-store denies must stay:\n%s", p)
		}
	}
}

// A `aeon delegate` child runs with omp's isolated $HOME (under the temp
// dir) as its home, so its own profile must not deny that home's top-level
// dotfiles: the tools it runs keep their state there. The parent's profile
// still covers the operator's real home.
func TestSandboxOptionsDelegateChildHome(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	iso := filepath.Join(os.TempDir(), "aeon-omp-501", "0123abcd")
	if o := sandboxOptions(iso, ws, []string{"PATH=/usr/bin"}); len(o.WriteDenyRegex) != 0 {
		t.Fatalf("an isolated home keeps its dotfiles writable: %v", o.WriteDenyRegex)
	}
	if o := sandboxOptions("/Users/op-fake", ws, []string{"PATH=/usr/bin"}); len(o.WriteDenyRegex) == 0 {
		t.Fatal("the operator's real home keeps its dotfile write denies")
	}
}
