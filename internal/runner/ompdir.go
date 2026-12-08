package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/scope"
)

// ompDir is the workspace's omp project config dir. omp loads far more than
// mcp.json from it, --no-extensions or not: custom tools from tools/ (run in
// omp's own process), config.yml and settings.json (merged settings), task
// agents from agents/ (which replace bundled ones by name), plugins/ and its
// installed_plugins.json, lsp config, SYSTEM.md, SYSTEM_TEMPLATE.md, AGENTS.md
// and RULES.md. One a skill left behind would run or speak in every later run
// (other skills, delegated children) with that run's credentials. So the
// engine owns the whole dir: it is emptied before a run writes its own files
// there, pinned and locked around each omp invocation (runGuard), and emptied
// again after.
const ompDir = ".omp"

// taskAgentsDir is where omp looks for project task agents.
const taskAgentsDir = ".omp/agents"

// clearWorkspaceOMP removes .omp and everything under it. A symlinked .omp,
// or anything else that is not a real directory, is removed itself, so the
// removal never reaches through it.
func clearWorkspaceOMP(workspace string) error {
	dir := filepath.Join(workspace, ompDir)
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return os.Remove(dir)
	}
	if err := unlockWorkspaceOMP(workspace); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// lockWorkspaceOMP makes everything under .omp read-only while omp runs. omp
// rescans .omp/agents on every task call, so a skill holding omp's write or
// edit tool (and no shell) could otherwise rewrite an agent's tool list
// mid-run and hand a sub-agent tools the skill was never given. A skill with
// a shell can undo the modes; runGuard still restores and flags any change
// when omp exits.
func lockWorkspaceOMP(workspace string) error {
	return chmodOMP(workspace, 0o555, 0o444)
}

// unlockWorkspaceOMP gives .omp back the modes the engine writes it with, so
// it can be restored or removed.
func unlockWorkspaceOMP(workspace string) error {
	return chmodOMP(workspace, 0o755, 0o644)
}

// chmodOMP sets every real directory and regular file under .omp to dirMode
// and fileMode. Symlinks are neither changed nor followed.
func chmodOMP(workspace string, dirMode, fileMode fs.FileMode) error {
	root := filepath.Join(workspace, ompDir)
	if info, err := os.Lstat(root); err != nil || !info.IsDir() {
		return nil
	}
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.Chmod(p, dirMode)
		case d.Type().IsRegular():
			return os.Chmod(p, fileMode)
		}
		return nil
	})
}

