package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// runSeeingOverlay runs heartbeat with servers mounted and returns the overlay
// and request omp was handed.
func runSeeingOverlay(t *testing.T, toml string, servers []config.ToolServer) (string, omp.Request) {
	t.Helper()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "heartbeat", "skill.toml"), toml)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Tools.Servers = servers
	var overlay string
	fake := &fakeOMP{text: "HEARTBEAT_OK", inspect: func(req omp.Request) error {
		b, err := os.ReadFile(req.ConfigPath)
		overlay = string(b)
		return err
	}}
	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: fake, Git: noopGit{}, Notify: skipNotify{},
		Now: func() time.Time { return time.Date(2026, 10, 7, 8, 0, 0, 0, time.UTC) },
	}); err != nil {
		t.Fatal(err)
	}
	return overlay, fake.last
}

// omp's 250ms MCP startup window is widened (never to 0, which is unbounded)
// only when the run mounts a server, and secret masking is on for every run.
func TestRunOverlayMCPStartupAndSecrets(t *testing.T) {
	t.Parallel()
	const window = "mcp:\n  enableProjectConfig: true\n  startupTimeoutMs: 10000\n"
	withMCP, _ := runSeeingOverlay(t, "name = \"heartbeat\"\nwrite_scope = \"own-memory\"\ntools = [\"github.diff\"]\n",
		[]config.ToolServer{{Name: "github", Command: "github-mcp", Scope: "any"}})
	if !strings.Contains(withMCP, window) {
		t.Fatalf("overlay of a run with an MCP server lacks the startup window:\n%s", withMCP)
	}
	plain, _ := runSeeingOverlay(t, "name = \"heartbeat\"\nwrite_scope = \"own-memory\"\ntools = [\"read\", \"write\"]\n", nil)
	if strings.Contains(plain, "startupTimeoutMs") {
		t.Fatalf("overlay of a run without MCP servers sets a startup window:\n%s", plain)
	}
	for _, y := range []string{withMCP, plain} {
		if !strings.Contains(y, "secrets:\n  enabled: true\n") {
			t.Fatalf("overlay does not enable secret masking:\n%s", y)
		}
	}
}

// A skill run carries the thinking level its tier or [skills.x] sets.
func TestRunPassesThinking(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	aeon := filepath.Join(root, "aeon.toml")
	b, err := os.ReadFile(aeon)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ extra, want string }{
		{"", ""},
		{"[models.thinking]\nsmall = \"low\"\n", "low"},
	} {
		mustWrite(t, aeon, string(b)+c.extra)
		cfg, err := config.Load(aeon)
		if err != nil {
			t.Fatal(err)
		}
		fake := &fakeOMP{text: "HEARTBEAT_OK"}
		if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
			OMP: fake, Git: noopGit{}, Notify: skipNotify{},
			Now: func() time.Time { return time.Date(2026, 10, 7, 8, 0, 0, 0, time.UTC) },
		}); err != nil {
			t.Fatal(err)
		}
		if fake.last.Thinking != c.want {
			t.Fatalf("with %q: thinking = %q, want %q", c.extra, fake.last.Thinking, c.want)
		}
	}
	cfg, err := config.Load(aeon)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["heartbeat"] = func() config.SkillConfig { sc := cfg.Skills["heartbeat"]; sc.Thinking = "max"; return sc }()
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: fake, Git: noopGit{}, Notify: skipNotify{},
		Now: func() time.Time { return time.Date(2026, 10, 7, 9, 0, 0, 0, time.UTC) },
	}); err != nil {
		t.Fatal(err)
	}
	if fake.last.Thinking != "max" {
		t.Fatalf("skill thinking = %q, want it to win over the tier (max)", fake.last.Thinking)
	}
}
