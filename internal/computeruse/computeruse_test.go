package computeruse

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
)

func enabledPolicy() config.ComputerUse {
	return config.ComputerUse{
		Enabled:      true,
		ProfileDir:   "/tmp/isolated-profile",
		AllowDomains: []string{"example.com", "docs.internal"},
	}
}

// TestPreflightFailsClosed: every missing guardrail (executor, enable flag,
// profile, allowlist, emergency stop) blocks the run; a fully configured local
// policy passes.
func TestPreflightFailsClosed(t *testing.T) {
	ws := t.TempDir()

	if err := Preflight(enabledPolicy(), ws, "actions"); err == nil {
		t.Fatal("computer use must be refused off the local executor")
	}
	if err := Preflight(config.ComputerUse{}, ws, "local"); err == nil {
		t.Fatal("disabled computer use must fail closed")
	}
	noProfile := enabledPolicy()
	noProfile.ProfileDir = ""
	if err := Preflight(noProfile, ws, "local"); err == nil {
		t.Fatal("missing isolated profile must fail closed")
	}
	noAllow := enabledPolicy()
	noAllow.AllowDomains = nil
	if err := Preflight(noAllow, ws, "local"); err == nil {
		t.Fatal("empty allowlist must fail closed")
	}

	if err := Preflight(enabledPolicy(), ws, "local"); err != nil {
		t.Fatalf("a fully configured local policy should pass: %v", err)
	}

	// Emergency stop blocks even a valid policy.
	if err := Stop(ws); err != nil {
		t.Fatal(err)
	}
	if err := Preflight(enabledPolicy(), ws, "local"); err == nil {
		t.Fatal("an engaged emergency stop must block the run")
	}
	if err := Resume(ws); err != nil {
		t.Fatal(err)
	}
	if err := Preflight(enabledPolicy(), ws, "local"); err != nil {
		t.Fatalf("clearing the stop should re-allow: %v", err)
	}
}

// TestPreflightLocalOnActionsOptIn: the local backend stays refused on Actions
// unless local_on_actions is set, and the opt-in still needs every other
// guardrail.
func TestPreflightLocalOnActionsOptIn(t *testing.T) {
	ws := t.TempDir()
	cu := enabledPolicy()
	cu.LocalOnActions = true
	if err := Preflight(cu, ws, "actions"); err != nil {
		t.Fatalf("local_on_actions should allow a local browser on an Actions runner: %v", err)
	}
	noProfile := cu
	noProfile.ProfileDir = ""
	if err := Preflight(noProfile, ws, "actions"); err == nil {
		t.Fatal("local_on_actions must still require an isolated profile")
	}
	noAllow := cu
	noAllow.AllowDomains = nil
	if err := Preflight(noAllow, ws, "actions"); err == nil {
		t.Fatal("local_on_actions must still require an allowlist")
	}
	if err := Stop(ws); err != nil {
		t.Fatal(err)
	}
	if err := Preflight(cu, ws, "actions"); err == nil {
		t.Fatal("an engaged emergency stop must block local_on_actions too")
	}
	if err := Resume(ws); err != nil {
		t.Fatal(err)
	}
	if err := Preflight(enabledPolicy(), ws, "actions"); err == nil {
		t.Fatal("without the opt-in the local backend must stay refused on Actions")
	}
}

// TestPreflightBackendGate: the executor gate is backend-based. A local backend
// (default) is refused off local and needs a profile; a remote-browser backend
// runs on any executor with no local profile; an unknown backend fails closed;
// the allowlist and emergency stop bind every backend.
func TestPreflightBackendGate(t *testing.T) {
	ws := t.TempDir()

	// Remote browser: allowed on Actions, no local profile required.
	remote := config.ComputerUse{Enabled: true, Backend: "browserbase", AllowDomains: []string{"example.com"}}
	if err := Preflight(remote, ws, "actions"); err != nil {
		t.Fatalf("remote backend on actions should pass: %v", err)
	}
	if err := Preflight(remote, ws, "local"); err != nil {
		t.Fatalf("remote backend on local should pass: %v", err)
	}
	kernel := remote
	kernel.Backend = "kernel"
	if err := Preflight(kernel, ws, "actions"); err != nil {
		t.Fatalf("kernel backend on actions should pass: %v", err)
	}

	// Remote browser still needs an allowlist and yields to the emergency stop.
	noAllow := remote
	noAllow.AllowDomains = nil
	if err := Preflight(noAllow, ws, "actions"); err == nil {
		t.Fatal("remote backend without an allowlist must fail closed")
	}
	if err := Stop(ws); err != nil {
		t.Fatal(err)
	}
	if err := Preflight(remote, ws, "actions"); err == nil {
		t.Fatal("an engaged emergency stop must block a remote backend too")
	}
	if err := Resume(ws); err != nil {
		t.Fatal(err)
	}

	// auto: local backend on the local executor (profile required), remote on Actions.
	auto := config.ComputerUse{Enabled: true, Backend: "auto", AllowDomains: []string{"example.com"}}
	if err := Preflight(auto, ws, "local"); err == nil {
		t.Fatal("auto on local resolves to a local backend and must require a profile")
	}
	auto.ProfileDir = "/tmp/p"
	if err := Preflight(auto, ws, "local"); err != nil {
		t.Fatalf("auto on local with a profile should pass: %v", err)
	}
	if err := Preflight(config.ComputerUse{Enabled: true, Backend: "auto", AllowDomains: []string{"example.com"}}, ws, "actions"); err != nil {
		t.Fatalf("auto on actions resolves to a remote backend and should pass: %v", err)
	}

	// Unknown backend fails closed on every executor.
	bad := config.ComputerUse{Enabled: true, Backend: "teleport", ProfileDir: "/tmp/p", AllowDomains: []string{"example.com"}}
	if err := Preflight(bad, ws, "local"); err == nil {
		t.Fatal("an unrecognized backend must fail closed")
	}
	if err := Preflight(bad, ws, "actions"); err == nil {
		t.Fatal("an unrecognized backend must fail closed on actions too")
	}
}