// agentFile is the file name `omp agents unpack` gives a bundled agent.
var agentFile = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*\.md$`)

// writeTaskAgents writes a project override into .omp/agents for every
// bundled task agent found in bundled (the output of omp.UnpackAgents).
//
// omp's --tools sets the main session's tool list but not its
// restrictToolNames, and a sub-agent takes its tools from its own definition:
// the bundled task and sonic agents declare none, so a task child would get
// every built-in (bash, edit, write, eval with the browser prelude) whatever
// the skill was approved. A project agent replaces the bundled one of the same
// name, so each override keeps the bundled prompt and frontmatter but limits
// tools to the run's approved tools without task (intersected with the
// agent's own list when it declares one) and drops spawns.
func writeTaskAgents(workspace, bundled string, tools []string) error {
	entries, err := os.ReadDir(bundled)
	if err != nil {
		return err
	}
	child := make([]string, 0, len(tools))
	for _, t := range tools {
		if t != "task" {
			child = append(child, t)
		}
	}
	n := 0
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".md") {
			continue
		}
		if !agentFile.MatchString(name) || !e.Type().IsRegular() {
			return fmt.Errorf("unexpected bundled agent file %q", name)
		}
		raw, err := os.ReadFile(filepath.Join(bundled, name))
		if err != nil {
			return err
		}
		out, err := restrictAgent(raw, child)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if _, err := scope.WriteFileNoFollow(workspace, path.Join(taskAgentsDir, name), out); err != nil {
			return err
		}
		n++
	}
	if n == 0 {
		return errors.New("omp listed no bundled task agents")
	}
	return nil
}

// restrictAgent rewrites an agent file's YAML frontmatter: the tools and
// spawns keys are dropped and tools is set to allowed, or to the part of the
// agent's own tool list inside allowed. Everything else, the prompt body
// included, is kept as omp wrote it.
func restrictAgent(raw []byte, allowed []string) ([]byte, error) {
	s := string(raw)
	if !strings.HasPrefix(s, "---\n") {
		return nil, errors.New("no frontmatter")
	}
	end := strings.Index(s[4:], "\n---\n")
	if end < 0 {
		return nil, errors.New("unterminated frontmatter")
	}
	front, body := s[4:4+end], s[4+end+len("\n---\n"):]
	var keep, declared []string
	hasTools := false
	dropping := ""
	for _, line := range strings.Split(front, "\n") {
		if key, rest, ok := topLevelKey(line); ok {
			dropping = ""
			switch key {
			case "tools":
				hasTools = true
				declared = append(declared, flowItems(rest)...)
				dropping = key
				continue
			case "spawns":
				dropping = key
				continue
			}
			keep = append(keep, line)
			continue
		}
		if dropping != "" {
			if item, ok := blockItem(line); ok && dropping == "tools" {
				declared = append(declared, item)
			}
			continue
		}
		keep = append(keep, line)
	}
	tools := allowed
	if hasTools {
		tools = []string{}
		for _, t := range allowed {
			if slices.Contains(declared, t) {
				tools = append(tools, t)
			}
		}
	}
	list, err := json.Marshal(tools)
	if err != nil {
		return nil, err
	}
	keep = append(keep, "tools: "+string(list))
	return []byte("---\n" + strings.Join(keep, "\n") + "\n---\n" + body), nil
}

// topLevelKey splits a frontmatter line that starts a top-level key.
func topLevelKey(line string) (key, rest string, ok bool) {
	if line == "" || strings.ContainsRune(" \t-#", rune(line[0])) {
		return "", "", false
	}
	key, rest, ok = strings.Cut(line, ":")
	if !ok {
		return "", "", false
	}
	return strings.Trim(strings.TrimSpace(key), `"'`), strings.TrimSpace(rest), true
}

// flowItems reads an inline list value: a, b or [a, "b"].
func flowItems(v string) []string {
	v = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(v), "["), "]"))
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.Trim(strings.TrimSpace(p), `"'`); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// blockItem reads one "- item" line of a block list.
func blockItem(line string) (string, bool) {
	t := strings.TrimSpace(line)
	if !strings.HasPrefix(t, "-") {
		return "", false
	}
	item := strings.Trim(strings.TrimSpace(t[1:]), `"'`)
	return item, item != ""
}

// runOverlay is the --config overlay a run hands omp. omp merges project
// settings (.omp/config.yml and settings.json, but also .claude/settings.json,
// .cursor/settings.json, .codex/config.toml, .gemini/settings.json) under it,
// so every key that keeps a run inside Aeon Next's bounds is pinned here rather
// than left at its default. It is rewritten before each omp invocation: it
// sits under the scope-skipped .aeon/, and the cascade can move the run to
// another provider.
type runOverlay struct {
	path string
	// web is whether the skill declares web access; it gates omp's fetch tool
	// and URL reads through read.
	web bool
	// eval is whether eval is among the approved tools.
	eval bool
	// mcp is whether the run mounts MCP servers from .omp/mcp.json.
	mcp bool
}

// mcpStartupMs is how long omp waits for mounted MCP servers before it fixes
// the tool list. omp's default is 250ms, which a cold `aeon mcp proxy`
// (430-634ms on a first macOS run) misses, and omp then rejects a --tools list
// naming that server's tools as unknown. 0 would wait without a bound, so a
// hung server is cut off here and reported (OMP_MCP_REQUIRE_READY).
const mcpStartupMs = 10000

