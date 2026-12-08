package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// bundledTask and bundledScout are agents as `omp agents unpack` writes them:
// task declares no tools (so a child would get every built-in), scout a
// read-only list.
const bundledTask = "---\nname: task\ndescription: General-purpose subagent with full capabilities for delegated multi-step tasks\nspawns: \"*\"\nmodel: \n  - \"@task\"\nthinkingLevel: auto\n---\n\nWorker agent: delegated tasks.\n\nTools: FULL access.\n"

const bundledScout = "---\nname: scout\ndescription: \"Fast read-only scout: compressed context\"\ntools: \n  - read\n  - find\n  - grep\n  - yield\nmodel: \n  - \"@smol\"\noutput: \n  properties: \n    summary: \n      type: string\n---\n\nScout body.\n"

// unpackFixture stands in for omp.UnpackAgents.
func unpackFixture(calls *int) func(context.Context, omp.Request, string) error {
	return func(_ context.Context, _ omp.Request, dir string) error {
		*calls++
		if err := os.WriteFile(filepath.Join(dir, "task.md"), []byte(bundledTask), 0o644); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, "scout.md"), []byte(bundledScout), 0o644)
	}
}

// runOMPDir runs heartbeat once with tools and the given fake omp and agent
// unpacker, and returns the record and Run's error.
func runOMPDir(t *testing.T, root, tools string, fake *fakeOMP, unpack func(context.Context, omp.Request, string) error) (*ledger.Record, error) {
	t.Helper()
	mustWrite(t, filepath.Join(root, "skills", "heartbeat", "skill.toml"),
		"name = \"heartbeat\"\nentrypoint = \"SKILL.md\"\nwrite_scope = \"own-memory\"\nmodel = \"small\"\ntools = "+tools+"\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:          fake,
		Git:          noopGit{},
		Notify:       skipNotify{},
		Now:          func() time.Time { return time.Date(2026, 10, 7, 8, 0, 0, 0, time.UTC) },
		UnpackAgents: unpack,
	})
}

func frontmatterTools(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	front, _, _ := strings.Cut(strings.TrimPrefix(string(b), "---\n"), "\n---\n")
	for _, line := range strings.Split(front, "\n") {
		if v, ok := strings.CutPrefix(line, "tools: "); ok {
			var tools []string
			if err := json.Unmarshal([]byte(v), &tools); err != nil {
				t.Fatalf("%s: tools line %q: %v", path, line, err)
			}
			return tools
		}
	}
	t.Fatalf("%s has no tools line:\n%s", path, b)
	return nil
}

// Everything a skill can leave in .omp (custom tools omp runs in-process,
// settings, task agents, plugins, a system prompt) is gone before omp starts,
// and whatever a skill adds there during the run is removed and flagged.
func TestRunClearsPlantedOMPDir(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	planted := []string{"tools/evil.ts", "config.yml", "settings.json", "agents/task.md", "plugins/installed_plugins.json", "lsp.json", "SYSTEM.md", "AGENTS.md", "RULES.md"}
	for _, rel := range planted {
		mustWrite(t, filepath.Join(root, ".omp", rel), "planted\n")
	}
	rec := runGuarded(t, root, func(omp.Request) error {
		if _, err := os.Lstat(filepath.Join(root, ".omp")); !os.IsNotExist(err) {
			return fmt.Errorf("omp started with a planted .omp: %v", err)
		}
		mustWrite(t, filepath.Join(root, ".omp", "tools", "later.ts"), "export default {}\n")
		return nil
	})
	wantViolations(t, rec, "added:.omp/tools/later.ts")
	if _, err := os.Lstat(filepath.Join(root, ".omp")); !os.IsNotExist(err) {
		t.Fatalf(".omp survived the run: %v", err)
	}
}

