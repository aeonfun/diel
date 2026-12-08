package runner

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/sandbox"
)

// TestNestedSandboxRunProceedsUnsandboxed: a top-level local run started inside
// another sandbox-exec profile runs without its own sandbox and its record says
// why; a required sandbox refuses the run instead.
func TestNestedSandboxRunProceedsUnsandboxed(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("sandbox-exec is macOS only")
	}
	realSandboxExec(t)
	pinned := sandbox.Nested
	t.Cleanup(func() { sandbox.Nested = pinned })
	sandbox.Nested = func() bool { return true }

	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENROUTER_API_KEY", "or-key")
	t.Setenv("GITHUB_ACTIONS", "")
	cfg.Sandbox.Mode = sandbox.ModeMacOS
	run := func() (*ledger.Record, *fakeOMP, error) {
		fake := &fakeOMP{text: "HEARTBEAT_OK"}
		rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
			OMP: fake, Git: noopGit{}, Notify: skipNotify{},
			Now: func() time.Time { return time.Date(2026, 9, 1, 6, 0, 0, 0, time.UTC) },
		})
		return rec, fake, err
	}

	rec, fake, err := run()
	if err != nil || fake.calls == 0 || fake.last.SandboxProfile != "" {
		t.Fatalf("a nested run goes on without a sandbox profile: err=%v calls=%d profile=%q", err, fake.calls, fake.last.SandboxProfile)
	}
	if want := "unsupported: " + sandbox.NestedConflict; rec.Sandbox != want {
		t.Fatalf("record sandbox = %q, want %q", rec.Sandbox, want)
	}
	if !slices.ContainsFunc(fake.last.ExtraEnv, func(kv string) bool { return strings.HasPrefix(kv, "GH_CONFIG_DIR=") }) {
		t.Fatalf("a nested run gets an empty gh config dir: env %v", fake.last.ExtraEnv)
	}
	for _, kv := range sandbox.CertEnv(os.Environ()) {
		if !slices.Contains(fake.last.ExtraEnv, kv) {
			t.Fatalf("a nested run gets the cert env %q: env %v", kv, fake.last.ExtraEnv)
		}
	}

	cfg.Sandbox.Required = true
	if rec, fake, err = run(); err == nil || fake.calls != 0 || !strings.Contains(rec.Error, "sandbox is required") {
		t.Fatalf("a required sandbox refuses a nested run: err=%v calls=%d error=%q", err, fake.calls, rec.Error)
	}
}
