package runner

import (
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// TestEnforceToolCapsStripsUngranted: a write-capable tool is dropped from the
// surface when no grant covers it, and its capability is reported so the run can
// degrade. Read-only tools are always kept.
func TestEnforceToolCapsStripsUngranted(t *testing.T) {
	t.Parallel()
	cfg := &config.File{}
	cfg.OMP.Provider = "auto"
	sk := &skill.Skill{Tools: []string{"web.search", "deploy.vercel", "sign.permit"}}

	approved, stripped := enforceToolCaps(cfg, sk, "local", time.Now())
	if !contains(approved, "web.search") {
		t.Fatalf("read-only tool must be kept: %v", approved)
	}
	if contains(approved, "deploy.vercel") || contains(approved, "sign.permit") {
		t.Fatalf("write-capable tools must be stripped without a grant: %v", approved)
	}
	if !contains(stripped, "deploy") || !contains(stripped, "sign") {
		t.Fatalf("stripped caps = %v, want deploy and sign", stripped)
	}
}

// TestEnforceToolCapsKeepsGranted: a grant restores the tool it covers; other
// write-capable tools stay stripped.
func TestEnforceToolCapsKeepsGranted(t *testing.T) {
	t.Parallel()
	cfg := &config.File{
		Grants: map[string]config.Grant{
			"vercel": {Capabilities: []string{"deploy"}},
		},
	}
	cfg.OMP.Provider = "auto"
	sk := &skill.Skill{Tools: []string{"deploy.vercel", "sign.permit"}}

	approved, stripped := enforceToolCaps(cfg, sk, "local", time.Now())
	if !contains(approved, "deploy.vercel") {
		t.Fatalf("granted deploy tool must be kept: %v", approved)
	}
	if contains(approved, "sign.permit") {
		t.Fatalf("ungranted sign tool must stay stripped: %v", approved)
	}
	if contains(stripped, "deploy") {
		t.Fatalf("deploy must not be reported stripped once granted: %v", stripped)
	}
	if !contains(stripped, "sign") {
		t.Fatalf("sign should still be stripped: %v", stripped)
	}
}

// TestEnforceToolCapsRespectsExplicitServerCapability: a tool whose server
// declares a write capability is stripped even though its name looks read-only.
func TestEnforceToolCapsRespectsExplicitServerCapability(t *testing.T) {
	t.Parallel()
	cfg := &config.File{
		Tools: config.Tools{Servers: []config.ToolServer{
			{Name: "vault", Command: "vault", Capability: "sign"},
		}},
	}
	cfg.OMP.Provider = "auto"
	sk := &skill.Skill{Tools: []string{"vault.read"}}

	approved, stripped := enforceToolCaps(cfg, sk, "local", time.Now())
	if contains(approved, "vault.read") {
		t.Fatalf("a tool with an explicit write capability must be stripped: %v", approved)
	}
	if !contains(stripped, "sign") {
		t.Fatalf("stripped = %v, want sign", stripped)
	}
}

// TestEnforceToolCapsHonorsTargetedComputerUseGrant: a computer_use grant scoped
// to the configured allow_domains keeps the tool. Before the issue #191 fix the
// tool-surface strip called FindGrant with no target, so a targeted grant was
// always rejected and the tool was silently dropped despite the config loading
// clean.
func TestEnforceToolCapsHonorsTargetedComputerUseGrant(t *testing.T) {
	t.Parallel()
	cfg := &config.File{
		Grants: map[string]config.Grant{
			"cu": {Capabilities: []string{"computer_use"}, Targets: []string{"example.com"}},
		},
	}
	cfg.OMP.Provider = "auto"
	cfg.ComputerUse.AllowDomains = []string{"example.com"}
	sk := &skill.Skill{Tools: []string{"browser.navigate"}, Capabilities: []string{"computer_use"}}

	approved, stripped := enforceToolCaps(cfg, sk, "local", time.Now())
	if !contains(approved, "browser.navigate") {
		t.Fatalf("a computer_use grant scoped to the allowed domain must keep the tool: approved=%v stripped=%v", approved, stripped)
	}
}

// TestEnforceToolCapsStripsComputerUseGrantMissingDomain: a grant that covers only
// some of the allowed domains does not authorize the full reachable surface, so
// the tool stays stripped.
func TestEnforceToolCapsStripsComputerUseGrantMissingDomain(t *testing.T) {
	t.Parallel()
	cfg := &config.File{
		Grants: map[string]config.Grant{
			"cu": {Capabilities: []string{"computer_use"}, Targets: []string{"example.com"}},
		},
	}
	cfg.OMP.Provider = "auto"
	cfg.ComputerUse.AllowDomains = []string{"example.com", "other.com"}
	sk := &skill.Skill{Tools: []string{"browser.navigate"}, Capabilities: []string{"computer_use"}}

	approved, _ := enforceToolCaps(cfg, sk, "local", time.Now())
	if contains(approved, "browser.navigate") {
		t.Fatalf("a grant covering only some allowed domains must not authorize the tool: %v", approved)
	}
}

// TestEnforceToolCapsUnscopedGrantCoversComputerUse: an unscoped ("anywhere")
// grant still covers a capability that resolves to targets, so threading the
// target never regresses the broad-grant case.
func TestEnforceToolCapsUnscopedGrantCoversComputerUse(t *testing.T) {
	t.Parallel()
	cfg := &config.File{
		Grants: map[string]config.Grant{
			"cu": {Capabilities: []string{"computer_use"}},
		},
	}
	cfg.OMP.Provider = "auto"
	cfg.ComputerUse.AllowDomains = []string{"example.com"}
	sk := &skill.Skill{Tools: []string{"browser.navigate"}, Capabilities: []string{"computer_use"}}

	approved, _ := enforceToolCaps(cfg, sk, "local", time.Now())
	if !contains(approved, "browser.navigate") {
		t.Fatalf("an unscoped grant must still cover computer_use: %v", approved)
	}
}

// TestEnforceToolCapsComputerUseNeedsManifest: a config-wide computer_use grant
// does not hand a browser tool to a skill whose manifest does not declare
// computer_use, whatever the browser server is called.
func TestEnforceToolCapsComputerUseNeedsManifest(t *testing.T) {
	t.Parallel()
	cfg := &config.File{
		Grants: map[string]config.Grant{
			"cu": {Capabilities: []string{"computer_use"}},
		},
	}
	cfg.OMP.Provider = "auto"
	cfg.ComputerUse.AllowDomains = []string{"example.com"}
	tools := []string{"web.search", "browser.navigate", "mcp__browser-use_browser_navigate", "mcp__playwright_browser_click", "mcp__chrome-devtools_click"}

	approved, stripped := enforceToolCaps(cfg, &skill.Skill{Tools: tools}, "local", time.Now())
	if len(approved) != 1 || approved[0] != "web.search" {
		t.Fatalf("only the read-only tool may survive without computer_use declared: %v", approved)
	}
	if !contains(stripped, "computer_use") {
		t.Fatalf("stripped = %v, want computer_use", stripped)
	}

	approved, _ = enforceToolCaps(cfg, &skill.Skill{Tools: tools, Capabilities: []string{"computer_use"}}, "local", time.Now())
	if len(approved) != len(tools) {
		t.Fatalf("a skill declaring computer_use keeps its granted browser tools: %v", approved)
	}
}

// TestCuServerNamesMatchesConfiguredBrowserServers: a hyphenated or underscored
// browser server is recognized by its configured name, so it is wrapped by the
// interceptor rather than the plain proxy.
func TestCuServerNamesMatchesConfiguredBrowserServers(t *testing.T) {
	t.Parallel()
	cfg := &config.File{}
	cfg.Tools.Servers = []config.ToolServer{
		{Name: "browser-use", Command: "browser-use"},
		{Name: "chrome_devtools", Command: "chrome-devtools-mcp"},
		{Name: "notes", Command: "mcp-notes"},
	}
	got := cuServerNames(cfg, []string{"mcp__browser-use_browser_navigate", "mcp__chrome_devtools_click", "mcp__notes_read"})
	if !got["browser-use"] || !got["chrome_devtools"] || got["notes"] {
		t.Fatalf("cuServerNames = %v, want browser-use and chrome_devtools only", got)
	}
}

// TestAggregateToolCalls: an ordered call list collapses to per-name counts in
// first-seen order.
func TestAggregateToolCalls(t *testing.T) {
	t.Parallel()
	calls := []omp.ToolCall{{Name: "bash"}, {Name: "web_fetch"}, {Name: "bash"}, {Name: "bash"}}
	got := aggregateToolCalls(calls)
	if len(got) != 2 {
		t.Fatalf("want 2 distinct tools, got %d", len(got))
	}
	if got[0].Name != "bash" || got[0].Count != 3 {
		t.Fatalf("bash stat = %+v, want count 3", got[0])
	}
	if got[1].Name != "web_fetch" || got[1].Count != 1 {
		t.Fatalf("web_fetch stat = %+v", got[1])
	}
	if aggregateToolCalls(nil) != nil {
		t.Fatal("no calls should aggregate to nil")
	}
}

// TestAggregateToolCallsCountsSubtasks: one task call that batches three
// reviewers records count 1 and subtasks 3, and task calls add up, so the
// scorer does not read a batch of reviewers as one (#76 in the feedback inbox).
func TestAggregateToolCallsCountsSubtasks(t *testing.T) {
	t.Parallel()
	calls := []omp.ToolCall{
		{Name: "task", Input: `{"context":"review","tasks":[{"id":"r1"},{"id":"r2"},{"id":"r3"}]}`},
		{Name: "bash", Input: `{"command":"ls"}`},
		{Name: "task", Input: `{"tasks":[{"id":"v1"}]}`},
	}
	got := aggregateToolCalls(calls)
	if len(got) != 2 {
		t.Fatalf("want 2 distinct tools, got %+v", got)
	}
	if got[0].Name != "task" || got[0].Count != 2 || got[0].Subtasks != 4 {
		t.Fatalf("task stat = %+v, want count 2 subtasks 4", got[0])
	}
	if got[1].Name != "bash" || got[1].Count != 1 || got[1].Subtasks != 0 {
		t.Fatalf("bash stat = %+v, want count 1 and no subtasks", got[1])
	}
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}