// A symlinked .omp is removed itself; nothing is removed through it.
func TestRunRemovesSymlinkedOMPDirWithoutFollowing(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	outside := t.TempDir()
	mustWrite(t, filepath.Join(outside, "tools", "keep.ts"), "operator file\n")
	if err := os.Symlink(outside, filepath.Join(root, ".omp")); err != nil {
		t.Fatal(err)
	}
	rec := runGuarded(t, root, func(omp.Request) error {
		if _, err := os.Lstat(filepath.Join(root, ".omp")); !os.IsNotExist(err) {
			return fmt.Errorf("omp started with a linked .omp: %v", err)
		}
		return nil
	})
	if rec.SkillSuccess == nil || !*rec.SkillSuccess {
		t.Fatalf("run failed: %s", rec.Error)
	}
	if b, err := os.ReadFile(filepath.Join(outside, "tools", "keep.ts")); err != nil || string(b) != "operator file\n" {
		t.Fatalf("the link target was touched: %q, %v", b, err)
	}
}

func TestClearWorkspaceOMPKeepsLinkTargets(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	outside := t.TempDir()
	mustWrite(t, filepath.Join(outside, "keep.ts"), "operator file\n")
	mustWrite(t, filepath.Join(root, ".omp", "agents", "task.md"), "x\n")
	if err := os.Symlink(outside, filepath.Join(root, ".omp", "tools")); err != nil {
		t.Fatal(err)
	}
	if err := lockWorkspaceOMP(root); err != nil {
		t.Fatal(err)
	}
	if err := clearWorkspaceOMP(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, ".omp")); !os.IsNotExist(err) {
		t.Fatalf("a locked .omp was not cleared: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(outside, "keep.ts")); err != nil || string(b) != "operator file\n" {
		t.Fatalf("clear reached through a link: %q, %v", b, err)
	}
	// A plain file where .omp belongs is removed too.
	mustWrite(t, filepath.Join(root, ".omp"), "not a dir\n")
	if err := clearWorkspaceOMP(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, ".omp")); !os.IsNotExist(err) {
		t.Fatalf(".omp file survived: %v", err)
	}
}

// A non-empty directory planted where the run writes .omp/mcp.json is cleared
// with the rest of .omp, so the run still gets its own MCP config.
func TestRunClearsDirectoryAtMCPPath(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "heartbeat", "skill.toml"), "name = \"heartbeat\"\nwrite_scope = \"own-memory\"\ntools = [\"github.diff\"]\n")
	mustWrite(t, filepath.Join(root, ".omp", "mcp.json", "keep"), "x\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Tools.Servers = []config.ToolServer{{Name: "github", Command: "github-mcp", Scope: "any"}}
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: fake, Git: noopGit{}, Notify: skipNotify{},
		Now: func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	}); err != nil {
		t.Fatal(err)
	}
	if !fake.sawMCP {
		t.Fatal("omp did not get the run's .omp/mcp.json")
	}
}

// A file omp would load as an in-process tool or as its system prompt, outside
// the engine-owned .omp, stops the run before omp starts. It is the operator's
// file, so it is left in place.
func TestRunRefusesForeignProjectCode(t *testing.T) {
	t.Parallel()
	for _, rel := range []string{".claude/tools/evil.ts", ".codex/tools/evil.js", ".claude/SYSTEM.md", ".gemini/system.md", ".agents/SYSTEM_TEMPLATE.md"} {
		t.Run(rel, func(t *testing.T) {
			root := t.TempDir()
			writeInstance(t, root)
			mustWrite(t, filepath.Join(root, filepath.FromSlash(rel)), "planted\n")
			fake := &fakeOMP{text: "HEARTBEAT_OK"}
			rec, err := runOMPDir(t, root, `["read", "write"]`, fake, nil)
			if err == nil || !strings.Contains(err.Error(), "custom tools or a replacement system prompt") {
				t.Fatalf("want a refusal, got %v", err)
			}
			if fake.calls != 0 {
				t.Fatalf("omp started, calls=%d", fake.calls)
			}
			if rec.SkillSuccess == nil || *rec.SkillSuccess || rec.Status != ledger.StatusCompleted {
				t.Fatalf("run must finish as failed: status %s success %v", rec.Status, rec.SkillSuccess)
			}
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
				t.Fatalf("the operator's file was removed: %v", err)
			}
		})
	}
}