// TestEffectiveBackend: backend resolution normalizes case/whitespace, defaults
// empty to local, and resolves auto per executor.
func TestEffectiveBackend(t *testing.T) {
	cases := []struct {
		backend, executor, want string
	}{
		{"", "local", "local"},
		{"", "actions", "local"},
		{"Local", "actions", "local"},
		{" desktop ", "local", "local"},
		{"browserbase", "actions", "browserbase"},
		{"auto", "local", "local"},
		{"auto", "actions", "browserbase"},
		{"teleport", "local", "teleport"},
	}
	for _, c := range cases {
		if got := EffectiveBackend(config.ComputerUse{Backend: c.backend}, c.executor); got != c.want {
			t.Errorf("EffectiveBackend(%q,%q)=%q want %q", c.backend, c.executor, got, c.want)
		}
	}
}

// TestDecide: off-allowlist domains are denied, in-scope sensitive actions must
// be confirmed, and an in-scope benign action is allowed. Subdomains of a listed
// domain are in scope.
func TestDecide(t *testing.T) {
	p := enabledPolicy()

	if d := Decide(p, "read", "https://evil.test/page"); d.Verdict != "deny" {
		t.Fatalf("off-allowlist read = %q, want deny", d.Verdict)
	}
	if d := Decide(p, "read", "https://www.example.com/x"); d.Verdict != "allow" {
		t.Fatalf("in-scope subdomain read = %q, want allow", d.Verdict)
	}
	if d := Decide(p, "purchase", "https://example.com/checkout"); d.Verdict != "confirm" {
		t.Fatalf("in-scope purchase = %q, want confirm", d.Verdict)
	}
	if d := Decide(p, "submit", "https://docs.internal/form"); d.Verdict != "confirm" {
		t.Fatalf("in-scope submit = %q, want confirm", d.Verdict)
	}
}

// TestDecideCustomConfirmSet: an operator-declared confirm set replaces the
// default.
func TestDecideCustomConfirmSet(t *testing.T) {
	p := enabledPolicy()
	p.ConfirmActions = []string{"transfer"}
	// "purchase" is no longer sensitive under a custom set.
	if d := Decide(p, "purchase", "https://example.com/x"); d.Verdict != "allow" {
		t.Fatalf("purchase under custom set = %q, want allow", d.Verdict)
	}
	if d := Decide(p, "transfer", "https://example.com/x"); d.Verdict != "confirm" {
		t.Fatalf("transfer under custom set = %q, want confirm", d.Verdict)
	}
}

// TestLogActionAppends: each action appends one line to the durable log.
func TestLogActionAppends(t *testing.T) {
	ws := t.TempDir()
	now := time.Date(2026, 8, 31, 10, 0, 0, 0, time.UTC)
	if err := LogAction(ws, "run-1", "navigate", "https://example.com", Decision{Verdict: "allow"}, now); err != nil {
		t.Fatal(err)
	}
	if err := LogAction(ws, "run-1", "purchase", "https://example.com/buy", Decision{Verdict: "confirm"}, now); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(ws, "memory", "computer-use", "actions.log"))
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(string(raw), "\n"); lines != 2 {
		t.Fatalf("want 2 log lines, got %d:\n%s", lines, raw)
	}
}

// TestWantsAndSystemPrompt: Wants detects the capability, and the guardrail
// prompt names the allowlist and the no-arbitrary-desktop rule.
func TestWantsAndSystemPrompt(t *testing.T) {
	if !Wants([]string{"public_web_read", "computer_use"}) {
		t.Fatal("Wants should detect computer_use")
	}
	if Wants([]string{"public_web_read"}) {
		t.Fatal("Wants should be false without computer_use")
	}
	prompt := SystemPrompt(enabledPolicy())
	if !strings.Contains(prompt, "example.com") || !strings.Contains(prompt, "desktop control is not permitted") {
		t.Fatalf("guardrail prompt missing required text:\n%s", prompt)
	}
	// The click rule names both readable forms (index and snapshot ref), so
	// a Playwright skill is not steered to an index it does not have.
	if !strings.Contains(prompt, "browser_snapshot") || !strings.Contains(prompt, "element index or snapshot ref") {
		t.Fatalf("guardrail prompt has a stale click rule:\n%s", prompt)
	}
}
