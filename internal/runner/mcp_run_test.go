package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/mcpproxy"
	"github.com/aeonfun/aeon-next/internal/mcptest"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// TestHelperMCPServer is not a real test: it is the fake MCP backend the run
// below probes as a subprocess (see internal/mcptest).
func TestHelperMCPServer(t *testing.T) { mcptest.Serve() }

// probingOMP stands in for omp WITHOUT the fake marker, so the runner takes its
// real pre-run path and probes the declared servers. It records what omp would
// have been handed: the workspace MCP config and the --tools allowlist.
type probingOMP struct {
	writeOK  string
	calls    int
	mcp      string
	tools    []string
	catalogs map[string]*mcpproxy.Catalog // read while the run still holds them
}

func (p *probingOMP) Run(ctx context.Context, req omp.Request) (omp.Result, error) {
	p.calls++
	p.tools = req.Tools
	b, _ := os.ReadFile(filepath.Join(req.Workspace, ".omp", "mcp.json"))
	p.mcp = string(b)
	p.catalogs = map[string]*mcpproxy.Catalog{}
	for name, srv := range parseMCPConfig(p.mcp) {
		if i := indexOfArg(srv.Args, "--catalog"); i >= 0 {
			if c, err := mcpproxy.ReadCatalog(srv.Args[i+1]); err == nil {
				p.catalogs[name] = c
			}
		}
	}
	if p.writeOK != "" {
		if err := os.MkdirAll(filepath.Dir(p.writeOK), 0o755); err != nil {
			return omp.Result{}, err
		}
		if err := os.WriteFile(p.writeOK, []byte("DONE\n"), 0o644); err != nil {
			return omp.Result{}, err
		}
	}
	return omp.Result{Text: "DONE", Usage: omp.Usage{InputTokens: 1, OutputTokens: 1}}, nil
}