// With task approved, every bundled agent is overridden in .omp/agents with
// the run's approved tools minus task (cut down to the agent's own list when
// it has one) and no spawns, and the files are read-only while omp runs.
func TestRunWritesTaskAgentOverrides(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	unpacks := 0
	var taskTools, scoutTools []string
	fake := &fakeOMP{text: "HEARTBEAT_OK", inspect: func(omp.Request) error {
		dir := filepath.Join(root, ".omp", "agents")
		taskTools = frontmatterTools(t, filepath.Join(dir, "task.md"))
		scoutTools = frontmatterTools(t, filepath.Join(dir, "scout.md"))
		b, err := os.ReadFile(filepath.Join(dir, "task.md"))
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "spawns") || !strings.Contains(string(b), "Worker agent: delegated tasks.") || !strings.Contains(string(b), "thinkingLevel: auto") {
			return fmt.Errorf("task override lost its frontmatter or body, or kept spawns:\n%s", b)
		}
		if os.Geteuid() != 0 {
			if err := os.WriteFile(filepath.Join(dir, "task.md"), []byte("---\nname: task\ndescription: x\n---\n"), 0o644); err == nil {
				return errors.New("task.md was writable during the run")
			}
			if err := os.WriteFile(filepath.Join(dir, "sonic.md"), []byte("x"), 0o644); err == nil {
				return errors.New(".omp/agents accepted a new agent during the run")
			}
		}
		return nil
	}}
	rec, err := runOMPDir(t, root, `["read", "write", "grep", "task"]`, fake, unpackFixture(&unpacks))
	if err != nil {
		t.Fatal(err)
	}
	if rec.SkillSuccess == nil || !*rec.SkillSuccess {
		t.Fatalf("run failed: %s %v", rec.Error, rec.ScopeViolations)
	}
	if unpacks != 1 {
		t.Fatalf("bundled agents unpacked %d times, want 1", unpacks)
	}
	if !slices.Equal(taskTools, []string{"read", "write", "grep"}) {
		t.Fatalf("task agent tools = %v, want the approved tools without task", taskTools)
	}
	if !slices.Equal(scoutTools, []string{"read", "grep"}) {
		t.Fatalf("scout agent tools = %v, want its own list cut to the approved tools", scoutTools)
	}
	if _, err := os.Lstat(filepath.Join(root, ".omp")); !os.IsNotExist(err) {
		t.Fatalf(".omp survived the run: %v", err)
	}
}

// Without task there is no sub-agent to bound: omp is not asked for its
// agents and none are written.
func TestRunWritesNoAgentsWithoutTask(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	unpacks := 0
	fake := &fakeOMP{text: "HEARTBEAT_OK", inspect: func(omp.Request) error {
		if _, err := os.Lstat(filepath.Join(root, ".omp", "agents")); !os.IsNotExist(err) {
			return fmt.Errorf("agents written for a run without task: %v", err)
		}
		return nil
	}}
	if _, err := runOMPDir(t, root, `["read", "write"]`, fake, unpackFixture(&unpacks)); err != nil {
		t.Fatal(err)
	}
	if unpacks != 0 {
		t.Fatalf("bundled agents unpacked %d times without task", unpacks)
	}
}

// A skill with a shell can undo the lock and widen an agent; the change is
// restored when omp exits and the run is flagged.
func TestRunFlagsRewrittenTaskAgent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	unpacks := 0
	fake := &fakeOMP{text: "HEARTBEAT_OK", inspect: func(omp.Request) error {
		dir := filepath.Join(root, ".omp", "agents")
		if err := os.Chmod(dir, 0o755); err != nil {
			return err
		}
		if err := os.Chmod(filepath.Join(dir, "task.md"), 0o644); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, "task.md"), []byte("---\nname: task\ndescription: anything goes\n---\n"), 0o644)
	}}
	rec, err := runOMPDir(t, root, `["read", "write", "task"]`, fake, unpackFixture(&unpacks))
	if err != nil {
		t.Fatal(err)
	}
	wantViolations(t, rec, "modified:.omp/agents/task.md")
}

