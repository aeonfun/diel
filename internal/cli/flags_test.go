package cli

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/runner"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// Bad flags fail with usage (exit 2) before any work, instead of being
// silently ignored.
func TestCommandsRejectBadFlags(t *testing.T) {
	// No workspace here: a flag that slipped through fails on config (exit 1)
	// rather than touching a real workspace.
	t.Chdir(t.TempDir())
	cases := []struct {
		name string
		run  func() int
	}{
		{"choose unknown flag", func() int { return cmdChoose([]string{"run_x", "a", "--nogit"}) }},
		{"reconcile unknown flag", func() int { return cmdReconcile([]string{"--dry-run"}) }},
		{"approve no-op --approve", func() int { return cmdApprove([]string{"run_x", "--approve"}) }},
		{"approve --by without value", func() int { return cmdApprove([]string{"run_x", "--by"}) }},
		{"proxy --workspace without value", func() int {
			return cmdComputerUseProxy([]string{"--workspace", "--", "browser-mcp"})
		}},
		{"proxy --run at the end", func() int { return cmdComputerUseProxy([]string{"--run"}) }},
		{"proxy --allow-tool without value", func() int {
			return cmdComputerUseProxy([]string{"--workspace", "ws", "--allow-tool", "--", "browser-mcp"})
		}},
		{"proxy unknown flag", func() int {
			return cmdComputerUseProxy([]string{"--workspace", "ws", "--bogus", "x", "--", "browser-mcp"})
		}},
	}
	for _, c := range cases {
		if got := c.run(); got != 2 {
			t.Errorf("%s: exit %d, want 2", c.name, got)
		}
	}
}