// TestPlainMCPServerIsProbedAndWrapped: a tool server with no capability to gate
// is probed before omp like a browser one, and runs behind the plain proxy
// carrying that catalog. Without this, a server slower than omp's ~250ms
// discovery window is missing from the model's only prompt, and omp rejects the
// --tools list naming its tools before the run starts.
func TestPlainMCPServerIsProbedAndWrapped(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	// This invoker is deliberately not marked fake, so the run takes the real
	// pre-run path and probes the declared server. That path also requires a
	// provider credential; the stub below never contacts one.
	t.Setenv("ANTHROPIC_API_KEY", "test-only-not-a-real-key")
	root := t.TempDir()
	writeInstance(t, root)
	f, err := os.OpenFile(filepath.Join(root, "aeon.toml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	// The probe starts the server with the env omp hands its MCP servers, which
	// this test does not control, so the fake backend is configured by argument.
	args := mcptest.ArgsFor("ok", "")
	fmt.Fprintf(f, "\n[[tools.servers]]\nname = \"pages\"\ncommand = %q\nargs = [%q, %q]\n",
		os.Args[0], args[0], args[1])
	f.Close()
	mustWrite(t, filepath.Join(root, "skills", "research", "skill.toml"),
		"name = \"research\"\nruntime = \"local\"\nwrite_scope = \"own-memory\"\ntools = [\"pages.browser_navigate\"]\n")
	mustWrite(t, filepath.Join(root, "skills", "research", "SKILL.md"), "# research\nLook something up.\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["research"] = config.SkillConfig{Enabled: true, Runtime: "local", WriteScope: "own-memory"}

	fake := &probingOMP{writeOK: filepath.Join(root, "output", "research", "out.md")}
	rec, err := Run(context.Background(), cfg, Options{Skill: "research", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 9, 23, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if fake.calls == 0 {
		t.Fatalf("the run should reach omp; status %q error %q", rec.Status, rec.Error)
	}

	srv, ok := parseMCPConfig(fake.mcp)["pages"]
	if !ok {
		t.Fatalf("no pages server in the MCP config:\n%s", fake.mcp)
	}
	self, _ := os.Executable()
	if srv.Command != self {
		t.Fatalf("a plain server should run behind the proxy (%s), got %s", self, srv.Command)
	}
	if strings.Join(srv.Args[:2], " ") != "mcp proxy" {
		t.Fatalf("a plain server should get the plain proxy, not the interceptor: %v", srv.Args)
	}
	if containsArg(srv.Args, "--workspace") {
		t.Fatalf("the plain proxy takes no computer-use policy flags: %v", srv.Args)
	}
	// CU-5: omp's --tools does not bound MCP tools, so the plain proxy carries
	// the skill's declared tools as its per-tool allowlist.
	if !slices.Contains(srv.Args, "--allow-tool") || !slices.Contains(srv.Args, "mcp__pages_browser_navigate") || !slices.Contains(srv.Args, "--server") {
		t.Fatalf("the plain proxy must get the declared tools as its allowlist: %v", srv.Args)
	}

	// The catalog it was handed is the probed backend's real tool list, which is
	// what omp's discovery is answered from.
	c := fake.catalogs["pages"]
	if c == nil {
		t.Fatalf("no catalog handed to the proxy: %v", srv.Args)
	}
	if names := c.ToolNames(); len(names) == 0 || names[0] != "browser_navigate" {
		t.Fatalf("catalog does not carry the backend's tools: %v", names)
	}
	if want := "mcp__pages_browser_navigate"; !containsArg(fake.tools, want) {
		t.Fatalf("omp should still get the strict --tools list naming %s, got %v", want, fake.tools)
	}
}

// TestMCPProbeSeesTheLiveEmptyConfigHome: on a local run with outbound off the
// probe hands a server the same empty gh config home omp's servers get, and that
// dir still exists while the server starts, instead of a path already removed.
func TestMCPProbeSeesTheLiveEmptyConfigHome(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	// Not marked fake, so the run probes the declared server; the provider
	// credential that path requires is never contacted.
	t.Setenv("ANTHROPIC_API_KEY", "test-only-not-a-real-key")
	root := t.TempDir()
	writeInstance(t, root)
	seen := filepath.Join(t.TempDir(), "cfg-seen")
	f, err := os.OpenFile(filepath.Join(root, "aeon.toml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	args := append(mcptest.ArgsFor("ok", ""), "mcp-cfg-seen="+seen)
	fmt.Fprintf(f, "\n[[tools.servers]]\nname = \"pages\"\ncommand = %q\nargs = [%q, %q, %q]\n",
		os.Args[0], args[0], args[1], args[2])
	f.Close()
	mustWrite(t, filepath.Join(root, "skills", "research", "skill.toml"),
		"name = \"research\"\nruntime = \"local\"\nwrite_scope = \"own-memory\"\ntools = [\"pages.browser_navigate\"]\n")
	mustWrite(t, filepath.Join(root, "skills", "research", "SKILL.md"), "# research\nLook something up.\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["research"] = config.SkillConfig{Enabled: true, Runtime: "local", WriteScope: "own-memory"}

	fake := &probingOMP{writeOK: filepath.Join(root, "output", "research", "out.md")}
	rec, err := Run(context.Background(), cfg, Options{Skill: "research", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 9, 23, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if fake.calls == 0 {
		t.Fatalf("the run should reach omp; status %q error %q", rec.Status, rec.Error)
	}
	raw, err := os.ReadFile(seen)
	if err != nil {
		t.Fatalf("the probed server did not record its config home: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 || lines[0] == "" || lines[1] != "exists" {
		t.Fatalf("the probe should start the server with a live empty GH_CONFIG_DIR, got %q", raw)
	}
	if _, err := os.Stat(lines[0]); !os.IsNotExist(err) {
		t.Errorf("the probe's config home %q outlived the run (stat err %v)", lines[0], err)
	}
}

// TestPlainMCPServerThatWillNotStartSkipsTheRun: a declared server that never
// answers is reported by name instead of failing later inside omp with its
// "Unknown tool in --tools" usage error.
func TestPlainMCPServerThatWillNotStartSkipsTheRun(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	// This invoker is deliberately not marked fake, so the run takes the real
	// pre-run path and probes the declared server. That path also requires a
	// provider credential; the stub below never contacts one.
	t.Setenv("ANTHROPIC_API_KEY", "test-only-not-a-real-key")
	root := t.TempDir()
	writeInstance(t, root)
	f, err := os.OpenFile(filepath.Join(root, "aeon.toml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	// A command that exits without serving MCP, the shape of a server that is not
	// installed or dies on startup.
	fmt.Fprintf(f, "\n[[tools.servers]]\nname = \"pages\"\ncommand = %q\nargs = [\"-test.run=^TestNoSuchHelper$\"]\n", os.Args[0])
	f.Close()
	mustWrite(t, filepath.Join(root, "skills", "research", "skill.toml"),
		"name = \"research\"\nruntime = \"local\"\nwrite_scope = \"own-memory\"\ntools = [\"pages.browser_navigate\"]\n")
	mustWrite(t, filepath.Join(root, "skills", "research", "SKILL.md"), "# research\nLook something up.\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["research"] = config.SkillConfig{Enabled: true, Runtime: "local", WriteScope: "own-memory"}

	fake := &probingOMP{}
	rec, err := Run(context.Background(), cfg, Options{Skill: "research", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 9, 23, 8, 0, 0, 0, time.UTC) },
	})
	// A config-shaped skip surfaces its reason as the returned error too; the
	// record carries it either way.
	if err != nil && !strings.Contains(err.Error(), "did not start") {
		t.Fatal(err)
	}
	if fake.calls != 0 {
		t.Fatal("the model must not run when a declared server did not start")
	}
	if !strings.Contains(rec.Error, "tool server pages did not start") {
		t.Fatalf("the skip should name the server, got %q", rec.Error)
	}
}

// mcpServer is one entry of the workspace .omp/mcp.json the runner writes.
type mcpServer struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

func parseMCPConfig(s string) map[string]mcpServer {
	var conf struct {
		MCPServers map[string]mcpServer `json:"mcpServers"`
	}
	_ = json.Unmarshal([]byte(s), &conf)
	return conf.MCPServers
}

func indexOfArg(args []string, want string) int {
	for i, a := range args {
		if a == want && i+1 < len(args) {
			return i
		}
	}
	return -1
}

// TestSlowServerGetsItsStartupBackAsRequestTimeout: the proxy answers discovery
// at once, but the model's first call still waits for the backend behind it. omp
// bounds a request at 30s, so a server that took a while to start is given that
// wait back on top of the bound; a server that started at once is left on omp's
// default.
func TestSlowServerGetsItsStartupBackAsRequestTimeout(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		startup time.Duration
		want    int
	}{
		{"instant", 40 * time.Millisecond, 0},
		{"quick", slowStart, 0},
		{"slow browser start", 26 * time.Second, int((26*time.Second + ompRequestTimeout) / time.Millisecond)},
		{"cold npx install", 80 * time.Second, int((80*time.Second + ompRequestTimeout) / time.Millisecond)},
	}
	for _, tc := range cases {
		if got := mcpRequestTimeout(tc.startup); got != tc.want {
			t.Errorf("%s: startup %s -> %dms, want %dms", tc.name, tc.startup, got, tc.want)
		}
	}
}

// TestSlowServerTimeoutReachesTheMCPConfig: that timeout is what omp actually
// reads, so it has to land in the workspace MCP config for the right server.
func TestSlowServerTimeoutReachesTheMCPConfig(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	// This invoker is deliberately not marked fake, so the run takes the real
	// pre-run path and probes the declared server. That path also requires a
	// provider credential; the stub below never contacts one.
	t.Setenv("ANTHROPIC_API_KEY", "test-only-not-a-real-key")
	root := t.TempDir()
	writeInstance(t, root)
	f, err := os.OpenFile(filepath.Join(root, "aeon.toml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	args := mcptest.ArgsFor("ok", (slowStart + time.Second).String())
	fmt.Fprintf(f, "\n[[tools.servers]]\nname = \"pages\"\ncommand = %q\nargs = [%q, %q, %q]\n",
		os.Args[0], args[0], args[1], args[2])
	f.Close()
	mustWrite(t, filepath.Join(root, "skills", "research", "skill.toml"),
		"name = \"research\"\nruntime = \"local\"\nwrite_scope = \"own-memory\"\ntools = [\"pages.browser_navigate\"]\n")
	mustWrite(t, filepath.Join(root, "skills", "research", "SKILL.md"), "# research\nLook something up.\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["research"] = config.SkillConfig{Enabled: true, Runtime: "local", WriteScope: "own-memory"}

	fake := &probingOMP{writeOK: filepath.Join(root, "output", "research", "out.md")}
	if _, err := Run(context.Background(), cfg, Options{Skill: "research", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 9, 23, 8, 0, 0, 0, time.UTC) },
	}); err != nil {
		t.Fatal(err)
	}
	var conf struct {
		Servers map[string]struct {
			Timeout int `json:"timeout"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(fake.mcp), &conf); err != nil {
		t.Fatalf("parse %q: %v", fake.mcp, err)
	}
	if got := conf.Servers["pages"].Timeout; got < int(ompRequestTimeout/time.Millisecond) {
		t.Fatalf("a server that took %s to start should carry more than omp's %s bound, got %dms",
			slowStart+time.Second, ompRequestTimeout, got)
	}
}
