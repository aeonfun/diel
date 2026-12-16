// Package capability is the closed catalog of runtime capabilities (spec section
// 6) and the mapping from a tool to the capability it needs. Capabilities are
// enforced by the runtime, not merely described in prompts: a write-capable tool
// whose capability lacks a bounded grant is stripped from the tool surface a run
// sees, so the model cannot invoke it at all.
//
// Granularity tracks reversibility, not resource type (section 6): sign is split
// from onchain_transfer because a typed-message signature can drain a wallet with
// no transfer; refund and payment are split from a plain external_api call
// because money leaves the account; account_settings is split from
// repository_write. The catalog is closed so a typo like "deploi" is rejected at
// config load instead of silently granting nothing.
package capability

import (
	"sort"
	"strings"
)

// known is every valid capability name.
var known = map[string]bool{
	"public_web_read":     true,
	"external_api":        true,
	"repository_read":     true,
	"repository_write":    true,
	"sends_notifications": true,
	"computer_use":        true,
	"publish":             true,
	"deploy":              true,
	"onchain_transfer":    true,
	"sign":                true,
	"payment":             true,
	"refund":              true,
	"account_settings":    true,
	// local_history_read hands a skill a scrubbed digest of the operator's local
	// coding-agent history (internal/agenthistory). It is read-only but private,
	// so the runner requires its own active grant for every run that declares it.
	"local_history_read": true,
	// model_credentials is a grant-only capability: a grant carrying it lets a
	// skill's secrets list forward model-provider credentials (Anthropic,
	// OpenAI, OpenRouter, xAI, ... keys and OAuth tokens), and its targets name
	// the provider ids it allows. A skill asks by listing the key in secrets,
	// never by declaring the capability.
	"model_credentials": true,
	// outbound_send is a grant-only capability: a grant carrying it lets the
	// engine's outbound dispatcher send an operator-approved disclosure draft
	// to the repos its targets name ([security] outbound = "approve"). Skill
	// runs never get it.
	"outbound_send": true,
}

// grantOnly are capabilities a grant may carry but a skill manifest may not
// declare.
var grantOnly = map[string]bool{"model_credentials": true, "outbound_send": true}

// write is the subset whose blast radius requires an explicit, bounded grant. A
// tool needing one of these is exposed only when a matching grant is active.
var write = map[string]bool{
	"repository_write": true,
	"computer_use":     true,
	"publish":          true,
	"deploy":           true,
	"onchain_transfer": true,
	"sign":             true,
	"payment":          true,
	"refund":           true,
	"account_settings": true,
}

// toolPrefix maps a tool-name prefix to the capability it implies, used when a
// tool server does not declare its capability explicitly.
var toolPrefix = map[string]string{
	"deploy":   "deploy",
	"sign":     "sign",
	"payment":  "payment",
	"pay":      "payment",
	"refund":   "refund",
	"onchain":  "onchain_transfer",
	"wallet":   "onchain_transfer",
	"computer": "computer_use",
	// Browser-automation tool servers (browser-use exposes browser_*, Browserbase
	// exposes browserbase_*) drive a browser, so they need computer_use even when a
	// server omits an explicit capability. Without this a browser tool would be
	// treated as read-only: never grant-gated and never run behind the interceptor.
	"browser":     "computer_use",
	"browserbase": "computer_use",
	// The common browser MCP servers by the names they are usually mounted under
	// (mcp__playwright_browser_click, mcp__chrome-devtools_click, ...).
	"browser-use":     "computer_use",
	"playwright":      "computer_use",
	"puppeteer":       "computer_use",
	"chrome-devtools": "computer_use",
	"chrome":          "computer_use",
	"stagehand":       "computer_use",
	"hyperbrowser":    "computer_use",
	"selenium":        "computer_use",
	"publish":         "publish",
	"account":         "account_settings",
}

// Valid reports whether c is a catalog capability. The empty string is allowed
// so a skill or tool may declare none.
func Valid(c string) bool {
	c = strings.TrimSpace(c)
	return c == "" || known[c]
}

// GrantOnly reports whether c may appear only in a grant, not in a skill's
// capabilities.
func GrantOnly(c string) bool {
	return grantOnly[strings.TrimSpace(c)]
}