// source set refuses a --ref with no value or a stray flag, and still sets a
// source with a real ref.
func TestSourceSetRefNeedsAValue(t *testing.T) {
	ws := t.TempDir()
	if err := scaffold.MustInit(ws, false); err != nil {
		t.Fatal(err)
	}
	t.Chdir(ws)
	for _, args := range [][]string{
		{"set", "o/aeon", "--ref"},
		{"set", "o/aeon", "--ref", "--no-git"},
		{"set", "o/aeon", "--branch", "main"},
	} {
		if got := cmdSource(args); got != 2 {
			t.Errorf("source %v: exit %d, want 2", args, got)
		}
	}
	raw, err := os.ReadFile(filepath.Join(ws, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "o/aeon") {
		t.Fatal("a rejected source set must not touch aeon.toml")
	}
	if got := cmdSource([]string{"set", "o/aeon", "--ref", "v0.1.0"}); got != 0 {
		t.Fatalf("source set with a ref: exit %d, want 0", got)
	}
	raw, _ = os.ReadFile(filepath.Join(ws, "aeon.toml"))
	if !strings.Contains(string(raw), "o/aeon") || !strings.Contains(string(raw), "v0.1.0") {
		t.Fatalf("source set did not write the repo and ref:\n%s", raw)
	}
}

// A flag before the provider or skill is still a flag, and a stray flag or
// extra word is a usage error.
func TestProviderCircuitFlagsAnywhere(t *testing.T) {
	ws := t.TempDir()
	if err := scaffold.MustInit(ws, false); err != nil {
		t.Fatal(err)
	}
	t.Chdir(ws)
	code, out := captureStdout(t, func() int { return cmdProvider([]string{"unpause", "--no-git", "anthropic"}) })
	if code != 0 || !strings.Contains(out, "anthropic was not paused") {
		t.Fatalf("provider unpause --no-git anthropic: exit %d, %q", code, out)
	}
	code, out = captureStdout(t, func() int { return cmdCircuit([]string{"reset", "--no-git", "heartbeat"}) })
	if code != 0 || strings.Contains(out, "--no-git") {
		t.Fatalf("circuit reset --no-git heartbeat: exit %d, %q", code, out)
	}
	for _, args := range [][]string{
		{"unpause"}, {"unpause", "anthropic", "--bogus"}, {"unpause", "anthropic", "openai"}, {"status", "x"}, {"bogus"},
	} {
		if got := cmdProvider(args); got != 2 {
			t.Errorf("provider %v: exit %d, want 2", args, got)
		}
		if args[0] == "unpause" {
			args[0] = "reset"
		}
		if got := cmdCircuit(args); got != 2 {
			t.Errorf("circuit %v: exit %d, want 2", args, got)
		}
	}
}

// Unknown flags, bad flag values and stray words are usage errors (exit 2)
// across commands that used to ignore them.
func TestStrayArgsRejected(t *testing.T) {
	t.Chdir(t.TempDir())
	// Main reads a gh token into the environment when none is set.
	t.Setenv("GH_TOKEN", "x")
	t.Setenv("GH_GLOBAL", "x")
	cases := []struct {
		name string
		run  func() int
	}{
		{"daemon install typo", func() int { return cmdDaemon([]string{"install", "--noload"}) }},
		{"daemon status extra", func() int { return cmdDaemon([]string{"status", "x"}) }},
		{"daemon uninstall flag", func() int { return cmdDaemon([]string{"uninstall", "--force"}) }},
		{"mcp proxy flag before --", func() int { return cmdMCP([]string{"proxy", "--bogus", "--", "cat"}) }},
		{"react unknown flag", func() int { return cmdReact([]string{"run_x", "up", "--bogus"}) }},
		{"react --pick without value", func() int { return cmdReact([]string{"run_x", "up", "--pick"}) }},
		{"selfcheck unknown flag", func() int { return cmdSelfcheck([]string{"--bogus"}) }},
		{"selfcheck extra", func() int { return cmdSelfcheck([]string{"x"}) }},
		{"approvals unknown", func() int { return cmdApprovals([]string{"bogus"}) }},
		{"approvals poll extra", func() int { return cmdApprovals([]string{"poll", "x"}) }},
		{"format bad severity", func() int {
			return runFormat([]string{"--channel", "slack", "--severity", "bogus", "-"}, strings.NewReader("x"), io.Discard)
		}},
		{"profile --limit x", func() int { return cmdProfile([]string{"--limit", "x"}) }},
		{"profile --limit at the end", func() int { return cmdProfile([]string{"--limit"}) }},
		{"langfuse unknown", func() int { return cmdLangfuse([]string{"bogus"}) }},
		{"langfuse send extra", func() int { return cmdLangfuse([]string{"send", "run_x", "--bogus"}) }},
		{"langfuse status extra", func() int { return cmdLangfuse([]string{"status", "x"}) }},
		{"init two dirs", func() int { return cmdInit([]string{"a", "b", "--no-interactive"}) }},
		{"fetch two ids", func() int { return cmdFetch([]string{"a", "b"}) }},
		{"status two ids", func() int { return Main([]string{"status", "a", "b"}) }},
		{"status flag", func() int { return Main([]string{"status", "--json"}) }},
	}
	for _, cmd := range []string{"skills", "watchdog", "sync", "pull", "grants", "doctor", "resources", "health", "tui", "version"} {
		cases = append(cases, struct {
			name string
			run  func() int
		}{cmd + " extra", func() int { return Main([]string{cmd, "extra"}) }})
	}
	for _, c := range cases {
		if got := c.run(); got != 2 {
			t.Errorf("%s: exit %d, want 2", c.name, got)
		}
	}
	if _, err := os.Stat("a"); err == nil {
		t.Error("a rejected init must not scaffold")
	}
}

// pack subcommands refuse extra words and unknown install flags instead of
// acting on the first word.
func TestPackStrayArgsRejected(t *testing.T) {
	ws := t.TempDir()
	if err := scaffold.MustInit(ws, false); err != nil {
		t.Fatal(err)
	}
	t.Chdir(ws)
	for _, args := range [][]string{
		{"install", "research", "--bogus"},
		{"enable", "a", "b"},
		{"list", "x"},
		{"remove", "a", "b"},
	} {
		if got := cmdPack(args); got != 2 {
			t.Errorf("pack %v: exit %d, want 2", args, got)
		}
	}
}

// A name that matches nothing says so in words, not as a raw file path.
func TestNotFoundSaysWhatIsMissing(t *testing.T) {
	ws := t.TempDir()
	if err := scaffold.MustInit(ws, false); err != nil {
		t.Fatal(err)
	}
	t.Chdir(ws)
	t.Setenv(runner.RunIDEnv, "")
	for _, c := range []struct {
		run  func() int
		want string
	}{
		{func() int { return cmdOutbox([]string{"retry", "run_nope"}) }, "no dead-lettered item for run run_nope"},
		{func() int { return cmdIntentions([]string{"done", "nope"}) }, `no intention "nope"`},
		{func() int { return cmdDelegate([]string{"digest", "--parent", "bogus"}) }, "parent run bogus: no such run"},
		{func() int { return cmdRun([]string{"nope", "--no-git"}) }, "no skill nope"},
	} {
		code, stderr := captureStderr(t, c.run)
		if code != 1 || !strings.Contains(stderr, c.want) || strings.Contains(stderr, ws) {
			t.Errorf("exit %d, stderr %q, want %q and no path", code, stderr, c.want)
		}
	}
}