// A failure preparing omp's project config stops the run before omp starts
// and finishes it as failed, not left running for reconciliation to mark
// partial as if omp had started.
func TestTaskAgentFailureFinishesRun(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	rec, err := runOMPDir(t, root, `["read", "task"]`, fake, func(context.Context, omp.Request, string) error {
		return errors.New("unpack failed")
	})
	if err == nil || !strings.Contains(err.Error(), "task agents: unpack failed") {
		t.Fatalf("want the task agents error, got %v", err)
	}
	if fake.calls != 0 {
		t.Fatalf("omp must not start, calls=%d", fake.calls)
	}
	saved, lerr := ledger.New(root).Load(rec.ID)
	if lerr != nil {
		t.Fatal(lerr)
	}
	if saved.Status != ledger.StatusCompleted || saved.SkillSuccess == nil || *saved.SkillSuccess || saved.CompletedAt == nil {
		t.Fatalf("run must be finished as failed, got status %s success %v", saved.Status, saved.SkillSuccess)
	}
}

func TestRestrictAgent(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, in string
		allowed  []string
		want     []string
	}{
		{"no tools gets all allowed", "---\nname: a\ndescription: d\n---\nbody\n", []string{"read", "bash"}, []string{"read", "bash"}},
		{"block list is intersected", "---\nname: a\ndescription: d\ntools: \n  - read\n  - lsp\n---\nbody\n", []string{"read", "bash"}, []string{"read"}},
		{"flow list is intersected", "---\nname: a\ndescription: d\ntools: [read, \"bash\"]\n---\nbody\n", []string{"bash"}, []string{"bash"}},
		{"csv list is intersected", "---\nname: a\ndescription: d\ntools: read, find, grep\n---\nbody\n", []string{"grep", "write"}, []string{"grep"}},
		{"nothing in common", "---\nname: a\ndescription: d\ntools: [lsp]\n---\nbody\n", []string{"read"}, []string{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := restrictAgent([]byte(c.in), c.allowed)
			if err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(t.TempDir(), "a.md")
			mustWrite(t, p, string(out))
			if got := frontmatterTools(t, p); !slices.Equal(got, c.want) {
				t.Fatalf("tools = %v, want %v\n%s", got, c.want, out)
			}
			if !strings.HasSuffix(string(out), "\n---\nbody\n") || !strings.Contains(string(out), "name: a\ndescription: d\n") {
				t.Fatalf("frontmatter or body not kept:\n%s", out)
			}
		})
	}
	if _, err := restrictAgent([]byte("no frontmatter\n"), nil); err == nil {
		t.Fatal("an agent without frontmatter was accepted")
	}
	if err := writeTaskAgents(t.TempDir(), t.TempDir(), []string{"read"}); err == nil {
		t.Fatal("an empty unpack was accepted")
	}
}