// IsWrite reports whether c is write-capable and so requires a bounded grant.
func IsWrite(c string) bool {
	return write[strings.TrimSpace(c)]
}

// All returns the catalog, sorted, for help text and tests.
func All() []string {
	out := make([]string, 0, len(known))
	for c := range known {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// Required returns the capability a tool needs. An explicitly declared capability
// (from the tool server config) always wins; otherwise it is inferred from the
// tool's server segment (see ServerName and Infer). A tool with no declared or
// inferred capability requires none (read-only).
func Required(tool, declared string) string {
	if d := strings.TrimSpace(declared); d != "" {
		return d
	}
	return Infer(ServerName(tool))
}

// MountName is the name omp gives an MCP server's tool: mcp__<server>_<tool>,
// with both parts lowercased, every run of characters outside [a-z0-9_] turned
// into one "_", repeated "_" collapsed and leading or trailing "_" trimmed (a
// server "browser-use" mounts its tools as mcp__browser_use_<tool>). The server
// prefix is de-duplicated when the tool's own name already carries it (a server
// "browser" exposing "browser_navigate" mounts as mcp__browser_navigate). Every
// place that predicts a mounted name goes through here so it matches what omp
// registers.
func MountName(server, tool string) string {
	srv := mountPart(server, "server")
	return "mcp__" + srv + "_" + strings.TrimPrefix(mountPart(tool, "tool"), srv+"_")
}

// MountPrefix is the prefix every tool of a server mounts under.
func MountPrefix(server string) string {
	return "mcp__" + mountPart(server, "server") + "_"
}

// mountPart applies omp's name normalization to one part of a mounted name,
// using fallback when nothing is left.
func mountPart(s, fallback string) string {
	var b strings.Builder
	under := true // drops leading "_" and collapses runs
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			under = false
			continue
		}
		if !under {
			b.WriteByte('_')
			under = true
		}
	}
	out := strings.TrimSuffix(b.String(), "_")
	if out == "" {
		return fallback
	}
	return out
}

// ServerName returns the tool-server segment of a tool name: the text before the
// first "." of a dotted entry ("vercel.deploy" -> "vercel"), otherwise before the
// first "_" of a mounted or bare name ("mcp__vercel_deploy" -> "vercel"). A "-"
// is not a separator, so a hyphenated server keeps its whole name
// ("browser-use.browser_navigate" -> "browser-use"). The runner resolves the
// server a tool belongs to with this same cut, so the capability inferred here
// and the server the tool is mounted on never disagree.
func ServerName(tool string) string {
	tool = strings.TrimPrefix(strings.TrimSpace(tool), "mcp__")
	for _, sep := range []string{".", "_"} {
		if i := strings.Index(tool, sep); i > 0 {
			return tool[:i]
		}
	}
	return tool
}

// Infer returns the capability a tool-server name implies, or "" for none. The
// whole name is looked up first ("chrome-devtools"), then its leading word before
// a "-" or "_" ("browser-use" -> "browser", "deploy-bot" -> "deploy"), so a
// variant of a mapped name is still gated instead of treated as read-only.
func Infer(server string) string {
	server = strings.ToLower(strings.TrimSpace(server))
	if c, ok := toolPrefix[server]; ok {
		return c
	}
	if i := strings.IndexAny(server, "-_"); i > 0 {
		return toolPrefix[server[:i]]
	}
	return ""
}

// codeExec are omp built-in tools that run code the model writes, or start
// children that can (task). A computer_use skill may not declare any of them:
// a computer-use run is not sandboxed (the local browser cannot run under the
// macOS profile), so a shell there reaches the browser profile, its CDP port,
// the confirm hand-off and the emergency stop with none of the interceptor's
// checks.
var codeExec = map[string]bool{
	"bash": true, "sh": true, "shell": true, "exec": true, "python": true,
	"eval": true, "notebook": true, "ssh": true, "task": true,
}

// CodeExecTools returns the declared tools that run model-written code (see
// codeExec). Only bare built-in names count; an MCP tool ("server.tool",
// "mcp__...") is gated by its server instead.
func CodeExecTools(tools []string) []string {
	var out []string
	for _, t := range tools {
		t = strings.ToLower(strings.TrimSpace(t))
		if codeExec[t] {
			out = append(out, t)
		}
	}
	return out
}
