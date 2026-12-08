package computeruse

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
)

func TestDecideToolCall(t *testing.T) {
	ws := t.TempDir()
	cu := config.ComputerUse{Enabled: true, AllowDomains: []string{"example.com"}}
	args := func(m map[string]any) json.RawMessage {
		b, _ := json.Marshal(m)
		return b
	}

	// Navigation is bounded by the allowlist.
	if d, a, tgt := decideToolCall(cu, ws, "browser_navigate", args(map[string]any{"url": "https://example.com/x"}), pageReader{}); d.Verdict != "allow" || a != "navigate" || tgt == "" {
		t.Fatalf("allowed navigation = %+v action=%s target=%s", d, a, tgt)
	}
	if d, _, _ := decideToolCall(cu, ws, "browser_navigate", args(map[string]any{"url": "https://en.wikipedia.org"}), pageReader{}); d.Verdict != "deny" {
		t.Fatalf("off-allowlist navigation must deny, got %+v", d)
	}
	// Browserbase naming is recognized as navigation too.
	if d, _, _ := decideToolCall(cu, ws, "browserbase_navigate", args(map[string]any{"url": "https://evil.test"}), pageReader{}); d.Verdict != "deny" {
		t.Fatalf("browserbase navigation off-allowlist must deny, got %+v", d)
	}
	// A non-navigation tool has no URL to bound and is allowed by default.
	if d, a, _ := decideToolCall(cu, ws, "browser_get_state", args(map[string]any{}), pageReader{}); d.Verdict != "allow" || a != "get_state" {
		t.Fatalf("read tool should allow, got %+v action=%s", d, a)
	}
	// A verb in the confirm set is gated even without a URL.
	confirmCU := cu
	confirmCU.ConfirmActions = []string{"click"}
	if d, a, _ := decideToolCall(confirmCU, ws, "browser_click", args(map[string]any{"index": 1}), pageReader{}); d.Verdict != "confirm" || a != "click" {
		t.Fatalf("confirm-set verb should confirm, got %+v action=%s", d, a)
	}
	// The emergency stop blocks every tool, navigation or not.
	if err := Stop(ws); err != nil {
		t.Fatal(err)
	}
	if d, _, _ := decideToolCall(cu, ws, "browser_get_state", args(map[string]any{}), pageReader{}); d.Verdict != "deny" {
		t.Fatalf("emergency stop must deny reads too, got %+v", d)
	}
}

// TestRunProxyForwardsAndBlocks drives the proxy against a minimal fake MCP
// backend: initialize is answered from the pre-warm cache, an allowed tools/call
// reaches the backend (which echoes it), a blocked one is answered with a tool
// error and never reaches the backend, and every decision is logged.
func TestRunProxyForwardsAndBlocks(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available for the fake MCP backend")
	}
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
	cfg.ComputerUse = config.ComputerUse{Enabled: true, AllowDomains: []string{"example.com"}}

	var in bytes.Buffer
	in.WriteString(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}` + "\n")
	in.WriteString(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n")
	in.WriteString(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"browser_navigate","arguments":{"url":"https://example.com"}}}` + "\n")
	in.WriteString(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"browser_navigate","arguments":{"url":"https://en.wikipedia.org"}}}` + "\n")
	var out bytes.Buffer

	now := func() time.Time { return time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC) }
	err := RunProxy(context.Background(), cfg, ProxyOptions{RunID: "r1", In: &in, Out: &out},
		"python3", []string{"testdata/fake_mcp_server.py"}, now)
	if err != nil {
		t.Fatalf("RunProxy: %v", err)
	}

	got := out.String()
	// initialize was answered (from cache) with the backend's server info.
	if !strings.Contains(got, `"id":1`) || !strings.Contains(got, "fake") {
		t.Fatalf("initialize was not answered from cache:\n%s", got)
	}
	// The allowed call reached the backend, which echoed CALLED with its url.
	if !strings.Contains(got, "CALLED browser_navigate url=https://example.com") {
		t.Fatalf("allowed call was not forwarded to the backend:\n%s", got)
	}
	// The blocked call was answered with a tool error and never reached the backend.
	if !strings.Contains(got, `"isError":true`) || !strings.Contains(got, "Aeon Next blocked") {
		t.Fatalf("blocked call missing tool error:\n%s", got)
	}
	if strings.Contains(got, "url=https://en.wikipedia.org") {
		t.Fatalf("blocked call reached the backend:\n%s", got)
	}

	raw, err := os.ReadFile(filepath.Join(ws, "memory", "computer-use", "actions.log"))
	if err != nil {
		t.Fatalf("action log: %v", err)
	}
	if log := string(raw); !strings.Contains(log, "verdict=allow") || !strings.Contains(log, "verdict=deny") {
		t.Fatalf("action log must record both decisions:\n%s", log)
	}
}

// TestRunProxyConfirmFailsClosedUnattended: a confirm-gated action is denied (never
// reaches the backend) when no operator TTY is available, so a scheduled or daemon
// run cannot silently self-approve a high-consequence action. The navigation is on
// the allowlist, so only the confirm requirement is under test.
func TestRunProxyConfirmFailsClosedUnattended(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available for the fake MCP backend")
	}
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
	cfg.ComputerUse = config.ComputerUse{Enabled: true, AllowDomains: []string{"example.com"}, ConfirmActions: []string{"navigate"}}

	var in, out bytes.Buffer
	in.WriteString(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}` + "\n")
	in.WriteString(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n")
	in.WriteString(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"browser_navigate","arguments":{"url":"https://example.com"}}}` + "\n")

	now := func() time.Time { return time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC) }
	// Interactive is false: no TTY, so the confirm must resolve to deny.
	if err := RunProxy(context.Background(), cfg, ProxyOptions{RunID: "r2", Interactive: false, In: &in, Out: &out},
		"python3", []string{"testdata/fake_mcp_server.py"}, now); err != nil {
		t.Fatalf("RunProxy: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, `"isError":true`) || !strings.Contains(got, "Aeon Next blocked") {
		t.Fatalf("confirm-gated call should be denied unattended:\n%s", got)
	}
	if strings.Contains(got, "CALLED browser_navigate") {
		t.Fatalf("confirm-gated call must not reach the backend:\n%s", got)
	}
	raw, err := os.ReadFile(filepath.Join(ws, "memory", "computer-use", "actions.log"))
	if err != nil || !strings.Contains(string(raw), "verdict=deny") {
		t.Fatalf("confirm deny must be logged, got %q err %v", string(raw), err)
	}
}

// TestConfirmReply pins the confirm parse: only an explicit yes allows; everything
// else, including EOF, denies (fail-closed).
func TestConfirmReply(t *testing.T) {
	cases := map[string]bool{"y\n": true, "yes\n": true, "Y\n": true, " Yes \n": true, "n\n": false, "\n": false, "nope\n": false, "": false}
	for in, want := range cases {
		if got := confirmReply(strings.NewReader(in)); got != want {
			t.Errorf("confirmReply(%q) = %v, want %v", in, got, want)
		}
	}
}