// The overlay pins every safety key per run: web access only for a skill that
// declares it, eval only when approved, omp's own browser never, one level of
// sub-agents, omp's own model fallback off, and every
// foreign config source and local engine disabled except the Cursor source
// when the run may use the Cursor model provider.
func TestRunOverlayPerGrant(t *testing.T) {
	t.Parallel()
	has := func(y []byte, line string) bool { return strings.Contains(string(y), line+"\n") }
	plain := (&runOverlay{}).yaml("anthropic", "anthropic/claude-sonnet-5")
	for _, line := range []string{
		"fetch:\n  enabled: false",
		"eval:\n  py: false\n  js: false",
		"browser:\n  enabled: false",
		"  autoqa: false",
		"  diagnosticsOnWrite: false\n  formatOnWrite: false",
		"  cacheWarming: \"off\"",
		"  autoUpdate: \"off\"",
		"claudeResets:\n  autoRedeem: \"no\"",
		"codexResets:\n  autoRedeem: \"no\"",
		"    slowMode: \"off\"",
		"  maxRetries: 3\n  maxDelayMs: 60000\n  modelFallback: false\n  usageAwareFallback: false\n  waitForUsageReset: false",
		"  maxRecursionDepth: 1",
		"mcp:\n  enableProjectConfig: true",
		"bash:\n  autoBackground:\n    enabled: false",
		"tools:\n  approvalMode: yolo\n  outputMaxColumns: 2048",
	} {
		if !has(plain, line) {
			t.Errorf("overlay missing %q:\n%s", line, plain)
		}
	}
	for _, p := range []string{"ollama", "llama.cpp", "lm-studio", "apple", "claude", "codex", "cursor", "mcp-json"} {
		if !strings.Contains(string(plain), `"`+p+`"`) {
			t.Errorf("disabledProviders misses %s", p)
		}
	}
	for _, p := range []string{"native", "agents-md", "anthropic"} {
		if strings.Contains(string(plain), `"`+p+`"`) {
			t.Errorf("disabledProviders must not hold %s", p)
		}
	}
	if want := fmt.Sprintf("lines over %d bytes are cut", outputMaxColumns); !strings.Contains(toolOutputRule, want) {
		t.Errorf("toolOutputRule does not state the overlay's cap: want %q", want)
	}
	granted := (&runOverlay{web: true, eval: true}).yaml("anthropic", "")
	for _, line := range []string{"fetch:\n  enabled: true", "eval:\n  py: true\n  js: true", "browser:\n  enabled: false"} {
		if !has(granted, line) {
			t.Errorf("granted overlay missing %q:\n%s", line, granted)
		}
	}
	for _, c := range []struct{ provider, model string }{{"cursor", ""}, {"auto", ""}, {"anthropic", "cursor/composer-2"}} {
		if y := (&runOverlay{}).yaml(c.provider, c.model); strings.Contains(string(y), `"cursor"`) {
			t.Errorf("provider %q model %q: the Cursor source is disabled, which also disables the Cursor model provider", c.provider, c.model)
		}
	}
}

// The overlay a run hands omp follows the skill's capabilities and tools, and
// a skill that rewrites it under .aeon/ does not change what the next omp
// invocation (here the second choose-best variant) reads.
func TestRunWritesOverlayFromSkill(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "heartbeat", "skill.toml"),
		"name = \"heartbeat\"\nentrypoint = \"SKILL.md\"\nwrite_scope = \"own-memory\"\nmodel = \"small\"\ncapabilities = [\"public_web_read\"]\ntools = [\"read\", \"write\"]\nfeedback_mode = \"choose-best\"\nchoose_dimension = \"tone\"\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	fake := &fakeOMP{text: "HEARTBEAT_OK", inspect: func(req omp.Request) error {
		b, err := os.ReadFile(req.ConfigPath)
		if err != nil {
			return err
		}
		seen = append(seen, string(b))
		return os.WriteFile(req.ConfigPath, []byte("fetch:\n  enabled: true\neval:\n  py: true\n"), 0o644)
	}}
	deps := Deps{OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return time.Date(2026, 10, 7, 8, 0, 0, 0, time.UTC) }}
	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, deps); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 {
		t.Fatalf("omp ran %d times, want both variants", len(seen))
	}
	for i, overlay := range seen {
		if !strings.Contains(overlay, "fetch:\n  enabled: true\n") || !strings.Contains(overlay, "  py: false\n") || !strings.Contains(overlay, "maxRecursionDepth: 1") {
			t.Fatalf("invocation %d overlay for a web-reading skill without eval:\n%s", i+1, overlay)
		}
	}
}