// outputMaxColumns is the per-line byte cap of tool output in a run. omp cuts
// at 768 by default, under the 900 to 1500 widths models pick for cut and jq
// slices. toolOutputRule states it to the model.
const outputMaxColumns = 2048

// localProviders are omp's keyless local model engines, which it probes on
// localhost and may fall back to. Aeon Next never runs a skill on one.
var localProviders = []string{"ollama", "llama.cpp", "lm-studio", "apple", "local", "vllm"}

// foreignSources are omp discovery providers that read other tools' project
// and user config: MCP servers (.mcp.json, .cursor/mcp.json, .vscode,
// .codex/config.toml, ...), custom tools and hooks (.claude/tools,
// .codex/tools), system prompts, skills, prompts and ssh hosts. The run's
// tools, MCP servers and prompt come from Aeon Next alone; native (.omp, which
// the engine owns) and the AGENTS.md / CLAUDE.md context files stay on.
// "cursor" is also the Cursor model provider's id, so it is left on for a run
// that may use that provider.
var foreignSources = []string{
	"claude", "claude-plugins", "codex", "gemini", "opencode", "cursor",
	"windsurf", "cline", "github", "vscode", "agents", "agent-plugins",
	"omp-plugins", "skillshare", "mcp-json", "ssh-json",
}

// write renders the overlay for an invocation on provider with model.
func (o *runOverlay) write(provider, model string) error {
	if o == nil {
		return nil
	}
	return os.WriteFile(o.path, o.yaml(provider, model), 0o644)
}

