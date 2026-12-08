package runner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// mcpCaptureOMP is the fake omp with one addition: it keeps the workspace
// .omp/mcp.json the run handed it, so a test can read the interceptor flags.
type mcpCaptureOMP struct {
	*fakeOMP
	mcp string
}

func (c *mcpCaptureOMP) Run(ctx context.Context, req omp.Request) (omp.Result, error) {
	if b, err := os.ReadFile(filepath.Join(req.Workspace, ".omp", "mcp.json")); err == nil {
		c.mcp = string(b)
	}
	return c.fakeOMP.Run(ctx, req)
}

// TestTTYConfirms pins the Options rule behind the computer-use interceptor's
// --interactive flag: only a confirmed run whose caller does not own the
// terminal answers confirms on /dev/tty. The CLI never sets NoTTYPrompt, so its
// behavior is exactly opts.Confirm.
func TestTTYConfirms(t *testing.T) {
	t.Parallel()
	cases := []struct {
		opts Options
		want bool
	}{
		{Options{}, false},
		{Options{Confirm: true}, true},
		{Options{Confirm: true, NoTTYPrompt: true}, false},
		{Options{NoTTYPrompt: true}, false},
	}
	for _, c := range cases {
		if got := c.opts.ttyConfirms(); got != c.want {
			t.Fatalf("%+v: ttyConfirms = %v, want %v", c.opts, got, c.want)
		}
	}
}

// TestNoTTYPromptDropsInteractiveProxy runs a confirmed computer-use skill end to
// end: without NoTTYPrompt (the CLI's --confirm) the interceptor proxy gets
// --interactive; with it (the TUI, which owns the terminal) the same confirmed
// run launches the proxy non-interactive, so it never prompts on /dev/tty.
func TestNoTTYPromptDropsInteractiveProxy(t *testing.T) {
	for _, tc := range []struct {
		noTTY bool
		want  bool
	}{{false, true}, {true, false}} {
		root, cfg := setupBrowseSkill(t)
		cfg.ComputerUse = config.ComputerUse{
			Enabled:      true,
			ProfileDir:   filepath.Join(root, ".profile"),
			AllowDomains: []string{"example.com"},
		}
		fake := &mcpCaptureOMP{fakeOMP: &fakeOMP{writeOK: filepath.Join(root, "output", "browse", "out.md"), text: "DONE"}}
		rec, err := Run(context.Background(), cfg, Options{
			Skill: "browse", NoGit: true, NoScore: true, NoNotify: true,
			Confirm: true, NoTTYPrompt: tc.noTTY,
		}, Deps{
			OMP:    fake,
			Git:    noopGit{},
			Notify: skipNotify{},
			Now:    func() time.Time { return time.Date(2026, 9, 23, 8, 0, 0, 0, time.UTC) },
		})
		if err != nil {
			t.Fatal(err)
		}
		srv, ok := parseMCPConfig(fake.mcp)["browser"]
		if !ok {
			t.Fatalf("no browser server in the MCP config (status %q error %q):\n%s", rec.Status, rec.Error, fake.mcp)
		}
		if got := containsArg(srv.Args, "--interactive"); got != tc.want {
			t.Fatalf("NoTTYPrompt=%v: --interactive present=%v, want %v: %v", tc.noTTY, got, tc.want, srv.Args)
		}
	}
}