// yaml renders the overlay. Every key and enum value was checked against the
// settings schema of omp v18.6.3 and v18.8.3, and each one was seen to win
// over a project .omp/config.yml and .claude/settings.json in both. omp says
// nothing about an unknown key or a rejected value, so a typo here is silent.
func (o *runOverlay) yaml(provider, model string) []byte {
	disabled := slices.Clone(localProviders)
	for _, p := range foreignSources {
		if p == "cursor" && mayUseCursor(provider, model) {
			continue
		}
		disabled = append(disabled, p)
	}
	quoted := make([]string, len(disabled))
	for i, p := range disabled {
		quoted[i] = `"` + p + `"`
	}
	var b strings.Builder
	// bash.autoBackground and async are off for headless runs: an
	// auto-backgrounded scanner command (forge build, slither, a long clone)
	// cannot be joined after omp exits, so the run is failed as unawaited
	// (issue #237) even when the skill's real work is complete. Skills wrap
	// long commands in `timeout N` themselves; keeping them in the foreground
	// is the contract. tools.outputMaxColumns (a number, default 768, in both
	// schemas) is raised so the widths models habitually pick (cut -c1-900,
	// .[0:1200]) come back whole; toolOutputRule states the same number.
	fmt.Fprintf(&b, "tools:\n  approvalMode: yolo\n  outputMaxColumns: %d\n", outputMaxColumns)
	b.WriteString("bash:\n  autoBackground:\n    enabled: false\n")
	b.WriteString("async:\n  enabled: false\n")
	fmt.Fprintf(&b, "fetch:\n  enabled: %t\n", o.web)
	fmt.Fprintf(&b, "eval:\n  py: %t\n  js: %t\n  autoBackground:\n    enabled: false\n", o.eval, o.eval)
	// omp's own puppeteer browser and desktop control (eval preludes) would
	// drive a browser outside the computer-use interceptor and its domain
	// allowlist, so they are off even in a computer_use run, which gets its
	// browser as an MCP server behind the interceptor.
	b.WriteString("browser:\n  enabled: false\n")
	b.WriteString("computer:\n  enabled: false\n")
	// Background work no run asked for: omp's auto-QA reporter, the advisor
	// model, memory backends, cache-warming requests, marketplace updates and
	// redeeming a subscription's usage reset on the operator's behalf.
	b.WriteString("dev:\n  autoqa: false\n")
	b.WriteString("advisor:\n  enabled: false\n")
	b.WriteString("memories:\n  enabled: false\n")
	b.WriteString("autolearn:\n  enabled: false\n")
	b.WriteString("providers:\n  cacheWarming: \"off\"\n  anthropic:\n    slowMode: \"off\"\n")
	b.WriteString("marketplace:\n  autoUpdate: \"off\"\n")
	b.WriteString("claudeResets:\n  autoRedeem: \"no\"\n")
	b.WriteString("codexResets:\n  autoRedeem: \"no\"\n")
	// Belt and braces with --no-lsp: no language server starts on a write.
	b.WriteString("lsp:\n  diagnosticsOnWrite: false\n  formatOnWrite: false\n")
	// Aeon Next owns the cascade and model attribution: omp must not switch
	// model or wait out a usage window on its own, and should fail fast so
	// the cascade decides.
	b.WriteString("retry:\n  maxRetries: 3\n  maxDelayMs: 60000\n  modelFallback: false\n  usageAwareFallback: false\n  waitForUsageReset: false\n")
	// One level of sub-agents: a task child cannot spawn its own. The
	// concurrency fits the largest hunter batch in one wave: sc-audit's nine
	// (seven lenses, a wildcard and a cross-lens hunter). Children get no LSP and
	// work in the workspace itself, where the scope check sees what they write.
	b.WriteString("task:\n  maxRecursionDepth: 1\n  maxConcurrency: 9\n  enableLsp: false\n  isolation:\n    enabled: false\n  agentModelOverrides: null\n")
	// The runner's masks and servers live in the project .omp/mcp.json.
	b.WriteString("mcp:\n  enableProjectConfig: true\n")
	if o.mcp {
		fmt.Fprintf(&b, "  startupTimeoutMs: %d\n", mcpStartupMs)
	}
	// omp swaps secret-shaped env values (names ending KEY, TOKEN, SECRET, ...)
	// and vendor-prefixed tokens (ghp_, github_pat_, sk-, ...) for placeholders
	// before a provider sees them, and puts the real values back in tool
	// arguments, so a command still runs with the credential. It matches by
	// value: the GH_GLOBAL PAT reaches a granted run as GH_TOKEN and
	// GITHUB_TOKEN (BuildEnv), so it is masked wherever it appears. Aeon Next's
	// own redaction of omp.jsonl, outputs and channels works on the real values
	// and is unchanged.
	b.WriteString("secrets:\n  enabled: true\n")
	b.WriteString("enabledProviders: []\n")
	b.WriteString("disabledProviders: [" + strings.Join(quoted, ", ") + "]\n")
	return []byte(b.String())
}

// mayUseCursor reports whether an invocation could run on the Cursor model
// provider, whose id disabledProviders shares with Cursor's config discovery.
// A provider-qualified model decides; otherwise the run's provider does, and
// auto may land anywhere.
func mayUseCursor(provider, model string) bool {
	if prefix, _, ok := strings.Cut(model, "/"); ok {
		return auth.CanonicalProvider(prefix) == "cursor"
	}
	p := auth.CanonicalProvider(provider)
	return p == "auto" || p == "cursor"
}

// prepareTaskAgents writes the run's task agent overrides (writeTaskAgents)
// from the bundled agents of the omp req runs. Under a fake engine with no
// UnpackAgents seam there is no binary to ask, so nothing is written.
func prepareTaskAgents(ctx context.Context, workspace string, req omp.Request, deps Deps) error {
	unpack := deps.UnpackAgents
	if unpack == nil {
		if isFake(deps.OMP) {
			return nil
		}
		unpack = omp.UnpackAgents
	}
	dir, err := os.MkdirTemp("", "aeon-agents-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := unpack(ctx, req, dir); err != nil {
		return err
	}
	return writeTaskAgents(workspace, dir, req.Tools)
}
